package ssh

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
	gossh "golang.org/x/crypto/ssh"

	"yt-livehub/livehub/store"
	"yt-livehub/protocol"
)

const (
	RemoteBinDir     = "/opt/yt-livehub/bin"
	RemoteAgentBin   = "/opt/yt-livehub/bin/stream-agent"
	RemoteFFmpegBin  = "/opt/yt-livehub/bin/ffmpeg"
	RemoteConfigDir  = "/etc/yt-livehub"
	RemoteConfigFile = "/etc/yt-livehub/agent.yaml"
	RemoteUnitFile   = "/etc/systemd/system/yt-stream-agent.service"
	SystemdService   = "yt-stream-agent"
)

// RestartRequiredError 当部署检测到需要重启 stream-agent 但节点存在活跃直播且未传 force_restart 时返回。
type RestartRequiredError struct {
	ActiveTasks int
}

func (e *RestartRequiredError) Error() string {
	return fmt.Sprintf("node currently has %d active stream(s); restarting stream-agent will interrupt live streams, confirm with force_restart=true", e.ActiveTasks)
}

// DeployOptions 控制单次部署行为。
type DeployOptions struct {
	ForceRestart bool
	ActiveTasks  int
	OnStep       func(step, message string)
}

// DeployResult 记录部署完成后的状态与变更摘要。
type DeployResult struct {
	AgentVersion   string   `json:"agent_version"`
	FFmpegVersion  string   `json:"ffmpeg_version"`
	FFmpegUploaded bool     `json:"ffmpeg_uploaded"`
	AgentUploaded  bool     `json:"agent_uploaded"`
	ConfigUpdated  bool     `json:"config_updated"`
	UnitUpdated    bool     `json:"unit_updated"`
	Restarted      bool     `json:"restarted"`
	SkippedRestart bool     `json:"skipped_restart"`
	Steps          []string `json:"steps"`
}

type cachedHash struct {
	size    int64
	modTime time.Time
	sha256  string
}

// BinaryStore 读取并懒缓存本地 agent_bin_dir 中 stream-agent 与 ffmpeg 的 SHA-256。
type BinaryStore struct {
	dir   string
	mu    sync.Mutex
	cache map[string]cachedHash
}

// NewBinaryStore 创建二进制目录管理器（默认 ./stream-agent/bin）。
func NewBinaryStore(dir string) *BinaryStore {
	if strings.TrimSpace(dir) == "" {
		dir = filepath.Join("stream-agent", "bin")
	}
	return &BinaryStore{
		dir:   dir,
		cache: make(map[string]cachedHash),
	}
}

// Dir 返回配置的二进制目录路径。
func (b *BinaryStore) Dir() string { return b.dir }

// CheckReady 检查 stream-agent 与 ffmpeg 是否均已就位，返回缺失文件列表。
func (b *BinaryStore) CheckReady() []string {
	var missing []string
	for _, name := range []string{"stream-agent", "ffmpeg"} {
		p := filepath.Join(b.dir, name)
		info, err := os.Stat(p)
		if err != nil || info.IsDir() || info.Size() == 0 {
			missing = append(missing, p)
		}
	}
	return missing
}

func (b *BinaryStore) fileAndHash(name string) (path, hash string, err error) {
	path = filepath.Join(b.dir, name)
	info, err := os.Stat(path)
	if err != nil {
		return "", "", fmt.Errorf("local binary missing (%s): %w", path, err)
	}
	if info.IsDir() || info.Size() == 0 {
		return "", "", fmt.Errorf("local binary invalid or empty: %s", path)
	}

	b.mu.Lock()
	if cached, ok := b.cache[path]; ok && cached.size == info.Size() && cached.modTime.Equal(info.ModTime()) {
		b.mu.Unlock()
		return path, cached.sha256, nil
	}
	b.mu.Unlock()

	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", "", err
	}
	sum := hex.EncodeToString(h.Sum(nil))

	b.mu.Lock()
	b.cache[path] = cachedHash{size: info.Size(), modTime: info.ModTime(), sha256: sum}
	b.mu.Unlock()
	return path, sum, nil
}

// RemotePaths 定义目标 VPS 上的部署路径，默认使用标准系统路径，测试可覆盖至临时目录。
type RemotePaths struct {
	BinDir     string
	AgentBin   string
	FFmpegBin  string
	ConfigDir  string
	ConfigFile string
	UnitFile   string
}

