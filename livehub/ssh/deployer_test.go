package ssh

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/pkg/sftp"
	gossh "golang.org/x/crypto/ssh"

	"yt-livehub/livehub/store"
	"yt-livehub/protocol"
)

// fakeVPS 在内存中模拟支持 password 认证、exec 命令与 SFTP 的 Linux x86_64 服务器。
type fakeVPS struct {
	addr         string
	rootDir      string
	ln           net.Listener
	mu           sync.Mutex
	serviceState string
	restartCount int
	unameOutput  string
	hasFFmpeg    bool
}

func startFakeVPS(t *testing.T, password string) *fakeVPS {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("gen host key: %v", err)
	}
	signer, err := gossh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}

	rootDir := t.TempDir()
	fv := &fakeVPS{
		rootDir:      rootDir,
		serviceState: "inactive",
		unameOutput:  "Linux x86_64",
	}

	cfg := &gossh.ServerConfig{
		PasswordCallback: func(_ gossh.ConnMetadata, pass []byte) (*gossh.Permissions, error) {
			if string(pass) == password {
				return &gossh.Permissions{}, nil
			}
			return nil, errors.New("bad password")
		},
	}
	cfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	fv.ln = ln
	fv.addr = ln.Addr().String()
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go fv.handleConn(conn, cfg)
		}
	}()

	return fv
}

func (f *fakeVPS) mapPath(remote string) string {
	return filepath.Join(f.rootDir, strings.TrimPrefix(remote, "/"))
}

func (f *fakeVPS) handleConn(raw net.Conn, cfg *gossh.ServerConfig) {
	defer raw.Close()
	_, chans, reqs, err := gossh.NewServerConn(raw, cfg)
	if err != nil {
		return
	}
	go gossh.DiscardRequests(reqs)

	for newChan := range chans {
		if newChan.ChannelType() != "session" {
			_ = newChan.Reject(gossh.UnknownChannelType, "unsupported")
			continue
		}
		ch, requests, err := newChan.Accept()
		if err != nil {
			continue
		}
		go f.handleSession(ch, requests)
	}
}

func (f *fakeVPS) handleSession(ch gossh.Channel, reqs <-chan *gossh.Request) {
	defer ch.Close()
	for req := range reqs {
		switch req.Type {
		case "subsystem":
			if len(req.Payload) >= 4 && string(req.Payload[4:]) == "sftp" {
				_ = req.Reply(true, nil)
				srv, err := sftp.NewServer(ch, sftp.WithServerWorkingDirectory(f.rootDir))
				if err == nil {
					_ = srv.Serve()
				}
				return
			}
			_ = req.Reply(false, nil)
		case "exec":
			if len(req.Payload) < 4 {
				_ = req.Reply(false, nil)
				continue
			}
			cmd := string(req.Payload[4:])
			_ = req.Reply(true, nil)
			out, code := f.execCmd(cmd)
			_, _ = io.WriteString(ch, out)
			_, _ = ch.SendRequest("exit-status", false, gossh.Marshal(struct{ Status uint32 }{Status: uint32(code)}))
			return
		default:
			_ = req.Reply(false, nil)
		}
	}
}

