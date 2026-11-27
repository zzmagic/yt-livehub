package ssh

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	gossh "golang.org/x/crypto/ssh"

	"yt-livehub/livehub/store"
	"yt-livehub/protocol"
)

// HostKeyMismatchError 表示目标 VPS 的 SSH 主机指纹与已记录指纹不一致。
type HostKeyMismatchError struct {
	Host     string
	Expected string
	Actual   string
}

func (e *HostKeyMismatchError) Error() string {
	return fmt.Sprintf("SSH host key mismatch for %s (expected %s, got %s); reset fingerprint if VPS was reinstalled", e.Host, e.Expected, e.Actual)
}

type poolEntry struct {
	client     *gossh.Client
	credHash   string
	cancelKeep context.CancelFunc
}

// Pool 维护各 VPS 节点的复用 SSH 连接（带 30s Keepalive 与断线自动重建）。
type Pool struct {
	logger       *slog.Logger
	dialTimeout  time.Duration
	keepInterval time.Duration
	onHostKey    func(ctx context.Context, nodeID, fingerprint string) error

	mu      sync.Mutex
	entries map[string]*poolEntry
	closed  bool
}

// NewPool 创建 SSH 连接池。
func NewPool(logger *slog.Logger, onHostKey func(ctx context.Context, nodeID, fingerprint string) error) *Pool {
	if logger == nil {
		logger = slog.Default()
	}
	return &Pool{
		logger:       logger,
		dialTimeout:  15 * time.Second,
		keepInterval: 30 * time.Second,
		onHostKey:    onHostKey,
		entries:      make(map[string]*poolEntry),
	}
}

// GetClient 获取或建立指定节点的复用 SSH 连接。
func (p *Pool) GetClient(ctx context.Context, node store.NodeSecrets) (*gossh.Client, error) {
	sig := credentialSignature(node)

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errors.New("ssh pool is closed")
	}
	if entry, ok := p.entries[node.ID]; ok && entry.credHash == sig {
		c := entry.client
		p.mu.Unlock()
		return c, nil
	}
	p.mu.Unlock()

	client, err := p.dial(ctx, node)
	if err != nil {
		return nil, err
	}

	keepCtx, cancelKeep := context.WithCancel(context.Background())
	entry := &poolEntry{
		client:     client,
		credHash:   sig,
		cancelKeep: cancelKeep,
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		cancelKeep()
		_ = client.Close()
		return nil, errors.New("ssh pool is closed")
	}
	if old, ok := p.entries[node.ID]; ok {
		old.cancelKeep()
		_ = old.client.Close()
	}
	p.entries[node.ID] = entry
	p.mu.Unlock()

	go p.keepaliveLoop(keepCtx, node.ID, entry)
	return client, nil
}

// Invalidate 主动关闭并移除某个节点的缓存 SSH 连接。
func (p *Pool) Invalidate(nodeID string) {
	p.mu.Lock()
	entry, ok := p.entries[nodeID]
	if ok {
		delete(p.entries, nodeID)
	}
	p.mu.Unlock()

	if ok {
		entry.cancelKeep()
		_ = entry.client.Close()
	}
}

// Close 关闭连接池中的全部 SSH 连接。
func (p *Pool) Close() {
	p.mu.Lock()
	p.closed = true
	entries := p.entries
	p.entries = make(map[string]*poolEntry)
	p.mu.Unlock()

	for _, entry := range entries {
		entry.cancelKeep()
		_ = entry.client.Close()
	}
}

// NewTunnelHTTPClient 返回通过节点 SSH 连接转发到远端 127.0.0.1 的 HTTP 客户端。
func (p *Pool) NewTunnelHTTPClient(node store.NodeSecrets, timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			client, err := p.GetClient(ctx, node)
			if err != nil {
				return nil, err
			}
			addr := strings.TrimSpace(node.AgentListenAddr)
			if addr == "" {
				addr = "127.0.0.1:18080"
			}
			conn, err := client.Dial(network, addr)
			if err != nil {
				// 连接可能已半断，失效后重连一次。
				p.Invalidate(node.ID)
				client2, err2 := p.GetClient(ctx, node)
				if err2 != nil {
					return nil, err
				}
				return client2.Dial(network, addr)
			}
			return conn, nil
		},
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
	}
}

