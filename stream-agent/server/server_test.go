package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"yt-livehub/protocol"
	"yt-livehub/stream-agent/supervisor"
)

func TestServerAuthAndEndpoints(t *testing.T) {
	mockFF := filepath.Join(t.TempDir(), "mock-ff.sh")
	_ = os.WriteFile(mockFF, []byte("#!/bin/sh\nwhile true; do echo 'out_time_us=1000000'; echo 'progress=continue'; sleep 0.1; done\n"), 0o755)
	src := filepath.Join(t.TempDir(), "clip.mp4")
	_ = os.WriteFile(src, []byte("hello"), 0o600)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := supervisor.NewManager(supervisor.Options{
		FFmpegPath:      mockFF,
		StableThreshold: 100 * time.Millisecond,
		StopGracePeriod: 300 * time.Millisecond,
	}, logger)
	defer mgr.StopAll()

	srv := New("secret-agent-token", mockFF, mgr, logger)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. 未带 Token 应返回 401。
	resp, err := http.Get(ts.URL + "/api/v1/health")
	if err != nil {
		t.Fatalf("GET health: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	// 2. 携带正确 Token 访问 health 返回 200。
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/health", nil)
	req.Header.Set("Authorization", "Bearer secret-agent-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET health with token: %v", err)
	}
	var health protocol.HealthResponse
	_ = json.NewDecoder(resp.Body).Decode(&health)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || health.Status != "ok" || len(health.AgentSHA256) != 64 {
		t.Fatalf("unexpected health response: code=%d body=%+v", resp.StatusCode, health)
	}

	// 3. 启动任务 -> 查询 -> 停止任务。
	body, _ := json.Marshal(protocol.TaskSpec{
		SourceType:  protocol.SourceTypeLocalFile,
		SourcePath:  src,
		RTMPURL:     protocol.DefaultYouTubeRTMPURL,
		StreamKey:   "abcd-efgh-ijkl-wxyz",
		LoopEnabled: true,
		CopyCodec:   true,
	})
	startReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/tasks/task-1/start", bytes.NewReader(body))
	startReq.Header.Set("Authorization", "Bearer secret-agent-token")
	resp, err = http.DefaultClient.Do(startReq)
	if err != nil {
		t.Fatalf("POST start: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on start, got %d", resp.StatusCode)
	}

	stopReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/tasks/task-1/stop", nil)
	stopReq.Header.Set("Authorization", "Bearer secret-agent-token")
	resp, err = http.DefaultClient.Do(stopReq)
	if err != nil {
		t.Fatalf("POST stop: %v", err)
	}
	var stopped protocol.TaskStatus
	_ = json.NewDecoder(resp.Body).Decode(&stopped)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || stopped.State != protocol.TaskStateIdle {
		t.Fatalf("unexpected stop response: code=%d st=%+v", resp.StatusCode, stopped)
	}

	// 4. 文件检查接口。
	chkBody, _ := json.Marshal(protocol.FileCheckRequest{Path: src})
	chkReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/files/check", bytes.NewReader(chkBody))
	chkReq.Header.Set("Authorization", "Bearer secret-agent-token")
	resp, err = http.DefaultClient.Do(chkReq)
	if err != nil {
		t.Fatalf("POST files/check: %v", err)
	}
	var chk protocol.FileCheckResponse
	_ = json.NewDecoder(resp.Body).Decode(&chk)
	_ = resp.Body.Close()
	if !chk.Exists || !chk.Readable {
		t.Fatalf("expected readable file, got %+v", chk)
	}
}