func defaultRemotePaths() RemotePaths {
	return RemotePaths{
		BinDir:     RemoteBinDir,
		AgentBin:   RemoteAgentBin,
		FFmpegBin:  RemoteFFmpegBin,
		ConfigDir:  RemoteConfigDir,
		ConfigFile: RemoteConfigFile,
		UnitFile:   RemoteUnitFile,
	}
}

// Deployer 负责通过 SSH/SFTP 将 stream-agent 与静态 ffmpeg 幂等部署至 linux/amd64 VPS。
type Deployer struct {
	pool        *Pool
	agentClient *AgentClient
	binaries    *BinaryStore
	logger      *slog.Logger
	paths       RemotePaths
	// healthChecker 可在单元测试中替换，默认走 AgentClient.Health。
	healthChecker func(ctx context.Context, node store.NodeSecrets) (*protocol.HealthResponse, error)
}

// NewDeployer 创建 SSH 自动部署器。
func NewDeployer(pool *Pool, agentClient *AgentClient, binaries *BinaryStore, logger *slog.Logger) *Deployer {
	if logger == nil {
		logger = slog.Default()
	}
	return &Deployer{
		pool:          pool,
		agentClient:   agentClient,
		binaries:      binaries,
		logger:        logger,
		paths:         defaultRemotePaths(),
		healthChecker: agentClient.Health,
	}
}

// Deploy 执行 6 步幂等部署流水线。
func (d *Deployer) Deploy(ctx context.Context, node store.NodeSecrets, opts DeployOptions) (*DeployResult, error) {
	res := &DeployResult{}
	recordStep := func(step, msg string) {
		line := fmt.Sprintf("[%s] %s", step, msg)
		res.Steps = append(res.Steps, line)
		if opts.OnStep != nil {
			opts.OnStep(step, msg)
		}
		d.logger.Info("deploy step", "node_id", node.ID, "step", step, "msg", msg)
	}

	// 校验本地 stream-agent 与 ffmpeg 是否就位。
	agentLocalPath, agentHash, err := d.binaries.fileAndHash("stream-agent")
	if err != nil {
		return res, fmt.Errorf("prepare stream-agent binary: %w (run `make build-agent` first)", err)
	}
	ffmpegLocalPath, ffmpegHash, err := d.binaries.fileAndHash("ffmpeg")
	if err != nil {
		return res, fmt.Errorf("prepare ffmpeg binary: %w (copy linux/amd64 static ffmpeg into %s)", err, d.binaries.Dir())
	}

	// 第 1 步：建立 SSH 连接。
	recordStep("ssh", fmt.Sprintf("connecting to %s:%d as %s", node.Host, node.SSHPort, node.SSHUser))
	client, err := d.pool.GetClient(ctx, node)
	if err != nil {
		return res, fmt.Errorf("step ssh: %w", err)
	}

	// 第 2 步：环境预检（仅支持 root + Linux x86_64 + systemd）。
	recordStep("preflight", "checking root permission, linux/amd64 arch and systemd")
	if err := d.preflight(ctx, client); err != nil {
		return res, fmt.Errorf("step preflight: %w", err)
	}

	// 第 3 步：SFTP 增量上传 ffmpeg 与 stream-agent。
	sftpClient, err := sftp.NewClient(client)
	if err != nil {
		return res, fmt.Errorf("open sftp session: %w", err)
	}
	defer sftpClient.Close()

	res.FFmpegUploaded, err = syncFile(ctx, client, sftpClient, ffmpegLocalPath, ffmpegHash, d.paths.FFmpegBin, 0o755)
	if err != nil {
		return res, fmt.Errorf("upload ffmpeg: %w", err)
	}
	if res.FFmpegUploaded {
		recordStep("upload", "uploaded static ffmpeg to "+d.paths.FFmpegBin)
	} else {
		recordStep("upload", "ffmpeg hash unchanged, skipped upload")
	}

	res.AgentUploaded, err = syncFile(ctx, client, sftpClient, agentLocalPath, agentHash, d.paths.AgentBin, 0o755)
	if err != nil {
		return res, fmt.Errorf("upload stream-agent: %w", err)
	}
	if res.AgentUploaded {
		recordStep("upload", "uploaded stream-agent to "+d.paths.AgentBin)
	} else {
		recordStep("upload", "stream-agent hash unchanged, skipped upload")
	}

	// 验证远端 ffmpeg 可执行并读取版本。
	ffOut, ffErr, err := RunCommand(ctx, client, d.paths.FFmpegBin+" -version")
	if err != nil {
		return res, fmt.Errorf("verify remote ffmpeg failed: %w (%s)", err, strings.TrimSpace(ffErr))
	}
	res.FFmpegVersion, _, _ = strings.Cut(strings.TrimSpace(ffOut), "\n")

	// 第 4 步：条件写入配置与 systemd unit。
	cfgBytes := renderAgentConfig(node, d.paths.FFmpegBin)
	res.ConfigUpdated, err = syncBytes(ctx, client, sftpClient, cfgBytes, d.paths.ConfigFile, 0o600)
	if err != nil {
		return res, fmt.Errorf("write agent config: %w", err)
	}

	unitBytes := renderSystemdUnit(d.paths.AgentBin, d.paths.ConfigFile)
	res.UnitUpdated, err = syncBytes(ctx, client, sftpClient, unitBytes, d.paths.UnitFile, 0o644)
	if err != nil {
		return res, fmt.Errorf("write systemd unit: %w", err)
	}
	recordStep("config", fmt.Sprintf("config_updated=%v unit_updated=%v", res.ConfigUpdated, res.UnitUpdated))

	// 第 5 步：条件启停服务（无变更且已在运行且未要求强制重启则跳过 restart；有直播在跑需二次确认）。
	activeOut, _, activeErr := RunCommand(ctx, client, "systemctl is-active "+SystemdService)
	isActive := activeErr == nil && strings.TrimSpace(activeOut) == "active"
	needRestart := !isActive || opts.ForceRestart || res.AgentUploaded || res.ConfigUpdated || res.UnitUpdated

	if !needRestart {
		res.SkippedRestart = true
		recordStep("systemd", "no changes detected and service is active, skipped restart (zero downtime)")
	} else {
		if isActive && opts.ActiveTasks > 0 && !opts.ForceRestart {
			return res, &RestartRequiredError{ActiveTasks: opts.ActiveTasks}
		}
		recordStep("systemd", "reloading and restarting "+SystemdService)
		cmd := fmt.Sprintf("systemctl daemon-reload && systemctl enable %s && systemctl restart %s", SystemdService, SystemdService)
		if _, stderr, err := RunCommand(ctx, client, cmd); err != nil {
			return res, fmt.Errorf("restart %s failed: %w (%s)", SystemdService, err, strings.TrimSpace(stderr))
		}
		res.Restarted = true
	}

	// 第 6 步：通过 SSH 隧道轮询 /api/v1/health 验收（最多 10 秒）。
	recordStep("verify", "waiting for stream-agent health check via ssh tunnel")
	health, err := d.waitHealthy(ctx, node, 10*time.Second)
	if err != nil {
		return res, fmt.Errorf("step verify: %w", err)
	}
	res.AgentVersion = health.AgentVersion
	if health.FFmpegVersion != "" {
		res.FFmpegVersion = health.FFmpegVersion
	}
	recordStep("done", fmt.Sprintf("node online (agent=%s)", res.AgentVersion))
	return res, nil
}