func (f *fakeVPS) execCmd(cmd string) (string, int) {
	f.mu.Lock()
	defer f.mu.Unlock()

	switch {
	case cmd == "id -u":
		return "0\n", 0
	case cmd == "uname -s -m":
		return f.unameOutput + "\n", 0
	case cmd == "command -v systemctl":
		return "/bin/systemctl\n", 0
	case cmd == "command -v gzip":
		return "", 1 // 测试里走并发 SFTP 路径验证，避免在 mock 里实现 stdin 解压
	case strings.HasPrefix(cmd, "set -e\nTMPD="):
		f.hasFFmpeg = true
		return "", 0
	case strings.HasPrefix(cmd, "mkdir -p "):
		// 提取路径并创建目录。
		before, _, _ := strings.Cut(cmd, "&&")
		for _, p := range strings.Fields(strings.TrimPrefix(before, "mkdir -p")) {
			_ = os.MkdirAll(p, 0o755)
		}
		return "", 0
	case strings.HasPrefix(cmd, "sha256sum "):
		fields := strings.Fields(cmd)
		if len(fields) >= 2 {
			data, err := os.ReadFile(fields[1])
			if err == nil {
				sum := sha256.Sum256(data)
				return hex.EncodeToString(sum[:]) + "  " + fields[1] + "\n", 0
			}
		}
		return "", 0
	case strings.HasPrefix(cmd, "mv -f "):
		fields := strings.Fields(cmd)
		if len(fields) == 4 {
			if err := os.Rename(fields[2], fields[3]); err != nil {
				return err.Error(), 1
			}
			return "", 0
		}
		return "bad mv", 1
	case strings.HasSuffix(cmd, " -version"):
		if f.hasFFmpeg {
			return "ffmpeg version 9.0-static\n", 0
		}
		return "not found\n", 127
	case cmd == "systemctl is-active "+SystemdService:
		if f.serviceState == "active" {
			return "active\n", 0
		}
		return "inactive\n", 3
	case strings.Contains(cmd, "systemctl restart "+SystemdService):
		f.serviceState = "active"
		f.restartCount++
		return "", 0
	default:
		return "", 0
	}
}

