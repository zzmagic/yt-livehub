package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	hubssh "yt-livehub/livehub/ssh"
	"yt-livehub/livehub/store"
	"yt-livehub/protocol"
)

type mockAgentAPI struct {
	mu          sync.Mutex
	tasks       map[string]protocol.TaskStatus
	stoppedIDs  []string
	startedIDs  []string
	healthErr   error
}

func newMockAgentAPI() *mockAgentAPI {
	return &mockAgentAPI{tasks: make(map[string]protocol.TaskStatus)}
}

func (m *mockAgentAPI) Health(_ context.Context, _ store.NodeSecrets) (*protocol.HealthResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.healthErr != nil {
		return nil, m.healthErr
	}
	active := 0
	for _, t := range m.tasks {
		if t.State.IsActive() {
			active++
		}
	}
	return &protocol.HealthResponse{
		Status:        "ok",
		AgentVersion:  "test",
		FFmpegVersion: "7.0",
		ActiveTasks:   active,
		Metrics:       protocol.HostMetrics{CPUPercent: 12.5, MemPercent: 30.0},
	}, nil
}

func (m *mockAgentAPI) ListTasks(_ context.Context, _ store.NodeSecrets) ([]protocol.TaskStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]protocol.TaskStatus, 0, len(m.tasks))
	for _, t := range m.tasks {
		out = append(out, t)
	}
	return out, nil
}

func (m *mockAgentAPI) StartTask(_ context.Context, _ store.NodeSecrets, spec protocol.TaskSpec) (*protocol.TaskStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	st := protocol.TaskStatus{
		TaskID:      spec.TaskID,
		State:       protocol.TaskStateStreaming,
		PID:         12345,
		BitrateKbps: 2400,
		FPS:         30,
		StartedAt:   &now,
		UpdatedAt:   now,
	}
	m.tasks[spec.TaskID] = st
	m.startedIDs = append(m.startedIDs, spec.TaskID)
	return &st, nil
}

func (m *mockAgentAPI) StopTask(_ context.Context, _ store.NodeSecrets, taskID string) (*protocol.TaskStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.tasks, taskID)
	m.stoppedIDs = append(m.stoppedIDs, taskID)
	st := protocol.TaskStatus{TaskID: taskID, State: protocol.TaskStateIdle, UpdatedAt: time.Now()}
	return &st, nil
}

func (m *mockAgentAPI) CheckFile(_ context.Context, _ store.NodeSecrets, _ string) (*protocol.FileCheckResponse, error) {
	return &protocol.FileCheckResponse{Exists: true, Readable: true}, nil
}

func (m *mockAgentAPI) ProbeDouyin(_ context.Context, _ store.NodeSecrets, _ protocol.DouyinProbeRequest) (*protocol.DouyinProbeResponse, error) {
	return &protocol.DouyinProbeResponse{RoomID: "12345", IsLive: true, HasStream: true}, nil
}

func newTestService(t *testing.T) (*Service, *store.Store, *mockAgentAPI) {
	t.Helper()
	key, _, _ := store.LoadOrCreateMasterKey("", filepath.Join(t.TempDir(), "master.key"))
	c, _ := store.NewCipher(key)
	st, err := store.Open(filepath.Join(t.TempDir(), "hub.db"), c)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	ma := newMockAgentAPI()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := New(st, nil, ma, nil, nil, time.Second, logger)
	return svc, st, ma
}

