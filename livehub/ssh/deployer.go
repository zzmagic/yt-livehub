package ssh

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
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

	// DefaultFFmpegDownloadURL 是 VPS 端直连下载最新 linux/amd64 静态 FFmpeg 的默认地址。
	DefaultFFmpegDownloadURL = "https://github.com/FFmpeg-Builds/FFmpeg-Builds/releases/download/latest/ffmpeg-n9.0-latest-linux64-gpl-9.0.tar.xz"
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
	AgentVersion     string   `json:"agent_version"`
	AgentSHA256      string   `json:"agent_sha256,omitempty"`
	FFmpegVersion    string   `json:"ffmpeg_version"`
	FFmpegDownloaded bool     `json:"ffmpeg_downloaded"`
	AgentUploaded    bool     `json:"agent_uploaded"`
	ConfigUpdated    bool     `json:"config_updated"`
	UnitUpdated      bool     `json:"unit_updated"`
	Restarted        bool     `json:"restarted"`
	SkippedRestart   bool     `json:"skipped_restart"`
	Steps            []string `json:"steps"`
}

type cachedHash struct {
	size    int64
	modTime time.Time
	sha256  string
	version string
}

// BinaryStore 读取并懒缓存本地 agent_bin_dir 中二进制文件的 SHA-256。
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

// CheckReady 检查必需的 stream-agent 二进制是否已就位（ffmpeg 默认由 VPS 端直连下载，不再强要求本地存在）。
func (b *BinaryStore) CheckReady() []string {
	var missing []string
	p := filepath.Join(b.dir, "stream-agent")
	info, err := os.Stat(p)
	if err != nil || info.IsDir() || info.Size() == 0 {
		missing = append(missing, p)
	}
	return missing
}

// CurrentAgentSHA256 返回本机待部署的 stream-agent 二进制当前 SHA-256（按文件 mtime+size 懒缓存，未编译时返回空）。
func (b *BinaryStore) CurrentAgentSHA256() string {
	_, sum, _, err := b.fileAndHash("stream-agent")
	if err != nil {
		return ""
	}
	return sum
}

// CurrentAgentVersion 返回本机待部署的 stream-agent 二进制版本号（优先从编译信息读取，未找到时回退 protocol.AgentVersion）。
func (b *BinaryStore) CurrentAgentVersion() string {
	path, _, _, err := b.fileAndHash("stream-agent")
	if err != nil {
		return ""
	}
	b.mu.Lock()
	ver := b.cache[path].version
	b.mu.Unlock()
	if ver == "" {
		return protocol.AgentVersion
	}
	return ver
}

func extractAgentVersionFromBinary(path string) string {
	bi, err := buildinfo.ReadFile(path)
	if err != nil || bi == nil {
		return protocol.AgentVersion
	}
	for _, s := range bi.Settings {
		if s.Key != "-ldflags" {
			continue
		}
		const prefix = "yt-livehub/protocol.AgentVersion="
		if idx := strings.Index(s.Value, prefix); idx >= 0 {
			rest := s.Value[idx+len(prefix):]
			fields := strings.Fields(rest)
			if len(fields) > 0 {
				v := strings.Trim(fields[0], `"'`)
				if v != "" {
					return v
				}
			}
		}
	}
	return protocol.AgentVersion
}