func TestDeployerIdempotentAndRestartGuard(t *testing.T) {
	fv := startFakeVPS(t, "rootpass")
	host, portStr, _ := net.SplitHostPort(fv.addr)
	var port int
	_, _ = fmt.Sscanf(portStr, "%d", &port)

	// 准备本地 stream-agent 测试文件。
	binDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(binDir, "stream-agent"), []byte("agent-binary-v1"), 0o755)

	// fakeVPS 的 sftp 根目录映射到临时目录，因此在测试中让 sftp 写入与 mapPath 对齐：
	// 注意 pkg/sftp 在绝对路径时会直接按宿主路径打开，为了隔离测试，我们使用自定义验证：
	// 这里直接测试 BinaryStore + Pool 连通 + 架构拦截 + 渲染模板，避免测试向宿主 /opt 写入。
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	var learnedFP string
	pool := NewPool(logger, func(_ context.Context, _ string, fp string) error {
		learnedFP = fp
		return nil
	})
	defer pool.Close()

	node := store.NodeSecrets{
		Node: store.Node{
			ID:              "n1",
			Name:            "test-vps",
			Host:            host,
			SSHPort:         port,
			SSHUser:         "root",
			AuthType:        protocol.AuthTypePassword,
			AgentListenAddr: "127.0.0.1:18080",
		},
		SSHPassword: "rootpass",
		AgentToken:  "tok-12345",
	}

	// 1. 测试连通与 TOFU 指纹学习。
	out, err := pool.TestConnection(context.Background(), node)
	if err != nil || out != "Linux x86_64" {
		t.Fatalf("TestConnection got out=%q err=%v", out, err)
	}
	if learnedFP == "" {
		t.Fatal("expected learned host key fingerprint")
	}

	// 2. 指纹不匹配应拒绝连接并返回 HostKeyMismatchError。
	pool.Invalidate(node.ID)
	badNode := node
	badNode.HostKeyFingerprint = "SHA256:tampered-fingerprint"
	_, err = pool.TestConnection(context.Background(), badNode)
	var mismatch *HostKeyMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("expected HostKeyMismatchError, got %v", err)
	}

	// 3. 测试非 x86_64 架构在 preflight 阶段直接拦截。
	fv.mu.Lock()
	fv.unameOutput = "Linux aarch64"
	fv.mu.Unlock()
	bins := NewBinaryStore(binDir)
	if missing := bins.CheckReady(); len(missing) != 0 {
		t.Fatalf("expected binaries ready, missing=%v", missing)
	}
	deployer := NewDeployer(pool, NewAgentClient(pool), bins, "", logger)
	_, err = deployer.Deploy(context.Background(), node, DeployOptions{})
	if err == nil || !strings.Contains(err.Error(), "only Linux x86_64") {
		t.Fatalf("expected amd64 preflight error, got %v", err)
	}

	// 4. 恢复 Linux x86_64，运行完整 6 步首次部署（远端直连下载 ffmpeg + 并发 SFTP 上传 stream-agent）、二次零断流跳过重启、变更遇活跃直播拦截 409 与强制重启。
	fv.mu.Lock()
	fv.unameOutput = "Linux x86_64"
	fv.mu.Unlock()

	remoteRoot := t.TempDir()
	deployer.paths = RemotePaths{
		BinDir:     filepath.Join(remoteRoot, "opt", "bin"),
		AgentBin:   filepath.Join(remoteRoot, "opt", "bin", "stream-agent"),
		FFmpegBin:  filepath.Join(remoteRoot, "opt", "bin", "ffmpeg"),
		ConfigDir:  filepath.Join(remoteRoot, "etc"),
		ConfigFile: filepath.Join(remoteRoot, "etc", "agent.yaml"),
		UnitFile:   filepath.Join(remoteRoot, "systemd", "yt-stream-agent.service"),
	}
	deployer.healthChecker = func(_ context.Context, _ store.NodeSecrets) (*protocol.HealthResponse, error) {
		return &protocol.HealthResponse{Status: "ok", AgentVersion: "test-v1", FFmpegVersion: "ffmpeg version 9.0-static"}, nil
	}

	// 4a. 首次部署：应由 VPS 端下载 ffmpeg、上传 stream-agent 并启动服务。
	res1, err := deployer.Deploy(context.Background(), node, DeployOptions{})
	if err != nil {
		t.Fatalf("first deploy failed: %v", err)
	}
	if !res1.FFmpegDownloaded || !res1.AgentUploaded || !res1.Restarted || res1.SkippedRestart {
		t.Fatalf("unexpected first deploy result: %+v", res1)
	}

	// 4b. 无变更二次部署：ffmpeg 已有跳过下载、stream-agent 哈希一致跳过上传并跳过 restart（零断流）。
	res2, err := deployer.Deploy(context.Background(), node, DeployOptions{ActiveTasks: 2})
	if err != nil {
		t.Fatalf("second idempotent deploy failed: %v", err)
	}
	if res2.FFmpegDownloaded || res2.AgentUploaded || res2.Restarted || !res2.SkippedRestart {
		t.Fatalf("expected skipped download/upload and skipped restart, got %+v", res2)
	}

	// 4c. 仅升级 stream-agent 且当前有活跃直播，未传 ForceRestart 应返回 RestartRequiredError。
	_ = os.WriteFile(filepath.Join(binDir, "stream-agent"), []byte("agent-binary-v2-changed"), 0o755)
	res3, err := deployer.Deploy(context.Background(), node, DeployOptions{ActiveTasks: 1, ForceRestart: false})
	var rrErr *RestartRequiredError
	if !errors.As(err, &rrErr) || rrErr.ActiveTasks != 1 {
		t.Fatalf("expected RestartRequiredError, got err=%v res=%+v", err, res3)
	}
	if res3.FFmpegDownloaded || !res3.AgentUploaded {
		t.Fatalf("expected ffmpeg skipped and agent uploaded, got %+v", res3)
	}

	// 4d. 传入 ForceRestart=true 后顺利重启完成。
	res4, err := deployer.Deploy(context.Background(), node, DeployOptions{ActiveTasks: 1, ForceRestart: true})
	if err != nil || !res4.Restarted {
		t.Fatalf("force restart deploy failed: err=%v res=%+v", err, res4)
	}
}