func TestServiceTaskGuardsAndBidirectionalReconcile(t *testing.T) {
	svc, st, ma := newTestService(t)
	ctx := context.Background()

	// 创建并标记节点为 online。
	node, err := svc.CreateNode(ctx, store.NodeInput{Name: "vps-1", Host: "10.0.0.1", SSHPassword: "pw"})
	if err != nil {
		t.Fatalf("CreateNode: %v", err)
	}
	now := time.Now()
	_ = st.UpdateNodeStatus(ctx, node.ID, protocol.NodeStatusOnline, "dev", "7.0", &now)

	// 1. 允许创建时推流码留空，但启动前必须校验必填。
	resEmpty, err := svc.CreateTask(ctx, store.TaskInput{
		Name:       "placeholder",
		NodeID:     node.ID,
		SourceType: protocol.SourceTypeLocalFile,
		SourcePath: "/v.mp4",
	})
	if err != nil {
		t.Fatalf("CreateTask placeholder: %v", err)
	}
	if _, err := svc.StartTask(ctx, resEmpty.Task.ID); err == nil {
		t.Fatal("expected error starting task without stream key")
	}

	// 补填推流码并启动成功。
	_, err = svc.UpdateTask(ctx, resEmpty.Task.ID, store.TaskInput{
		Name:           "live-1",
		NodeID:         node.ID,
		SourceType:     protocol.SourceTypeLocalFile,
		SourcePath:     "/v.mp4",
		StreamKey:      "key-1111-2222-3333",
		LoopEnabled:    true,
		CopyCodec:      true,
		ReadNativeRate: true,
		AutoRecover:    true,
	})
	if err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
	started, err := svc.StartTask(ctx, resEmpty.Task.ID)
	if err != nil || started.RuntimeState != protocol.TaskStateStreaming {
		t.Fatalf("StartTask failed: err=%v st=%+v", err, started)
	}

	// 2. 运行中任务禁止修改核心推流参数（应返回 409 ConflictError），但允许改名称。
	_, err = svc.UpdateTask(ctx, resEmpty.Task.ID, store.TaskInput{
		Name:           "live-1",
		NodeID:         node.ID,
		SourceType:     protocol.SourceTypeLocalFile,
		SourcePath:     "/other.mp4",
		LoopEnabled:    true,
		CopyCodec:      true,
		ReadNativeRate: true,
		AutoRecover:    true,
	})
	var cErr *ConflictError
	if !errors.As(err, &cErr) || cErr.Code != "TASK_RUNNING" {
		t.Fatalf("expected ConflictError TASK_RUNNING, got %v", err)
	}
	if _, err := svc.UpdateTask(ctx, resEmpty.Task.ID, store.TaskInput{
		Name:           "live-1-renamed",
		NodeID:         node.ID,
		SourceType:     protocol.SourceTypeLocalFile,
		SourcePath:     "/v.mp4",
		LoopEnabled:    true,
		CopyCodec:      true,
		ReadNativeRate: true,
		AutoRecover:    true,
	}); err != nil {
		t.Fatalf("renaming running task should succeed, got %v", err)
	}

	// 3. 运行中任务默认禁止删除。
	if err := svc.DeleteTask(ctx, resEmpty.Task.ID, false); !errors.As(err, &cErr) {
		t.Fatalf("expected ConflictError deleting running task, got %v", err)
	}

	// 4. 双向对账测试：
	// (a) 模拟 Agent 重启丢失任务 -> 巡检自动恢复；
	ma.mu.Lock()
	delete(ma.tasks, resEmpty.Task.ID)
	// (b) 注入一个数据库中已不存在的孤儿任务 -> 巡检自动 stop 清理；
	ma.tasks["orphan-task-999"] = protocol.TaskStatus{TaskID: "orphan-task-999", State: protocol.TaskStateStreaming}
	ma.mu.Unlock()

	svc.PollOnce(ctx)

	ma.mu.Lock()
	_, recovered := ma.tasks[resEmpty.Task.ID]
	_, orphanStillThere := ma.tasks["orphan-task-999"]
	ma.mu.Unlock()
	if !recovered {
		t.Fatal("expected reconciler to auto-recover missing running task")
	}
	if orphanStillThere {
		t.Fatal("expected reconciler to stop orphan task on agent")
	}

	// (c) 模拟数据库已标记 stopped 但 Agent 上仍在跑（节点离线期间停掉的场景）-> 巡检补发 stop。
	_ = st.SetTaskDesiredState(ctx, resEmpty.Task.ID, protocol.DesiredStateStopped)
	svc.PollOnce(ctx)
	ma.mu.Lock()
	_, stillOnAgent := ma.tasks[resEmpty.Task.ID]
	ma.mu.Unlock()
	if stillOnAgent {
		t.Fatal("expected reconciler to send deferred stop to agent")
	}

	// 5. 归档终态测试：再次启动后停止 -> 进入 completed，禁止再启动或编辑，但允许按需查看推流码。
	if _, err := svc.StartTask(ctx, resEmpty.Task.ID); err != nil {
		t.Fatalf("restart before complete test: %v", err)
	}
	stoppedView, err := svc.StopTask(ctx, resEmpty.Task.ID)
	if err != nil || stoppedView.RuntimeState != protocol.TaskStateCompleted || stoppedView.EndedAt == nil {
		t.Fatalf("expected completed state with ended_at, got st=%+v err=%v", stoppedView, err)
	}
	if _, err := svc.StartTask(ctx, resEmpty.Task.ID); !errors.As(err, &cErr) || cErr.Code != "TASK_COMPLETED" {
		t.Fatalf("expected TASK_COMPLETED on restarting completed task, got %v", err)
	}
	if _, err := svc.UpdateTask(ctx, resEmpty.Task.ID, store.TaskInput{Name: "try-edit"}); !errors.As(err, &cErr) || cErr.Code != "TASK_COMPLETED" {
		t.Fatalf("expected TASK_COMPLETED on editing completed task, got %v", err)
	}
	revealed, err := svc.RevealTaskStreamKey(ctx, resEmpty.Task.ID)
	if err != nil || revealed != "key-1111-2222-3333" {
		t.Fatalf("RevealTaskStreamKey got %q err=%v", revealed, err)
	}

	// 6. 循环最大播放时长测试：未开启循环自动归零；开启循环后到时上报 max_duration_stopped 应自动归档为 completed。
	nonLoopRes, err := svc.CreateTask(ctx, store.TaskInput{
		Name:           "non-loop",
		NodeID:         node.ID,
		SourceType:     protocol.SourceTypeLocalFile,
		SourcePath:     "/opt/v.mp4",
		StreamKey:      "key-non-loop-9999",
		LoopEnabled:    false,
		MaxDurationSec: 3600,
	})
	if err != nil {
		t.Fatalf("create non-loop task: %v", err)
	}
	if nonLoopRes.Task.MaxDurationSec != 0 {
		t.Fatalf("expected max_duration_sec=0 when loop disabled, got %d", nonLoopRes.Task.MaxDurationSec)
	}

	loopRes, err := svc.CreateTask(ctx, store.TaskInput{
		Name:           "loop-maxdur",
		NodeID:         node.ID,
		SourceType:     protocol.SourceTypeLocalFile,
		SourcePath:     "/opt/v.mp4",
		StreamKey:      "key-loop-max-8888",
		LoopEnabled:    true,
		MaxDurationSec: 7200,
		AutoRecover:    true,
	})
	if err != nil {
		t.Fatalf("create loop task: %v", err)
	}
	if loopRes.Task.MaxDurationSec != 7200 {
		t.Fatalf("expected max_duration_sec=7200, got %d", loopRes.Task.MaxDurationSec)
	}
	if _, err := svc.StartTask(ctx, loopRes.Task.ID); err != nil {
		t.Fatalf("start loop task: %v", err)
	}
	// 模拟 stream-agent 到时自动下播上报 max_duration_stopped。
	ma.mu.Lock()
	ma.tasks[loopRes.Task.ID] = protocol.TaskStatus{
		TaskID:    loopRes.Task.ID,
		State:     protocol.TaskStateIdle,
		Mode:      "max_duration_stopped",
		LastError: "已达到设定的最大播放时长（2小时），自动停止推流下播",
		UpdatedAt: time.Now(),
	}
	ma.mu.Unlock()

	svc.PollOnce(ctx)
	doneTask, err := svc.GetTask(ctx, loopRes.Task.ID)
	if err != nil {
		t.Fatalf("get completed maxdur task: %v", err)
	}
	if doneTask.RuntimeState != protocol.TaskStateCompleted || doneTask.DesiredState != protocol.DesiredStateStopped {
		t.Fatalf("expected auto-archived completed task on max_duration_stopped, got %+v", doneTask)
	}

	// 7. 视频预览截图本地缓存：写入后无需 SSH 即可直接命中读取，删除与孤儿清理应同步移除缓存文件。
	svc.SetThumbCacheDir(filepath.Join(t.TempDir(), "thumbs"))
	sample := hubssh.VideoPreview{
		Filename:    "demo.mp4",
		DurationSec: 90,
		Thumbnails:  []hubssh.VideoThumbnail{{TimestampSec: 15, DataURL: "data:image/jpeg;base64,AAAA"}},
	}
	svc.saveVideoThumbCache(node.ID, "demo.mp4", sample)
	svc.saveVideoThumbCache(node.ID, "orphan.mp4", sample)

	gotPreview, err := svc.CaptureNodeVideoThumbnails(ctx, node.ID, "demo.mp4", false)
	if err != nil || !gotPreview.Cached || len(gotPreview.Thumbnails) != 1 {
		t.Fatalf("expected cached preview hit without ssh pool, got %+v err=%v", gotPreview, err)
	}

	// 模拟远端目录仅剩 demo.mp4 -> orphan.mp4 缓存应被自动清理。
	svc.pruneNodeThumbCache(node.ID, []hubssh.VideoFile{{Name: "demo.mp4"}})
	if _, ok := svc.loadVideoThumbCache(node.ID, "orphan.mp4"); ok {
		t.Fatal("expected orphan thumbnail cache to be pruned")
	}
	if _, ok := svc.loadVideoThumbCache(node.ID, "demo.mp4"); !ok {
		t.Fatal("expected active video thumbnail cache to be preserved")
	}

	// 单个删除应移除对应缓存。
	svc.deleteVideoThumbCache(node.ID, "demo.mp4")
	if _, ok := svc.loadVideoThumbCache(node.ID, "demo.mp4"); ok {
		t.Fatal("expected deleted video thumbnail cache to be removed")
	}
}