func (b *BinaryStore) fileAndHash(name string) (path, hash string, size int64, err error) {
	path = filepath.Join(b.dir, name)
	info, err := os.Stat(path)
	if err != nil {
		return "", "", 0, fmt.Errorf("local binary missing (%s): %w", path, err)
	}
	if info.IsDir() || info.Size() == 0 {
		return "", "", 0, fmt.Errorf("local binary invalid or empty: %s", path)
	}

	b.mu.Lock()
	if cached, ok := b.cache[path]; ok && cached.size == info.Size() && cached.modTime.Equal(info.ModTime()) {
		b.mu.Unlock()
		return path, cached.sha256, info.Size(), nil
	}
	b.mu.Unlock()

	f, err := os.Open(path)
	if err != nil {
		return "", "", 0, err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", "", 0, err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	ver := extractAgentVersionFromBinary(path)

	b.mu.Lock()
	b.cache[path] = cachedHash{size: info.Size(), modTime: info.ModTime(), sha256: sum, version: ver}
	b.mu.Unlock()
	return path, sum, info.Size(), nil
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

// Deployer 负责通过 SSH/SFTP 将 stream-agent 与最新 ffmpeg 幂等部署至 linux/amd64 VPS。
type Deployer struct {
	pool              *Pool
	agentClient       *AgentClient
	binaries          *BinaryStore
	ffmpegDownloadURL string
	logger            *slog.Logger
	paths             RemotePaths
	// healthChecker 可在单元测试中替换，默认走 AgentClient.Health。
	healthChecker func(ctx context.Context, node store.NodeSecrets) (*protocol.HealthResponse, error)
}

// NewDeployer 创建 SSH 自动部署器。
func NewDeployer(pool *Pool, agentClient *AgentClient, binaries *BinaryStore, ffmpegDownloadURL string, logger *slog.Logger) *Deployer {
	if logger == nil {
		logger = slog.Default()
	}
	if strings.TrimSpace(ffmpegDownloadURL) == "" {
		ffmpegDownloadURL = DefaultFFmpegDownloadURL
	}
	return &Deployer{
		pool:              pool,
		agentClient:       agentClient,
		binaries:          binaries,
		ffmpegDownloadURL: strings.TrimSpace(ffmpegDownloadURL),
		logger:            logger,
		paths:             defaultRemotePaths(),
		healthChecker:     agentClient.Health,
	}
}

// Deploy 执行 6 步幂等部署流水线：VPS 优先直连下载最新 ffmpeg，stream-agent 走压缩流/并发 SFTP 高速上传。
func (d *Deployer) Deploy(ctx context.Context, node store.NodeSecrets, opts DeployOptions) (*DeployResult, error) {
	res := &DeployResult{}
	recordStep := func(step, msg string) {
		line := fmt.Sprintf("[%s] %s", step, msg)
		res.Steps = append(res.Steps, line)
		if opts.OnStep != nil {
			opts.OnStep(step, msg)
		}
		d.logger.Info(line, "node", node.Name)
	}
	reportProgress := func(step, msg string) {
		if opts.OnStep != nil {
			opts.OnStep(step, msg)
		}
	}

	// 校验本地 stream-agent 二进制是否就位。
	agentLocalPath, agentHash, agentSize, err := d.binaries.fileAndHash("stream-agent")
	if err != nil {
		return res, fmt.Errorf("prepare stream-agent binary: %w (run `make build-agent` first)", err)
	}

	// 第 1 步：建立 SSH 连接。
	recordStep("ssh", fmt.Sprintf("正在连接 %s:%d (%s)...", node.Host, node.SSHPort, node.SSHUser))
	client, err := d.pool.GetClient(ctx, node)
	if err != nil {
		return res, fmt.Errorf("step ssh: %w", err)
	}

	// 第 2 步：环境预检（仅支持 root + Linux x86_64 + systemd）。
	recordStep("preflight", "检查 root 权限、linux/amd64 架构与 systemd...")
	if err := d.preflight(ctx, client); err != nil {
		return res, fmt.Errorf("step preflight: %w", err)
	}

	// 开启并发写选项，大幅提升高延迟跨国 SFTP 传输速度。
	sftpClient, err := sftp.NewClient(
		client,
		sftp.UseConcurrentWrites(true),
		sftp.MaxConcurrentRequestsPerFile(64),
	)
	if err != nil {
		return res, fmt.Errorf("open sftp session: %w", err)
	}
	defer sftpClient.Close()

	// 第 3a 步：准备远端 ffmpeg（已有直接复用，否则由 VPS 直连下载最新静态版）。
	if ffVer, ok := checkRemoteFFmpeg(ctx, client, d.paths.FFmpegBin); ok {
		res.FFmpegVersion = ffVer
		recordStep("ffmpeg", "远端 ffmpeg 已就绪，跳过下载: "+ffVer)
	} else {
		recordStep("ffmpeg", "正在 VPS 端直接下载最新 linux/amd64 ffmpeg...")
		if err := d.downloadRemoteFFmpeg(ctx, client, d.paths.FFmpegBin); err != nil {
			return res, fmt.Errorf("VPS 直连下载 ffmpeg 失败: %w", err)
		}
		res.FFmpegDownloaded = true
		ffVer, ok := checkRemoteFFmpeg(ctx, client, d.paths.FFmpegBin)
		if !ok {
			return res, errors.New("downloaded ffmpeg is not executable on target VPS")
		}
		res.FFmpegVersion = ffVer
		recordStep("ffmpeg", "VPS 端下载 ffmpeg 成功: "+ffVer)
	}

	// 第 3b 步：压缩流 / 并发 SFTP 增量上传 stream-agent（~7MB，压缩后约 2.5MB）。
	res.AgentUploaded, err = syncFileFast(ctx, client, sftpClient, agentLocalPath, agentHash, agentSize, d.paths.AgentBin, 0o755, "stream-agent", reportProgress)
	if err != nil {
		return res, fmt.Errorf("upload stream-agent: %w", err)
	}
	if res.AgentUploaded {
		recordStep("upload", "已上传 stream-agent 到 "+d.paths.AgentBin)
	} else {
		recordStep("upload", "stream-agent 哈希未变化，跳过上传")
	}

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
	recordStep("config", fmt.Sprintf("配置检查完成 (config_updated=%v, unit_updated=%v)", res.ConfigUpdated, res.UnitUpdated))

	// 第 5 步：条件启停服务（无变更且已在运行且未要求强制重启则跳过 restart；有直播在跑需二次确认）。
	activeOut, _, activeErr := RunCommand(ctx, client, "systemctl is-active "+SystemdService)
	isActive := activeErr == nil && strings.TrimSpace(activeOut) == "active"
	needRestart := !isActive || opts.ForceRestart || res.AgentUploaded || res.ConfigUpdated || res.UnitUpdated

	if !needRestart {
		res.SkippedRestart = true
		recordStep("systemd", "无变更且服务正在运行，跳过重启（零断流）")
	} else {
		if isActive && opts.ActiveTasks > 0 && !opts.ForceRestart {
			return res, &RestartRequiredError{ActiveTasks: opts.ActiveTasks}
		}
		recordStep("systemd", "正在重载并启动 "+SystemdService+" 服务...")
		cmd := fmt.Sprintf("systemctl daemon-reload && systemctl enable %s && systemctl restart %s", SystemdService, SystemdService)
		if _, stderr, err := RunCommand(ctx, client, cmd); err != nil {
			return res, fmt.Errorf("restart %s failed: %w (%s)", SystemdService, err, strings.TrimSpace(stderr))
		}
		res.Restarted = true
	}

	// 第 6 步：通过 SSH 隧道轮询 /api/v1/health 验收（最多 10 秒）。
	recordStep("verify", "等待 stream-agent 通过 SSH 隧道健康验收...")
	health, err := d.waitHealthy(ctx, node, 10*time.Second)
	if err != nil {
		return res, fmt.Errorf("step verify: %w", err)
	}
	res.AgentVersion = health.AgentVersion
	res.AgentSHA256 = health.AgentSHA256
	if health.FFmpegVersion != "" {
		res.FFmpegVersion = health.FFmpegVersion
	}
	recordStep("done", fmt.Sprintf("节点已上线 (agent=%s)", res.AgentVersion))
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

func checkRemoteFFmpeg(ctx context.Context, client *gossh.Client, remoteFFmpegPath string) (string, bool) {
	out, _, err := RunCommand(ctx, client, remoteFFmpegPath+" -version")
	if err != nil {
		return "", false
	}
	firstLine, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	if firstLine == "" {
		return "", false
	}
	return firstLine, true
}

// downloadRemoteFFmpeg 在 VPS 本地直接通过 curl/wget 下载并提取最新版静态 ffmpeg（通常仅需几秒）。
func (d *Deployer) downloadRemoteFFmpeg(ctx context.Context, client *gossh.Client, remoteFFmpegPath string) error {
	dlCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	// 单引号安全转义 URL 与路径。
	urlEsc := shellSingleQuote(d.ffmpegDownloadURL)
	dstEsc := shellSingleQuote(remoteFFmpegPath)

	script := fmt.Sprintf(`set -e
TMPD=$(mktemp -d /tmp/yt-ffmpeg.XXXXXX)
trap 'rm -rf "$TMPD"' EXIT
URL=%s
ARCHIVE="$TMPD/ffmpeg.tar.xz"
if command -v curl >/dev/null 2>&1; then
  curl -fL --connect-timeout 15 --max-time 240 -sS "$URL" -o "$ARCHIVE"
elif command -v wget >/dev/null 2>&1; then
  wget -q --timeout=20 "$URL" -O "$ARCHIVE"
else
  echo "neither curl nor wget is installed on VPS" >&2
  exit 1
fi
if ! command -v xz >/dev/null 2>&1; then
  echo "xz is not installed on VPS (install xz-utils)" >&2
  exit 1
fi
tar -xJf "$ARCHIVE" -C "$TMPD" --wildcards '*/bin/ffmpeg' 2>/dev/null || tar -xJf "$ARCHIVE" -C "$TMPD"
FOUND=$(find "$TMPD" -type f -name ffmpeg | head -n 1)
if [ -z "$FOUND" ]; then
  echo "ffmpeg binary not found in downloaded archive" >&2
  exit 1
fi
chmod 0755 "$FOUND"
mv -f "$FOUND" %s
`, urlEsc, dstEsc)

	_, stderr, err := RunCommand(dlCtx, client, script)
	if err != nil {
		msg := strings.TrimSpace(stderr)
		if msg != "" {
			return fmt.Errorf("%w (%s)", err, msg)
		}
		return err
	}
	return nil
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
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

// syncFileFast 优先使用 SSH 管道 gzip 压缩流上传（规避高延迟 SFTP 往返并节省 60%+ 流量），远端不支持 gzip 时回退并发 SFTP。
func syncFileFast(
	ctx context.Context,
	sshClient *gossh.Client,
	sftpClient *sftp.Client,
	localPath, localSHA256 string,
	totalSize int64,
	remotePath string,
	mode os.FileMode,
	label string,
	onProgress func(step, msg string),
) (bool, error) {
	if remoteSHA := remoteFileSHA256(ctx, sshClient, remotePath); remoteSHA != "" && remoteSHA == localSHA256 {
		return false, nil
	}

	tmpPath := remotePath + ".tmp"
	if _, _, err := RunCommand(ctx, sshClient, "command -v gzip"); err == nil {
		if err := uploadViaGzipStream(ctx, sshClient, localPath, totalSize, tmpPath, remotePath, mode, label, onProgress); err == nil {
			return true, nil
		}
	}

	// 回退至并发 SFTP 上传。
	src, err := os.Open(localPath)
	if err != nil {
		return false, err
	}
	defer src.Close()

	dst, err := sftpClient.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY)
	if err != nil {
		return false, fmt.Errorf("create remote temp file %s: %w", tmpPath, err)
	}

	pr := newProgressReader(src, totalSize, label, onProgress)
	if _, err := io.Copy(dst, pr); err != nil {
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

func uploadViaGzipStream(
	ctx context.Context,
	sshClient *gossh.Client,
	localPath string,
	totalSize int64,
	tmpPath, remotePath string,
	mode os.FileMode,
	label string,
	onProgress func(step, msg string),
) error {
	src, err := os.Open(localPath)
	if err != nil {
		return err
	}
	defer src.Close()

	sess, err := sshClient.NewSession()
	if err != nil {
		return err
	}
	defer sess.Close()

	stdin, err := sess.StdinPipe()
	if err != nil {
		return err
	}
	var errBuf bytes.Buffer
	sess.Stderr = &errBuf

	cmd := fmt.Sprintf("gzip -dc > %s && chmod %o %s && mv -f %s %s",
		shellSingleQuote(tmpPath), mode, shellSingleQuote(tmpPath), shellSingleQuote(tmpPath), shellSingleQuote(remotePath))
	if err := sess.Start(cmd); err != nil {
		return err
	}

	copyDone := make(chan error, 1)
	go func() {
		gz, _ := gzip.NewWriterLevel(stdin, gzip.BestSpeed)
		pr := newProgressReader(src, totalSize, label, onProgress)
		_, copyErr := io.Copy(gz, pr)
		closeGzErr := gz.Close()
		closeInErr := stdin.Close()
		if copyErr != nil {
			copyDone <- copyErr
			return
		}
		if closeGzErr != nil {
			copyDone <- closeGzErr
			return
		}
		copyDone <- closeInErr
	}()

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- sess.Wait()
	}()

	var copyErr, waitErr error
	select {
	case <-ctx.Done():
		_ = sess.Close()
		return ctx.Err()
	case copyErr = <-copyDone:
	}
	select {
	case <-ctx.Done():
		_ = sess.Close()
		return ctx.Err()
	case waitErr = <-waitDone:
	}

	if copyErr != nil {
		return copyErr
	}
	if waitErr != nil {
		return fmt.Errorf("gzip stream upload failed: %w (%s)", waitErr, strings.TrimSpace(errBuf.String()))
	}
	return nil
}

type progressReader struct {
	r          io.Reader
	total      int64
	read       int64
	label      string
	start      time.Time
	lastReport time.Time
	onProgress func(step, msg string)
}

func newProgressReader(r io.Reader, total int64, label string, onProgress func(step, msg string)) *progressReader {
	now := time.Now()
	return &progressReader{
		r:          r,
		total:      total,
		label:      label,
		start:      now,
		lastReport: now.Add(-time.Second),
		onProgress: onProgress,
	}
}

func (p *progressReader) Read(buf []byte) (int, error) {
	n, err := p.r.Read(buf)
	if n > 0 {
		p.read += int64(n)
		if p.onProgress != nil && (time.Since(p.lastReport) >= 400*time.Millisecond || err == io.EOF) {
			p.lastReport = time.Now()
			elapsed := time.Since(p.start).Seconds()
			if elapsed < 0.1 {
				elapsed = 0.1
			}
			mbRead := float64(p.read) / (1024 * 1024)
			mbTotal := float64(p.total) / (1024 * 1024)
			speed := mbRead / elapsed
			pct := 0.0
			if p.total > 0 {
				pct = float64(p.read) * 100.0 / float64(p.total)
			}
			p.onProgress("upload", fmt.Sprintf("正在上传 %s: %.1f / %.1f MB (%.0f%%, %.1f MB/s)", p.label, mbRead, mbTotal, pct, speed))
		}
	}
	return n, err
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
