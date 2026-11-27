package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"yt-livehub/protocol"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	key, _, err := LoadOrCreateMasterKey("", filepath.Join(t.TempDir(), "master.key"))
	if err != nil {
		t.Fatalf("LoadOrCreateMasterKey: %v", err)
	}
	c, err := NewCipher(key)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	st, err := Open(filepath.Join(t.TempDir(), "test.db"), c)
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestCipherRandomNonceAndDeterministicHMAC(t *testing.T) {
	key, created, err := LoadOrCreateMasterKey("", filepath.Join(t.TempDir(), "master.key"))
	if err != nil || !created {
		t.Fatalf("expected created key, created=%v err=%v", created, err)
	}
	c, err := NewCipher(key)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}

	e1, err := c.Encrypt("my-root-password")
	if err != nil {
		t.Fatalf("Encrypt 1: %v", err)
	}
	e2, err := c.Encrypt("my-root-password")
	if err != nil {
		t.Fatalf("Encrypt 2: %v", err)
	}
	if e1 == e2 {
		t.Fatalf("expected unique random nonce per encryption, got identical %q", e1)
	}
	if strings.Contains(e1, "my-root-password") {
		t.Fatalf("ciphertext contains plaintext")
	}
	p1, err := c.Decrypt(e1)
	if err != nil || p1 != "my-root-password" {
		t.Fatalf("Decrypt got %q err=%v", p1, err)
	}

	h1 := c.HashStreamKey("abcd-1234-wxyz")
	h2 := c.HashStreamKey("  abcd-1234-wxyz ")
	if h1 == "" || h1 != h2 {
		t.Fatalf("expected deterministic HMAC, h1=%q h2=%q", h1, h2)
	}
}

func TestStoreNodeTaskEncryptionAndUniqueRunningStreamKey(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	n1, err := st.CreateNode(ctx, NodeInput{
		Name:        "vps-sg-1",
		Host:        "10.0.0.1",
		SSHPassword: "root-secret-pw",
	})
	if err != nil {
		t.Fatalf("CreateNode: %v", err)
	}
	if !n1.HasPassword {
		t.Fatal("expected HasPassword=true")
	}

	// 编辑节点留空密码应保留原密码。
	_, err = st.UpdateNode(ctx, n1.ID, NodeInput{
		Name: "vps-sg-1-renamed",
		Host: "10.0.0.1",
	})
	if err != nil {
		t.Fatalf("UpdateNode: %v", err)
	}
	secNode, err := st.GetNodeWithSecrets(ctx, n1.ID)
	if err != nil || secNode.SSHPassword != "root-secret-pw" || secNode.AgentToken == "" {
		t.Fatalf("expected preserved password and agent token, got err=%v pw=%q tokLen=%d", err, secNode.SSHPassword, len(secNode.AgentToken))
	}

	n2, err := st.CreateNode(ctx, NodeInput{Name: "vps-jp-2", Host: "10.0.0.2", SSHPassword: "pw2"})
	if err != nil {
		t.Fatalf("CreateNode 2: %v", err)
	}

	// 两个不同节点配置了同一个 Stream Key。
	t1, err := st.CreateTask(ctx, TaskInput{
		Name:           "live-ch-1",
		NodeID:         n1.ID,
		SourceType:     protocol.SourceTypeLocalFile,
		SourcePath:     "/videos/a.mp4",
		StreamKey:      "yt-shared-key-9999",
		LoopEnabled:    true,
		CopyCodec:      true,
		ReadNativeRate: true,
		AutoRecover:    true,
	})
	if err != nil {
		t.Fatalf("CreateTask 1: %v", err)
	}
	if t1.StreamKeyMasked != "yt-s****9999" {
		t.Fatalf("unexpected masked key: %q", t1.StreamKeyMasked)
	}

	t2, err := st.CreateTask(ctx, TaskInput{
		Name:        "live-ch-2",
		NodeID:      n2.ID,
		SourceType:  protocol.SourceTypeLocalFile,
		SourcePath:  "/videos/b.mp4",
		StreamKey:   "yt-shared-key-9999",
		LoopEnabled: true,
		CopyCodec:   true,
	})
	if err != nil {
		t.Fatalf("CreateTask 2: %v", err)
	}

	// 启动 t1 成功。
	if err := st.SetTaskDesiredState(ctx, t1.ID, protocol.DesiredStateRunning); err != nil {
		t.Fatalf("SetTaskDesiredState t1 running: %v", err)
	}

	// 并发启动使用同一 Stream Key 的 t2，应被 SQLite 部分唯一索引原子拦截并返回 StreamKeyConflictError。
	err = st.SetTaskDesiredState(ctx, t2.ID, protocol.DesiredStateRunning)
	var conflictErr *StreamKeyConflictError
	if !errors.As(err, &conflictErr) {
		t.Fatalf("expected StreamKeyConflictError, got %v", err)
	}
	if conflictErr.ConflictTaskID != t1.ID {
		t.Fatalf("expected conflict with %s, got %+v", t1.ID, conflictErr)
	}

	// 停止 t1 后，t2 可以正常启动。
	if err := st.SetTaskDesiredState(ctx, t1.ID, protocol.DesiredStateStopped); err != nil {
		t.Fatalf("stop t1: %v", err)
	}
	if err := st.SetTaskDesiredState(ctx, t2.ID, protocol.DesiredStateRunning); err != nil {
		t.Fatalf("start t2 after t1 stopped: %v", err)
	}

	// 含任务的节点不能直接删除。
	if err := st.DeleteNode(ctx, n1.ID); !errors.Is(err, ErrNodeHasTasks) {
		t.Fatalf("expected ErrNodeHasTasks, got %v", err)
	}

	// 更新任务时留空 StreamKey 应保留原值。
	_, err = st.UpdateTask(ctx, t1.ID, TaskInput{
		Name:       "live-ch-1-updated",
		NodeID:     n1.ID,
		SourceType: protocol.SourceTypeLocalFile,
		SourcePath: "/videos/a2.mp4",
	})
	if err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
	t1Sec, err := st.GetTaskWithSecret(ctx, t1.ID)
	if err != nil || t1Sec.StreamKey != "yt-shared-key-9999" {
		t.Fatalf("expected preserved stream key, got %q err=%v", t1Sec.StreamKey, err)
	}
}