// TestConnection 执行一次独立 SSH 连通性测试并返回远端主机基本信息。
func (p *Pool) TestConnection(ctx context.Context, node store.NodeSecrets) (string, error) {
	client, err := p.GetClient(ctx, node)
	if err != nil {
		return "", err
	}
	out, _, err := RunCommand(ctx, client, "uname -s -m")
	if err != nil {
		p.Invalidate(node.ID)
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (p *Pool) dial(ctx context.Context, node store.NodeSecrets) (*gossh.Client, error) {
	auths, err := buildAuthMethods(node)
	if err != nil {
		return nil, err
	}

	hostKeyCB := func(hostname string, _ net.Addr, key gossh.PublicKey) error {
		fp := gossh.FingerprintSHA256(key)
		if node.HostKeyFingerprint == "" {
			if p.onHostKey != nil {
				if err := p.onHostKey(ctx, node.ID, fp); err != nil {
					p.logger.Warn("save learned ssh host key failed", "node_id", node.ID, "error", err)
				}
			}
			return nil
		}
		if node.HostKeyFingerprint != fp {
			return &HostKeyMismatchError{
				Host:     hostname,
				Expected: node.HostKeyFingerprint,
				Actual:   fp,
			}
		}
		return nil
	}

	cfg := &gossh.ClientConfig{
		User:            node.SSHUser,
		Auth:            auths,
		HostKeyCallback: hostKeyCB,
		Timeout:         p.dialTimeout,
	}

	addr := net.JoinHostPort(node.Host, strconv.Itoa(node.SSHPort))
	dialer := &net.Dialer{Timeout: p.dialTimeout}
	rawConn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("tcp dial %s: %w", addr, err)
	}

	// 在握手阶段绑定上下文超时，防止挂死。
	if deadline, ok := ctx.Deadline(); ok {
		_ = rawConn.SetDeadline(deadline)
	} else {
		_ = rawConn.SetDeadline(time.Now().Add(p.dialTimeout))
	}

	sshConn, chans, reqs, err := gossh.NewClientConn(rawConn, addr, cfg)
	if err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("ssh handshake %s: %w", addr, err)
	}
	_ = rawConn.SetDeadline(time.Time{})

	return gossh.NewClient(sshConn, chans, reqs), nil
}

func (p *Pool) keepaliveLoop(ctx context.Context, nodeID string, entry *poolEntry) {
	ticker := time.NewTicker(p.keepInterval)
	defer ticker.Stop()

	failures := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			errCh := make(chan error, 1)
			go func() {
				_, _, err := entry.client.SendRequest("keepalive@openssh.com", true, nil)
				errCh <- err
			}()

			timer := time.NewTimer(10 * time.Second)
			var err error
			select {
			case err = <-errCh:
			case <-timer.C:
				err = errors.New("keepalive timeout")
			case <-ctx.Done():
				timer.Stop()
				return
			}
			timer.Stop()

			if err != nil {
				failures++
				if failures >= 3 {
					p.logger.Warn("ssh keepalive failed 3 times, evicting connection", "node_id", nodeID, "error", err)
					p.evictIfSame(nodeID, entry)
					return
				}
			} else {
				failures = 0
			}
		}
	}
}

func (p *Pool) evictIfSame(nodeID string, target *poolEntry) {
	p.mu.Lock()
	cur, ok := p.entries[nodeID]
	if ok && cur == target {
		delete(p.entries, nodeID)
	}
	p.mu.Unlock()
	if ok && cur == target {
		target.cancelKeep()
		_ = target.client.Close()
	}
}

func buildAuthMethods(node store.NodeSecrets) ([]gossh.AuthMethod, error) {
	var auths []gossh.AuthMethod
	if node.AuthType == protocol.AuthTypePrivateKey || node.SSHPrivateKey != "" {
		if strings.TrimSpace(node.SSHPrivateKey) != "" {
			var (
				signer gossh.Signer
				err    error
			)
			if node.SSHPassword != "" {
				signer, err = gossh.ParsePrivateKeyWithPassphrase([]byte(node.SSHPrivateKey), []byte(node.SSHPassword))
			} else {
				signer, err = gossh.ParsePrivateKey([]byte(node.SSHPrivateKey))
			}
			if err != nil {
				return nil, fmt.Errorf("parse ssh private key: %w", err)
			}
			auths = append(auths, gossh.PublicKeys(signer))
		}
	}
	if node.SSHPassword != "" {
		pw := node.SSHPassword
		auths = append(auths,
			gossh.Password(pw),
			gossh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range questions {
					answers[i] = pw
				}
				return answers, nil
			}),
		)
	}
	if len(auths) == 0 {
		return nil, errors.New("no ssh password or private key configured")
	}
	return auths, nil
}

func credentialSignature(node store.NodeSecrets) string {
	return fmt.Sprintf("%s:%d|%s|%s|%s|%d|%d",
		node.Host, node.SSHPort, node.SSHUser, node.AuthType, node.HostKeyFingerprint,
		len(node.SSHPassword), len(node.SSHPrivateKey))
}

// RunCommand 在已有 SSH 连接上执行单条命令，带上下文取消支持。
func RunCommand(ctx context.Context, client *gossh.Client, command string) (stdout, stderr string, err error) {
	sess, err := client.NewSession()
	if err != nil {
		return "", "", fmt.Errorf("new ssh session: %w", err)
	}
	defer sess.Close()

	var outBuf, errBuf bytes.Buffer
	sess.Stdout = &outBuf
	sess.Stderr = &errBuf

	done := make(chan error, 1)
	go func() {
		done <- sess.Run(command)
	}()

	select {
	case <-ctx.Done():
		_ = sess.Signal(gossh.SIGKILL)
		_ = sess.Close()
		return outBuf.String(), errBuf.String(), ctx.Err()
	case runErr := <-done:
		return outBuf.String(), errBuf.String(), runErr
	}
}