func (d *Deployer) preflight(ctx context.Context, client *gossh.Client) error {
	uidOut, _, err := RunCommand(ctx, client, "id -u")
	if err != nil {
		return fmt.Errorf("check uid: %w", err)
	}
	if strings.TrimSpace(uidOut) != "0" {
		return fmt.Errorf("root user (uid=0) is required, got uid=%s", strings.TrimSpace(uidOut))
	}

	archOut, _, err := RunCommand(ctx, client, "uname -s -m")
	if err != nil {
		return fmt.Errorf("check arch: %w", err)
	}
	parts := strings.Fields(archOut)
	if len(parts) < 2 || parts[0] != "Linux" || (parts[1] != "x86_64" && parts[1] != "amd64") {
		return fmt.Errorf("unsupported target platform %q: only Linux x86_64 (amd64) is supported", strings.TrimSpace(archOut))
	}

	if _, _, err := RunCommand(ctx, client, "command -v systemctl"); err != nil {
		return errors.New("systemctl not found on target VPS")
	}

	if _, stderr, err := RunCommand(ctx, client, fmt.Sprintf("mkdir -p %s %s %s && chmod 700 %s", d.paths.BinDir, d.paths.ConfigDir, filepath.Dir(d.paths.UnitFile), d.paths.ConfigDir)); err != nil {
		return fmt.Errorf("create remote directories: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return nil
}

func (d *Deployer) waitHealthy(ctx context.Context, node store.NodeSecrets, timeout time.Duration) (*protocol.HealthResponse, error) {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		health, err := d.healthChecker(ctx, node)
		if err == nil && health != nil && health.Status == "ok" {
			return health, nil
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return nil, fmt.Errorf("agent did not become healthy within %s: %v", timeout, lastErr)
}

func syncFile(ctx context.Context, sshClient *gossh.Client, sftpClient *sftp.Client, localPath, localSHA256, remotePath string, mode os.FileMode) (bool, error) {
	if remoteSHA := remoteFileSHA256(ctx, sshClient, remotePath); remoteSHA != "" && remoteSHA == localSHA256 {
		return false, nil
	}

	src, err := os.Open(localPath)
	if err != nil {
		return false, err
	}
	defer src.Close()

	tmpPath := remotePath + ".tmp"
	dst, err := sftpClient.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY)
	if err != nil {
		return false, fmt.Errorf("create remote temp file %s: %w", tmpPath, err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		_ = sftpClient.Remove(tmpPath)
		return false, fmt.Errorf("copy to %s: %w", tmpPath, err)
	}
	if err := dst.Close(); err != nil {
		_ = sftpClient.Remove(tmpPath)
		return false, err
	}
	if err := sftpClient.Chmod(tmpPath, mode); err != nil {
		_ = sftpClient.Remove(tmpPath)
		return false, err
	}
	if _, stderr, err := RunCommand(ctx, sshClient, fmt.Sprintf("mv -f %s %s", tmpPath, remotePath)); err != nil {
		return false, fmt.Errorf("atomic move %s -> %s: %w (%s)", tmpPath, remotePath, err, strings.TrimSpace(stderr))
	}
	return true, nil
}

func syncBytes(ctx context.Context, sshClient *gossh.Client, sftpClient *sftp.Client, content []byte, remotePath string, mode os.FileMode) (bool, error) {
	sum := sha256.Sum256(content)
	localSHA := hex.EncodeToString(sum[:])
	if remoteSHA := remoteFileSHA256(ctx, sshClient, remotePath); remoteSHA != "" && remoteSHA == localSHA {
		return false, nil
	}

	tmpPath := remotePath + ".tmp"
	dst, err := sftpClient.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY)
	if err != nil {
		return false, err
	}
	if _, err := io.Copy(dst, bytes.NewReader(content)); err != nil {
		_ = dst.Close()
		_ = sftpClient.Remove(tmpPath)
		return false, err
	}
	if err := dst.Close(); err != nil {
		_ = sftpClient.Remove(tmpPath)
		return false, err
	}
	if err := sftpClient.Chmod(tmpPath, mode); err != nil {
		_ = sftpClient.Remove(tmpPath)
		return false, err
	}
	if _, stderr, err := RunCommand(ctx, sshClient, fmt.Sprintf("mv -f %s %s", tmpPath, remotePath)); err != nil {
		return false, fmt.Errorf("atomic move %s: %w (%s)", remotePath, err, strings.TrimSpace(stderr))
	}
	return true, nil
}

func remoteFileSHA256(ctx context.Context, sshClient *gossh.Client, remotePath string) string {
	out, _, err := RunCommand(ctx, sshClient, fmt.Sprintf("sha256sum %s 2>/dev/null || true", remotePath))
	if err != nil {
		return ""
	}
	fields := strings.Fields(out)
	if len(fields) == 0 || len(fields[0]) != 64 {
		return ""
	}
	return strings.ToLower(fields[0])
}

func renderAgentConfig(node store.NodeSecrets, ffmpegBin string) []byte {
	listenAddr := strings.TrimSpace(node.AgentListenAddr)
	if listenAddr == "" {
		listenAddr = "127.0.0.1:18080"
	}
	return []byte(fmt.Sprintf(`listen_addr: %q
token: %q
ffmpeg_path: %q
stall_timeout_sec: 30
max_fast_fails: 5
log_level: "info"
`, listenAddr, node.AgentToken, ffmpegBin))
}

func renderSystemdUnit(agentBin, configFile string) []byte {
	return []byte(fmt.Sprintf(`[Unit]
Description=yt-livehub stream-agent
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=%s -config %s
Environment="GOMEMLIMIT=64MiB"
Restart=always
RestartSec=3
LimitNOFILE=4096
StandardOutput=journal
StandardError=journal

[Install]
WantedBy=multi-user.target
`, agentBin, configFile))
}
