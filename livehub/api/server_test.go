package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"yt-livehub/livehub/service"
	"yt-livehub/livehub/store"
	"yt-livehub/protocol"
)

type stubAgent struct{}

func (stubAgent) Health(context.Context, store.NodeSecrets) (*protocol.HealthResponse, error) {
	return &protocol.HealthResponse{Status: "ok"}, nil
}
func (stubAgent) ListTasks(context.Context, store.NodeSecrets) ([]protocol.TaskStatus, error) {
	return nil, nil
}
func (stubAgent) StartTask(_ context.Context, _ store.NodeSecrets, spec protocol.TaskSpec) (*protocol.TaskStatus, error) {
	now := time.Now()
	return &protocol.TaskStatus{TaskID: spec.TaskID, State: protocol.TaskStateStreaming, StartedAt: &now, UpdatedAt: now}, nil
}
func (stubAgent) StopTask(_ context.Context, _ store.NodeSecrets, id string) (*protocol.TaskStatus, error) {
	return &protocol.TaskStatus{TaskID: id, State: protocol.TaskStateIdle, UpdatedAt: time.Now()}, nil
}
func (stubAgent) CheckFile(context.Context, store.NodeSecrets, string) (*protocol.FileCheckResponse, error) {
	return &protocol.FileCheckResponse{Exists: true, Readable: true}, nil
}
func (stubAgent) ProbeDouyin(context.Context, store.NodeSecrets, protocol.DouyinProbeRequest) (*protocol.DouyinProbeResponse, error) {
	return &protocol.DouyinProbeResponse{RoomID: "12345", IsLive: true, HasStream: true}, nil
}

func TestAPIForcedAuthAndStreamKeyConflict(t *testing.T) {
	ctx := context.Background()
	key, _, _ := store.LoadOrCreateMasterKey("", filepath.Join(t.TempDir(), "master.key"))
	c, _ := store.NewCipher(key)
	st, err := store.Open(filepath.Join(t.TempDir(), "hub.db"), c)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	auth, genPW, err := NewAuthManager(ctx, st, "")
	if err != nil || genPW == "" {
		t.Fatalf("NewAuthManager expected generated password, got pw=%q err=%v", genPW, err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := service.New(st, nil, stubAgent{}, nil, nil, time.Second, logger)
	srv := New(svc, auth, logger)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. 未登录访问受保护接口必须返回 401。
	resp, err := http.Get(ts.URL + "/api/v1/nodes")
	if err != nil {
		t.Fatalf("GET nodes: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without login, got %d", resp.StatusCode)
	}

	// 2. 登录获取 Bearer Token。
	loginBody, _ := json.Marshal(map[string]string{"password": genPW})
	resp, err = http.Post(ts.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(loginBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("login failed: code=%d err=%v", resp.StatusCode, err)
	}
	var loginResp struct {
		Token string `json:"token"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&loginResp)
	_ = resp.Body.Close()
	if loginResp.Token == "" {
		t.Fatal("expected non-empty session token")
	}

	doAuthJSON := func(method, path string, payload any) *http.Response {
		t.Helper()
		var body io.Reader
		if payload != nil {
			b, _ := json.Marshal(payload)
			body = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, ts.URL+path, body)
		req.Header.Set("Authorization", "Bearer "+loginResp.Token)
		req.Header.Set("Content-Type", "application/json")
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, path, err)
		}
		return r
	}

	// 3. 创建节点并标为在线，再创建两个同 Stream Key 任务，验证并发启动第二个返回 409。
	r := doAuthJSON(http.MethodPost, "/api/v1/nodes", store.NodeInput{Name: "sg-1", Host: "1.1.1.1", SSHPassword: "pw"})
	var node service.NodeView
	_ = json.NewDecoder(r.Body).Decode(&node)
	_ = r.Body.Close()
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("create node code=%d", r.StatusCode)
	}
	now := time.Now()
	_ = st.UpdateNodeStatus(ctx, node.ID, protocol.NodeStatusOnline, "dev", "7.0", &now)

	r1 := doAuthJSON(http.MethodPost, "/api/v1/tasks", store.TaskInput{
		Name: "ch1", NodeID: node.ID, SourceType: protocol.SourceTypeLocalFile, SourcePath: "/a.mp4", StreamKey: "dup-key-1234",
	})
	var res1 service.TaskSaveResult
	_ = json.NewDecoder(r1.Body).Decode(&res1)
	_ = r1.Body.Close()

	r2 := doAuthJSON(http.MethodPost, "/api/v1/tasks", store.TaskInput{
		Name: "ch2", NodeID: node.ID, SourceType: protocol.SourceTypeLocalFile, SourcePath: "/b.mp4", StreamKey: "dup-key-1234",
	})
	var res2 service.TaskSaveResult
	_ = json.NewDecoder(r2.Body).Decode(&res2)
	_ = r2.Body.Close()
	if len(res2.DuplicateWarnings) == 0 {
		t.Fatal("expected duplicate stream key warning on creating ch2")
	}

	rs1 := doAuthJSON(http.MethodPost, "/api/v1/tasks/"+res1.Task.ID+"/start", nil)
	_ = rs1.Body.Close()
	if rs1.StatusCode != http.StatusOK {
		t.Fatalf("start ch1 expected 200, got %d", rs1.StatusCode)
	}

	rs2 := doAuthJSON(http.MethodPost, "/api/v1/tasks/"+res2.Task.ID+"/start", nil)
	_ = rs2.Body.Close()
	if rs2.StatusCode != http.StatusConflict {
		t.Fatalf("start duplicate stream key ch2 expected 409, got %d", rs2.StatusCode)
	}
}
