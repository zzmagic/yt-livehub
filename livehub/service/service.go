package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"sync"
	"time"

	hubssh "yt-livehub/livehub/ssh"
	"yt-livehub/livehub/store"
	"yt-livehub/protocol"
)

// ConflictError 表示业务规则或状态冲突（映射为 HTTP 409）。
type ConflictError struct {
	Message string
	Code    string
	Details any
}

func (e *ConflictError) Error() string { return e.Message }

// ValidationError 表示客户端入参校验失败（映射为 HTTP 400）。
type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

// AgentAPI 抽象对远端 stream-agent 的调用，便于生产走 SSH 隧道、单测注入内存 Mock。
type AgentAPI interface {
	Health(ctx context.Context, node store.NodeSecrets) (*protocol.HealthResponse, error)
	ListTasks(ctx context.Context, node store.NodeSecrets) ([]protocol.TaskStatus, error)
	StartTask(ctx context.Context, node store.NodeSecrets, spec protocol.TaskSpec) (*protocol.TaskStatus, error)
	StopTask(ctx context.Context, node store.NodeSecrets, taskID string) (*protocol.TaskStatus, error)
	CheckFile(ctx context.Context, node store.NodeSecrets, filePath string) (*protocol.FileCheckResponse, error)
	ProbeDouyin(ctx context.Context, node store.NodeSecrets, req protocol.DouyinProbeRequest) (*protocol.DouyinProbeResponse, error)
}

// NodeView 合并持久化节点与内存中的实时资源指标、运行哈希及部署进度。
type NodeView struct {
	store.Node
	ActiveTasks       int                   `json:"active_tasks"`
	Metrics           *protocol.HostMetrics `json:"metrics,omitempty"`
	DeployProgress    string                `json:"deploy_progress,omitempty"`
	AgentSHA256        string                `json:"agent_sha256,omitempty"`
	LatestAgentSHA256  string                `json:"latest_agent_sha256,omitempty"`
	LatestAgentVersion string                `json:"latest_agent_version,omitempty"`
	UpdateAvailable    bool                  `json:"update_available"`
}

// TaskLiveMetrics 仅保存在内存中的高频实时推流指标（不每 5 秒写 SQLite）。
type TaskLiveMetrics struct {
	Mode        string    `json:"mode,omitempty"`
	PID         int       `json:"pid,omitempty"`
	BitrateKbps float64   `json:"bitrate_kbps,omitempty"`
	FPS         float64   `json:"fps,omitempty"`
	Speed       string    `json:"speed,omitempty"`
	UptimeSec   int64     `json:"uptime_sec,omitempty"`
	AnchorName  string    `json:"anchor_name,omitempty"`
	RoomTitle   string    `json:"room_title,omitempty"`
	RecentLogs  string    `json:"recent_logs,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// TaskView 合并持久化任务与内存中的高频推流指标。
type TaskView struct {
	store.Task
	Mode        string  `json:"mode,omitempty"`
	PID         int     `json:"pid,omitempty"`
	BitrateKbps float64 `json:"bitrate_kbps,omitempty"`
	FPS         float64 `json:"fps,omitempty"`
	Speed       string  `json:"speed,omitempty"`
	UptimeSec   int64   `json:"uptime_sec,omitempty"`
	AnchorName  string  `json:"anchor_name,omitempty"`
	RoomTitle   string  `json:"room_title,omitempty"`
	RecentLogs  string  `json:"recent_logs,omitempty"`
}

// TaskSaveResult 在创建/更新任务时附带同 Stream Key 的温和提醒。
type TaskSaveResult struct {
	Task              TaskView `json:"task"`
	DuplicateWarnings []string `json:"duplicate_warnings,omitempty"`
}

// OverviewSummary 是仪表盘总览数据结构。
type OverviewSummary struct {
	TotalNodes      int      `json:"total_nodes"`
	OnlineNodes     int      `json:"online_nodes"`
	OfflineNodes    int      `json:"offline_nodes"`
	PendingNodes    int      `json:"pending_nodes"`
	TotalTasks      int      `json:"total_tasks"`
	StreamingTasks  int      `json:"streaming_tasks"`
	Reconnecting    int      `json:"reconnecting_tasks"`
	ErrorTasks      int      `json:"error_tasks"`
	IdleTasks       int      `json:"idle_tasks"`
	AgentBinDir     string   `json:"agent_bin_dir"`
	MissingBinaries []string `json:"missing_binaries,omitempty"`
}

// Service 协调节点管理、部署、任务调度、内存指标缓存与后台双向巡检。
type Service struct {
	store        *store.Store
	pool         *hubssh.Pool
	agent        AgentAPI
	deployer     *hubssh.Deployer
	binaries      *hubssh.BinaryStore
	thumbCacheDir string
	pollInterval  time.Duration
	logger       *slog.Logger

	memMu          sync.RWMutex
	nodeMetrics    map[string]protocol.HostMetrics
	nodeActive     map[string]int
	nodeFailures   map[string]int
	nodeAgentSHA   map[string]string
	taskLive       map[string]TaskLiveMetrics
	deploying      map[string]bool
	deployProgress map[string]string
	transfers      map[string]*VideoTransfer
}

// New 创建核心业务服务实例。
func New(
	st *store.Store,
	pool *hubssh.Pool,
	agent AgentAPI,
	deployer *hubssh.Deployer,
	binaries *hubssh.BinaryStore,
	pollInterval time.Duration,
	logger *slog.Logger,
) *Service {
	if pollInterval <= 0 {
		pollInterval = 5 * time.Second
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		store:        st,
		pool:         pool,
		agent:        agent,
		deployer:     deployer,
		binaries:     binaries,
		pollInterval: pollInterval,
		logger:       logger,
		nodeMetrics:    make(map[string]protocol.HostMetrics),
		nodeActive:     make(map[string]int),
		nodeFailures:   make(map[string]int),
		nodeAgentSHA:   make(map[string]string),
		taskLive:       make(map[string]TaskLiveMetrics),
		deploying:      make(map[string]bool),
		deployProgress: make(map[string]string),
		transfers:      make(map[string]*VideoTransfer),
	}
}

// SetThumbCacheDir 设置视频预览截图的本地持久化缓存目录（默认为空表示不持久化）。
func (s *Service) SetThumbCacheDir(dir string) {
	s.memMu.Lock()
	s.thumbCacheDir = dir
	s.memMu.Unlock()
}

// RecoverStuckDeploys 在控制端启动时恢复上次异常中断卡在 deploying 的节点状态。
func (s *Service) RecoverStuckDeploys(ctx context.Context) {
	if n, err := s.store.ResetStuckDeployingNodes(ctx); err == nil && n > 0 {
		s.logger.Warn("reset stuck deploying nodes from previous run", "count", n)
	}
}

// Overview 返回系统总览统计。
func (s *Service) Overview(ctx context.Context) (OverviewSummary, error) {
	nodes, err := s.store.ListNodes(ctx)
	if err != nil {
		return OverviewSummary{}, err
	}
	tasks, err := s.store.ListTasks(ctx, "")
	if err != nil {
		return OverviewSummary{}, err
	}

	ov := OverviewSummary{
		TotalNodes: len(nodes),
		TotalTasks: len(tasks),
	}
	if s.binaries != nil {
		ov.AgentBinDir = s.binaries.Dir()
		ov.MissingBinaries = s.binaries.CheckReady()
	}

	for _, n := range nodes {
		switch n.Status {
		case protocol.NodeStatusOnline:
			ov.OnlineNodes++
		case protocol.NodeStatusOffline, protocol.NodeStatusDeployFailed:
			ov.OfflineNodes++
		default:
			ov.PendingNodes++
		}
	}
	for _, t := range tasks {
		switch t.RuntimeState {
		case protocol.TaskStateStreaming, protocol.TaskStateStarting, protocol.TaskStateFallback:
			ov.StreamingTasks++
		case protocol.TaskStateReconnecting, protocol.TaskStateWaiting:
			ov.Reconnecting++
		case protocol.TaskStateError:
			ov.ErrorTasks++
		default:
			ov.IdleTasks++
		}
	}
	return ov, nil
}

// ListNodes 列出全部 VPS 节点及其实时内存指标与更新检测状态。
func (s *Service) ListNodes(ctx context.Context) ([]NodeView, error) {
	nodes, err := s.store.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	latestSHA, latestVer := "", ""
	if s.binaries != nil {
		latestSHA = s.binaries.CurrentAgentSHA256()
		latestVer = s.binaries.CurrentAgentVersion()
	}

	s.memMu.RLock()
	defer s.memMu.RUnlock()

	views := make([]NodeView, 0, len(nodes))
	for _, n := range nodes {
		views = append(views, s.buildNodeViewLocked(n, latestSHA, latestVer))
	}
	return views, nil
}

// GetNode 查询单个节点视图。
func (s *Service) GetNode(ctx context.Context, id string) (NodeView, error) {
	n, err := s.store.GetNode(ctx, id)
	if err != nil {
		return NodeView{}, err
	}
	latestSHA, latestVer := "", ""
	if s.binaries != nil {
		latestSHA = s.binaries.CurrentAgentSHA256()
		latestVer = s.binaries.CurrentAgentVersion()
	}
	s.memMu.RLock()
	defer s.memMu.RUnlock()
	return s.buildNodeViewLocked(n, latestSHA, latestVer), nil
}

func (s *Service) buildNodeViewLocked(n store.Node, latestSHA, latestVer string) NodeView {
	remoteSHA := s.nodeAgentSHA[n.ID]
	v := NodeView{
		Node:               n,
		ActiveTasks:        s.nodeActive[n.ID],
		DeployProgress:     s.deployProgress[n.ID],
		AgentSHA256:        remoteSHA,
		LatestAgentSHA256:  latestSHA,
		LatestAgentVersion: latestVer,
		UpdateAvailable:    n.Status == protocol.NodeStatusOnline && latestSHA != "" && remoteSHA != latestSHA,
	}
	if m, ok := s.nodeMetrics[n.ID]; ok {
		mc := m
		v.Metrics = &mc
	}
	return v
}

// CreateNode 新增 VPS 节点。
func (s *Service) CreateNode(ctx context.Context, in store.NodeInput) (NodeView, error) {
	n, err := s.store.CreateNode(ctx, in)
	if err != nil {
		return NodeView{}, &ValidationError{Message: err.Error()}
	}
	_ = s.store.AddEvent(ctx, "node", n.ID, "node_created", "info", fmt.Sprintf("添加 VPS 节点 %s (%s:%d)", n.Name, n.Host, n.SSHPort), "")
	return NodeView{Node: n}, nil
}

// UpdateNode 更新节点信息并使旧 SSH 连接失效。
func (s *Service) UpdateNode(ctx context.Context, id string, in store.NodeInput) (NodeView, error) {
	n, err := s.store.UpdateNode(ctx, id, in)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return NodeView{}, err
		}
		return NodeView{}, &ValidationError{Message: err.Error()}
	}
	if s.pool != nil {
		s.pool.Invalidate(id)
	}
	_ = s.store.AddEvent(ctx, "node", n.ID, "node_updated", "info", fmt.Sprintf("更新 VPS 节点配置 %s", n.Name), "")
	return s.GetNode(ctx, id)
}

// DeleteNode 删除节点（若存在关联任务返回 409）。
func (s *Service) DeleteNode(ctx context.Context, id string) error {
	if err := s.store.DeleteNode(ctx, id); err != nil {
		if errors.Is(err, store.ErrNodeHasTasks) {
			return &ConflictError{
				Message: "该节点下仍有推流任务，请先删除或迁移任务后再删除节点",
				Code:    "NODE_HAS_TASKS",
			}
		}
		return err
	}
	if s.pool != nil {
		s.pool.Invalidate(id)
	}
	s.memMu.Lock()
	delete(s.nodeMetrics, id)
	delete(s.nodeActive, id)
	delete(s.nodeFailures, id)
	delete(s.nodeAgentSHA, id)
	s.memMu.Unlock()
	s.deleteNodeThumbCache(id)
	_ = s.store.AddEvent(ctx, "node", id, "node_deleted", "info", "删除 VPS 节点", "")
	return nil
}

// ResetNodeHostKey 清空节点记录的 SSH 指纹。
func (s *Service) ResetNodeHostKey(ctx context.Context, id string) error {
	if err := s.store.ResetNodeHostKey(ctx, id); err != nil {
		return err
	}
	if s.pool != nil {
		s.pool.Invalidate(id)
	}
	_ = s.store.AddEvent(ctx, "node", id, "host_key_reset", "warn", "已重置节点 SSH Host Key 指纹", "")
	return nil
}

// TestNodeSSH 测试节点 SSH 连通性并返回系统信息。
func (s *Service) TestNodeSSH(ctx context.Context, id string) (string, error) {
	node, err := s.store.GetNodeWithSecrets(ctx, id)
	if err != nil {
		return "", err
	}
	if s.pool == nil {
		return "", errors.New("ssh pool not initialized")
	}
	return s.pool.TestConnection(ctx, node)
}

// DeployNode 执行 6 步 SSH 幂等部署；若有直播运行且需重启而未传 forceRestart，返回 ConflictError(RESTART_REQUIRED)。
func (s *Service) DeployNode(ctx context.Context, id string, forceRestart bool) (*hubssh.DeployResult, error) {
	node, err := s.store.GetNodeWithSecrets(ctx, id)
	if err != nil {
		return nil, err
	}

	s.memMu.Lock()
	if s.deploying[id] {
		s.memMu.Unlock()
		return nil, &ConflictError{Message: "该节点正在部署中，请稍候", Code: "DEPLOY_IN_PROGRESS"}
	}
	s.deploying[id] = true
	s.deployProgress[id] = "准备开始部署..."
	activeTasks := s.nodeActive[id]
	s.memMu.Unlock()

	defer func() {
		s.memMu.Lock()
		delete(s.deploying, id)
		delete(s.deployProgress, id)
		s.memMu.Unlock()
	}()

	// 若内存活跃数为 0，再查一次库中 desired=running 任务数作为保守保护。
	if activeTasks == 0 {
		if tasks, err := s.store.ListTasks(ctx, id); err == nil {
			for _, t := range tasks {
				if t.DesiredState == protocol.DesiredStateRunning || t.RuntimeState.IsActive() {
					activeTasks++
				}
			}
		}
	}

	prevStatus := node.Status
	_ = s.store.UpdateNodeStatus(ctx, id, protocol.NodeStatusDeploying, "", "", nil)
	_ = s.store.AddEvent(ctx, "node", id, "deploy_started", "info", fmt.Sprintf("开始部署 stream-agent（force_restart=%v）", forceRestart), "")

	res, deployErr := s.deployer.Deploy(ctx, node, hubssh.DeployOptions{
		ForceRestart: forceRestart,
		ActiveTasks:  activeTasks,
		OnStep: func(step, msg string) {
			s.memMu.Lock()
			s.deployProgress[id] = fmt.Sprintf("[%s] %s", step, msg)
			s.memMu.Unlock()
		},
	})

	if deployErr != nil {
		var rrErr *hubssh.RestartRequiredError
		if errors.As(deployErr, &rrErr) {
			// 需要用户二次确认，恢复节点原状态，不记为部署失败。
			_ = s.store.UpdateNodeStatus(ctx, id, prevStatus, "", "", nil)
			return res, &ConflictError{
				Message: rrErr.Error(),
				Code:    "RESTART_REQUIRED",
				Details: map[string]any{"active_tasks": rrErr.ActiveTasks},
			}
		}

		stepsJSON, _ := json.Marshal(res.Steps)
		_ = s.store.UpdateNodeDeployResult(ctx, id, protocol.NodeStatusDeployFailed, "", "", deployErr.Error())
		_ = s.store.AddEvent(ctx, "node", id, "deploy_failed", "error", "部署失败: "+deployErr.Error(), string(stepsJSON))
		return res, deployErr
	}

	stepsJSON, _ := json.Marshal(res.Steps)
	_ = s.store.UpdateNodeDeployResult(ctx, id, protocol.NodeStatusOnline, res.AgentVersion, res.FFmpegVersion, "")
	s.memMu.Lock()
	s.nodeFailures[id] = 0
	if res.AgentSHA256 != "" {
		s.nodeAgentSHA[id] = res.AgentSHA256
	}
	s.memMu.Unlock()

	summary := "部署成功并在线"
	if res.SkippedRestart {
		summary = "部署校验完成（无变更，跳过重启，零断流）"
	}
	_ = s.store.AddEvent(ctx, "node", id, "deploy_succeeded", "info", summary, string(stepsJSON))
	return res, nil
}

// CheckNodeFile 检查目标 VPS 本地片源文件存在性与编码兼容性。
func (s *Service) CheckNodeFile(ctx context.Context, nodeID, filePath string) (*protocol.FileCheckResponse, error) {
	node, err := s.store.GetNodeWithSecrets(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	return s.agent.CheckFile(ctx, node, filePath)
}

// GetDouyinSettings 返回脱敏后的全局抖音设置。
func (s *Service) GetDouyinSettings(ctx context.Context) (store.DouyinSettings, error) {
	sec, err := s.store.GetDouyinSettingsSecrets(ctx)
	if err != nil {
		return store.DouyinSettings{}, err
	}
	return sec.DouyinSettings, nil
}

// UpdateDouyinSettings 更新全局抖音设置（Cookie 加密存储）。
func (s *Service) UpdateDouyinSettings(ctx context.Context, cookie string, clearCookie bool, checkIntervalSec int) (store.DouyinSettings, error) {
	res, err := s.store.SaveDouyinSettings(ctx, cookie, clearCookie, checkIntervalSec)
	if err != nil {
		return store.DouyinSettings{}, err
	}
	_ = s.store.AddEvent(ctx, "node", "global", "douyin_settings_updated", "info", "已更新全局抖音设置", "")
	return res, nil
}

// ProbeDouyinOnNode 让指定 VPS 上的 stream-agent 实时探测抖音直播间状态（自动附带全局加密 Cookie）。
func (s *Service) ProbeDouyinOnNode(ctx context.Context, nodeID string, req protocol.DouyinProbeRequest) (*protocol.DouyinProbeResponse, error) {
	node, err := s.store.GetNodeWithSecrets(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	if req.Cookie == "" {
		if dyCfg, cfgErr := s.store.GetDouyinSettingsSecrets(ctx); cfgErr == nil {
			req.Cookie = dyCfg.Cookie
		}
	}
	return s.agent.ProbeDouyin(ctx, node, req)
}

// ListTasks 列出推流任务并合并内存高频指标。
func (s *Service) ListTasks(ctx context.Context, nodeID string) ([]TaskView, error) {
	tasks, err := s.store.ListTasks(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	s.memMu.RLock()
	defer s.memMu.RUnlock()

	views := make([]TaskView, 0, len(tasks))
	for _, t := range tasks {
		views = append(views, s.mergeTaskViewLocked(t))
	}
	return views, nil
}

// GetTask 获取单个任务视图。
func (s *Service) GetTask(ctx context.Context, id string) (TaskView, error) {
	t, err := s.store.GetTask(ctx, id)
	if err != nil {
		return TaskView{}, err
	}
	s.memMu.RLock()
	defer s.memMu.RUnlock()
	return s.mergeTaskViewLocked(t), nil
}

func (s *Service) mergeTaskViewLocked(t store.Task) TaskView {
	v := TaskView{Task: t}
	if live, ok := s.taskLive[t.ID]; ok {
		v.Mode = live.Mode
		v.PID = live.PID
		v.BitrateKbps = live.BitrateKbps
		v.FPS = live.FPS
		v.Speed = live.Speed
		v.UptimeSec = live.UptimeSec
		v.AnchorName = live.AnchorName
		v.RoomTitle = live.RoomTitle
		v.RecentLogs = live.RecentLogs
	}
	return v
}

// CreateTask 创建推流任务（允许初始 StreamKey 留空），若存在同 Key 任务返回温和提醒。
func (s *Service) CreateTask(ctx context.Context, in store.TaskInput) (TaskSaveResult, error) {
	t, err := s.store.CreateTask(ctx, in)
	if err != nil {
		return TaskSaveResult{}, &ValidationError{Message: err.Error()}
	}
	warnings := s.duplicateWarnings(ctx, in.StreamKey, t.ID)
	_ = s.store.AddEvent(ctx, "task", t.ID, "task_created", "info", fmt.Sprintf("创建推流任务 %s", t.Name), "")
	return TaskSaveResult{
		Task:              TaskView{Task: t},
		DuplicateWarnings: warnings,
	}, nil
}

// UpdateTask 编辑任务：已完成任务禁止编辑，运行中任务禁止修改推流核心参数（仅允许改名称与 auto_recover）。
func (s *Service) UpdateTask(ctx context.Context, id string, in store.TaskInput) (TaskSaveResult, error) {
	existing, err := s.store.GetTaskWithSecret(ctx, id)
	if err != nil {
		return TaskSaveResult{}, err
	}
	if existing.RuntimeState == protocol.TaskStateCompleted {
		return TaskSaveResult{}, &ConflictError{
			Message: "已完成的直播任务不可编辑，请点击“复制”创建新任务",
			Code:    "TASK_COMPLETED",
		}
	}

	isRunning := existing.DesiredState == protocol.DesiredStateRunning || existing.RuntimeState.IsActive()
	if isRunning && coreStreamParamsChanged(existing, in) {
		return TaskSaveResult{}, &ConflictError{
			Message: "任务正在推流中，禁止修改节点、片源、RTMP 地址、推流码或编码参数，请先停止任务后再编辑",
			Code:    "TASK_RUNNING",
		}
	}

	t, err := s.store.UpdateTask(ctx, id, in)
	if err != nil {
		return TaskSaveResult{}, &ValidationError{Message: err.Error()}
	}
	keyForWarn := in.StreamKey
	if keyForWarn == "" {
		keyForWarn = existing.StreamKey
	}
	warnings := s.duplicateWarnings(ctx, keyForWarn, t.ID)
	_ = s.store.AddEvent(ctx, "task", t.ID, "task_updated", "info", fmt.Sprintf("更新推流任务 %s", t.Name), "")
	view, _ := s.GetTask(ctx, t.ID)
	return TaskSaveResult{
		Task:              view,
		DuplicateWarnings: warnings,
	}, nil
}

func coreStreamParamsChanged(existing store.TaskSecret, in store.TaskInput) bool {
	if in.NodeID != "" && in.NodeID != existing.NodeID {
		return true
	}
	if in.SourceType != "" && in.SourceType != existing.SourceType {
		return true
	}
	if in.SourcePath != "" && in.SourcePath != existing.SourcePath {
		return true
	}
	rtmp := in.RTMPURL
	if rtmp == "" {
		rtmp = protocol.DefaultYouTubeRTMPURL
	}
	if rtmp != existing.RTMPURL {
		return true
	}
	if in.StreamKey != "" && in.StreamKey != existing.StreamKey {
		return true
	}
	loop := in.LoopEnabled
	if in.SourceType == protocol.SourceTypeRemoteURL || in.SourceType == protocol.SourceTypeDouyin {
		loop = false
	}
	readNative := in.ReadNativeRate
	if in.SourceType == protocol.SourceTypeDouyin {
		readNative = false
	}
	if loop != existing.LoopEnabled || in.CopyCodec != existing.CopyCodec || readNative != existing.ReadNativeRate {
		return true
	}
	maxDur := in.MaxDurationSec
	if maxDur < 0 {
		maxDur = 0
	}
	effType := in.SourceType
	if effType == "" {
		effType = existing.SourceType
	}
	effOffline := in.DouyinOfflineAction
	if effOffline == "" {
		effOffline = existing.DouyinOfflineAction
	}
	supportsMax := ((effType == protocol.SourceTypeLocalFile || effType == protocol.SourceTypePlaylist) && loop) ||
		(effType == protocol.SourceTypeDouyin && (effOffline == protocol.OfflineActionReplay || effOffline == protocol.OfflineActionVideo))
	if !supportsMax {
		maxDur = 0
	}
	if maxDur != existing.MaxDurationSec {
		return true
	}
	if existing.SourceType == protocol.SourceTypeDouyin {
		if (in.DouyinQuality != "" && in.DouyinQuality != existing.DouyinQuality) ||
			in.DouyinRecordEnabled != existing.DouyinRecordEnabled ||
			(in.DouyinOfflineAction != "" && in.DouyinOfflineAction != existing.DouyinOfflineAction) ||
			in.DouyinFallbackVideo != existing.DouyinFallbackVideo ||
			in.DouyinAutoSwitchBack != existing.DouyinAutoSwitchBack {
			return true
		}
	}
	extra := in.ExtraArgs
	if extra == nil {
		extra = []string{}
	}
	return !reflect.DeepEqual(extra, existing.ExtraArgs)
}

func (s *Service) duplicateWarnings(ctx context.Context, streamKey, excludeID string) []string {
	if streamKey == "" {
		return nil
	}
	dups, err := s.store.FindDuplicateStreamKeyTasks(ctx, streamKey, excludeID)
	if err != nil || len(dups) == 0 {
		return nil
	}
	warnings := make([]string, 0, len(dups))
	for _, d := range dups {
		warnings = append(warnings, fmt.Sprintf("任务 %q（节点 %s）使用了相同的 Stream Key，同一时间只能启动其中一个", d.Name, d.NodeName))
	}
	return warnings
}

// DeleteTask 删除任务；运行中默认拒绝（409），传入 force=true 时先停止再删除。
func (s *Service) DeleteTask(ctx context.Context, id string, force bool) error {
	t, err := s.store.GetTask(ctx, id)
	if err != nil {
		return err
	}
	if t.DesiredState == protocol.DesiredStateRunning || t.RuntimeState.IsActive() {
		if !force {
			return &ConflictError{
				Message: "任务正在运行中，请先停止后再删除（或确认强制停止删除）",
				Code:    "TASK_RUNNING",
			}
		}
		if _, err := s.StopTask(ctx, id); err != nil {
			s.logger.Warn("force delete: stop task returned error, proceeding to delete", "task_id", id, "error", err)
		}
	}

	if err := s.store.DeleteTask(ctx, id); err != nil {
		return err
	}
	s.memMu.Lock()
	delete(s.taskLive, id)
	s.memMu.Unlock()
	_ = s.store.AddEvent(ctx, "task", id, "task_deleted", "info", fmt.Sprintf("删除推流任务 %s", t.Name), "")
	return nil
}

// RevealTaskStreamKey 按需解密返回单个任务的明文推流码（仅在用户主动点击查看时调用）。
func (s *Service) RevealTaskStreamKey(ctx context.Context, id string) (string, error) {
	ts, err := s.store.GetTaskWithSecret(ctx, id)
	if err != nil {
		return "", err
	}
	return ts.StreamKey, nil
}

// StartTask 校验推流码、经数据库唯一索引原子防重后下发启动指令给目标 VPS 的 stream-agent。
func (s *Service) StartTask(ctx context.Context, id string) (TaskView, error) {
	taskSec, err := s.store.GetTaskWithSecret(ctx, id)
	if err != nil {
		return TaskView{}, err
	}
	if taskSec.RuntimeState == protocol.TaskStateCompleted {
		return TaskView{}, &ConflictError{
			Message: "该推流任务已完成归档，不可再次启动，请点击“复制”新建一场直播任务",
			Code:    "TASK_COMPLETED",
		}
	}
	if taskSec.StreamKey == "" {
		return TaskView{}, &ValidationError{Message: "请先在任务编辑中填写 YouTube 推流码（Stream Key）后再开始推流"}
	}

	nodeSec, err := s.store.GetNodeWithSecrets(ctx, taskSec.NodeID)
	if err != nil {
		return TaskView{}, err
	}
	if nodeSec.Status == protocol.NodeStatusPending || nodeSec.Status == protocol.NodeStatusDeployFailed {
		return TaskView{}, &ConflictError{
			Message: fmt.Sprintf("目标节点 %q 尚未成功部署 stream-agent（当前状态: %s），请先部署节点", nodeSec.Name, nodeSec.Status),
			Code:    "NODE_NOT_READY",
		}
	}

	// 数据库部分唯一索引原子占位，彻底杜绝同 Stream Key 并发冲突。
	if err := s.store.SetTaskDesiredState(ctx, id, protocol.DesiredStateRunning); err != nil {
		var conflict *store.StreamKeyConflictError
		if errors.As(err, &conflict) {
			return TaskView{}, &ConflictError{
				Message: conflict.Error(),
				Code:    "STREAM_KEY_CONFLICT",
				Details: conflict,
			}
		}
		return TaskView{}, err
	}

	dyCfg, _ := s.store.GetDouyinSettingsSecrets(ctx)
	spec := toTaskSpec(taskSec, dyCfg, taskSec.MaxDurationSec)
	agentSt, err := s.agent.StartTask(ctx, nodeSec, spec)
	if err != nil {
		// 下发失败则回滚 desired_state，避免巡检器无限盲目拉起无效任务。
		_ = s.store.SetTaskDesiredState(ctx, id, protocol.DesiredStateStopped)
		_ = s.store.UpdateTaskRuntime(ctx, id, protocol.TaskStateError, taskSec.ReconnectCount, err.Error(), nil)
		_ = s.store.AddEvent(ctx, "task", id, "start_failed", "error", "启动推流失败: "+err.Error(), "")
		return TaskView{}, err
	}

	// 记录整场直播的启动时刻（口径 B：最大时长从整场开播起计算，不因中途重连重置）。
	sessionStartedAt := time.Now().UTC()
	if agentSt.StartedAt != nil {
		sessionStartedAt = agentSt.StartedAt.UTC()
	}
	_ = s.store.UpdateTaskRuntime(ctx, id, agentSt.State, agentSt.ReconnectCount, agentSt.LastError, &sessionStartedAt)
	s.setTaskLive(id, *agentSt)
	_ = s.store.AddEvent(ctx, "task", id, "task_started", "info", fmt.Sprintf("已下发启动推流至节点 %s", nodeSec.Name), "")
	return s.GetTask(ctx, id)
}

// StopTask 停止推流任务；若该任务曾实际运行过，则归档为 completed 终态（不可再重启，可复制新建）。
func (s *Service) StopTask(ctx context.Context, id string) (TaskView, error) {
	t, err := s.store.GetTask(ctx, id)
	if err != nil {
		return TaskView{}, err
	}
	wasRun := t.DesiredState == protocol.DesiredStateRunning || t.RuntimeState.IsActive() || t.StartedAt != nil

	if err := s.store.SetTaskDesiredState(ctx, id, protocol.DesiredStateStopped); err != nil {
		return TaskView{}, err
	}

	nodeSec, err := s.store.GetNodeWithSecrets(ctx, t.NodeID)
	if err == nil && nodeSec.Status != protocol.NodeStatusPending {
		if stoppedSt, stopErr := s.agent.StopTask(ctx, nodeSec, id); stopErr != nil {
			s.logger.Warn("agent stop task failed; reconciler will retry once node is reachable", "task_id", id, "node_id", t.NodeID, "error", stopErr)
			_ = s.store.AddEvent(ctx, "task", id, "stop_deferred", "warn", "节点暂不可达，已标记结束，节点恢复后将自动补发停止指令: "+stopErr.Error(), "")
		} else if stoppedSt != nil && stoppedSt.LatestRecordPath != "" && stoppedSt.LatestRecordPath != t.LatestRecordPath {
			_ = s.store.UpdateTaskLatestRecord(ctx, id, stoppedSt.LatestRecordPath)
		}
	}

	if wasRun {
		_ = s.store.MarkTaskCompleted(ctx, id, t.ReconnectCount, "")
		_ = s.store.AddEvent(ctx, "task", id, "task_completed", "info", fmt.Sprintf("已结束推流任务 %s，已归档为已完成", t.Name), "")
	} else {
		_ = s.store.UpdateTaskRuntime(ctx, id, protocol.TaskStateIdle, t.ReconnectCount, "", nil)
		_ = s.store.AddEvent(ctx, "task", id, "task_stopped", "info", fmt.Sprintf("已停止推流任务 %s", t.Name), "")
	}

	s.memMu.Lock()
	delete(s.taskLive, id)
	s.memMu.Unlock()
	return s.GetTask(ctx, id)
}

// ListEvents 查询运维事件日志。
func (s *Service) ListEvents(ctx context.Context, entityType, entityID string, limit int) ([]store.EventLog, error) {
	return s.store.ListEvents(ctx, entityType, entityID, limit)
}

// StartPoller 启动后台双向状态巡检循环，直到 ctx 取消。
func (s *Service) StartPoller(ctx context.Context) {
	ticker := time.NewTicker(s.pollInterval)
	defer ticker.Stop()

	// 启动后立即执行一次巡检。
	s.PollOnce(ctx)

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.PollOnce(ctx)
		}
	}
}

// PollOnce 执行一轮全节点并发巡检与双向对账（公开方便单元测试直接触发）。
func (s *Service) PollOnce(ctx context.Context) {
	nodes, err := s.store.ListNodesWithSecrets(ctx)
	if err != nil {
		s.logger.Error("poll list nodes failed", "error", err)
		return
	}

	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for _, node := range nodes {
		if node.Status == protocol.NodeStatusPending || node.Status == protocol.NodeStatusDeploying {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(n store.NodeSecrets) {
			defer wg.Done()
			defer func() { <-sem }()
			s.pollNode(ctx, n)
		}(node)
	}
	wg.Wait()
}

func (s *Service) pollNode(ctx context.Context, node store.NodeSecrets) {
	pollCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	health, err := s.agent.Health(pollCtx, node)
	if err != nil {
		s.handleNodePollFailure(ctx, node, err)
		return
	}
	agentTasks, err := s.agent.ListTasks(pollCtx, node)
	if err != nil {
		s.handleNodePollFailure(ctx, node, err)
		return
	}

	now := time.Now().UTC()
	s.memMu.Lock()
	s.nodeFailures[node.ID] = 0
	s.nodeMetrics[node.ID] = health.Metrics
	s.nodeActive[node.ID] = health.ActiveTasks
	s.nodeAgentSHA[node.ID] = health.AgentSHA256
	s.memMu.Unlock()

	if node.Status != protocol.NodeStatusOnline || node.AgentVersion != health.AgentVersion || node.FFmpegVersion != health.FFmpegVersion {
		_ = s.store.UpdateNodeStatus(ctx, node.ID, protocol.NodeStatusOnline, health.AgentVersion, health.FFmpegVersion, &now)
		if node.Status == protocol.NodeStatusOffline {
			_ = s.store.AddEvent(ctx, "node", node.ID, "node_online", "info", fmt.Sprintf("节点 %s 已恢复在线", node.Name), "")
		}
	}

	s.reconcileNodeTasks(ctx, node, agentTasks)
}

func (s *Service) handleNodePollFailure(ctx context.Context, node store.NodeSecrets, err error) {
	s.memMu.Lock()
	s.nodeFailures[node.ID]++
	fails := s.nodeFailures[node.ID]
	s.memMu.Unlock()

	if fails >= 3 && node.Status != protocol.NodeStatusOffline {
		_ = s.store.UpdateNodeStatus(ctx, node.ID, protocol.NodeStatusOffline, "", "", nil)
		_ = s.store.AddEvent(ctx, "node", node.ID, "node_offline", "warn", fmt.Sprintf("节点 %s 连续 3 次探测失败已离线: %v", node.Name, err), "")
	}
}

func (s *Service) reconcileNodeTasks(ctx context.Context, node store.NodeSecrets, agentTasks []protocol.TaskStatus) {
	dbTasks, err := s.store.ListTasksByNodeWithSecrets(ctx, node.ID)
	if err != nil {
		s.logger.Error("reconcile list tasks failed", "node_id", node.ID, "error", err)
		return
	}

	agentMap := make(map[string]protocol.TaskStatus, len(agentTasks))
	for _, at := range agentTasks {
		agentMap[at.TaskID] = at
	}
	dbMap := make(map[string]store.TaskSecret, len(dbTasks))
	for _, dt := range dbTasks {
		dbMap[dt.ID] = dt
	}

	// 1. 对齐数据库中的所有任务（状态更新、缺口自动恢复、滞后补发停止、抖音下播自动停止同步）。
	dyCfg, _ := s.store.GetDouyinSettingsSecrets(ctx)
	for _, dt := range dbTasks {
		at, onAgent := agentMap[dt.ID]

		if onAgent {
			// 同步高频实时指标到内存。
			s.setTaskLive(dt.ID, at)

			// 若 Agent 保存了新的 1 小时录播视频路径，同步落库。
			if at.LatestRecordPath != "" && at.LatestRecordPath != dt.LatestRecordPath {
				_ = s.store.UpdateTaskLatestRecord(ctx, dt.ID, at.LatestRecordPath)
			}

			// 抖音任务因主播下播且策略为 stop/无录播而自动结束：归档为 completed，避免被误认为异常重启。
			if dt.DesiredState == protocol.DesiredStateRunning && at.State == protocol.TaskStateIdle && at.Mode == "offline_stopped" {
				_ = s.store.MarkTaskCompleted(ctx, dt.ID, at.ReconnectCount, at.LastError)
				s.clearTaskLive(dt.ID)
				_ = s.store.AddEvent(ctx, "task", dt.ID, "douyin_offline_completed", "info",
					fmt.Sprintf("任务 %s：%s（已归档为已完成）", dt.Name, at.LastError), "")
				continue
			}

			// 循环推流/垫播任务达到设定的最大播放时长自动停播：归档为 completed，避免被误拉起。
			if dt.DesiredState == protocol.DesiredStateRunning && at.State == protocol.TaskStateIdle && at.Mode == "max_duration_stopped" {
				note := at.LastError
				if note == "" {
					note = "已达到设定的最大播放时长，自动停止推流下播"
				}
				_ = s.store.MarkTaskCompleted(ctx, dt.ID, at.ReconnectCount, note)
				s.clearTaskLive(dt.ID)
				_ = s.store.AddEvent(ctx, "task", dt.ID, "task_max_duration_completed", "info",
					fmt.Sprintf("任务 %s：%s（已归档为已完成）", dt.Name, note), "")
				continue
			}

			// 控制端巡检兜底：若节点上仍跑着旧版 stream-agent 或超时未停，且整场已超过最大播放时长，由控制端主动停播并归档。
			if dt.DesiredState == protocol.DesiredStateRunning && dt.MaxDurationSec > 0 && dt.StartedAt != nil &&
				at.State.IsActive() && time.Since(*dt.StartedAt) >= time.Duration(dt.MaxDurationSec)*time.Second {
				if stoppedSt, stopErr := s.agent.StopTask(ctx, node, dt.ID); stopErr == nil {
					if stoppedSt != nil && stoppedSt.LatestRecordPath != "" && stoppedSt.LatestRecordPath != dt.LatestRecordPath {
						_ = s.store.UpdateTaskLatestRecord(ctx, dt.ID, stoppedSt.LatestRecordPath)
					}
					note := "已达到设定的最大播放时长，自动停止推流下播"
					_ = s.store.MarkTaskCompleted(ctx, dt.ID, at.ReconnectCount, note)
					s.clearTaskLive(dt.ID)
					_ = s.store.AddEvent(ctx, "task", dt.ID, "task_max_duration_completed", "info",
						fmt.Sprintf("任务 %s：%s（已归档为已完成）", dt.Name, note), "")
					continue
				}
			}

			// 滞后停止对账：数据库期望 stopped，但 Agent 上仍活跃 -> 补发 stop。
			if dt.DesiredState == protocol.DesiredStateStopped && at.State.IsActive() {
				s.logger.Info("reconcile: stopping task desired stopped on livehub", "task_id", dt.ID, "node_id", node.ID)
				if _, err := s.agent.StopTask(ctx, node, dt.ID); err == nil {
					if dt.RuntimeState != protocol.TaskStateCompleted {
						_ = s.store.UpdateTaskRuntime(ctx, dt.ID, protocol.TaskStateIdle, dt.ReconnectCount, "", nil)
					}
					s.clearTaskLive(dt.ID)
					_ = s.store.AddEvent(ctx, "task", dt.ID, "reconcile_stopped", "info", "双向对账：已向恢复上线的节点补发停止指令", "")
				}
				continue
			}

			// 已完成归档任务不覆盖回 idle。
			if dt.RuntimeState == protocol.TaskStateCompleted {
				continue
			}

			// 仅当状态、重连次数或错误变化时写 SQLite 并记事件；保留整场首次 started_at 不被中途重连冲掉。
			if dt.RuntimeState != at.State || dt.ReconnectCount != at.ReconnectCount || dt.LastError != at.LastError {
				keepStartedAt := dt.StartedAt
				if keepStartedAt == nil {
					keepStartedAt = at.StartedAt
				}
				_ = s.store.UpdateTaskRuntime(ctx, dt.ID, at.State, at.ReconnectCount, at.LastError, keepStartedAt)
				s.recordRuntimeTransitionEvent(ctx, dt, at)
			}
			continue
		}

		// Agent 上不存在该任务。
		s.clearTaskLive(dt.ID)

		if dt.DesiredState == protocol.DesiredStateRunning {
			// 若已处于熔断 error 状态，不自动反复拉起；否则开启了 auto_recover 且有推流码则自动恢复。
			if dt.AutoRecover && dt.RuntimeState != protocol.TaskStateError && dt.StreamKey != "" {
				remainingMaxSec := dt.MaxDurationSec
				if dt.MaxDurationSec > 0 && dt.StartedAt != nil {
					elapsed := int(time.Since(*dt.StartedAt).Seconds())
					remainingMaxSec = dt.MaxDurationSec - elapsed
					if remainingMaxSec <= 0 {
						note := "已达到设定的最大播放时长，自动停止推流下播"
						_ = s.store.MarkTaskCompleted(ctx, dt.ID, dt.ReconnectCount, note)
						_ = s.store.AddEvent(ctx, "task", dt.ID, "task_max_duration_completed", "info",
							fmt.Sprintf("任务 %s：节点恢复时已超过最大播放时长，已自动归档为已完成", dt.Name), "")
						continue
					}
				}
				s.logger.Info("reconcile: auto recovering missing running task", "task_id", dt.ID, "node_id", node.ID)
				if started, err := s.agent.StartTask(ctx, node, toTaskSpec(dt, dyCfg, remainingMaxSec)); err == nil {
					keepStartedAt := dt.StartedAt
					if keepStartedAt == nil {
						keepStartedAt = started.StartedAt
					}
					_ = s.store.UpdateTaskRuntime(ctx, dt.ID, started.State, started.ReconnectCount, started.LastError, keepStartedAt)
					s.setTaskLive(dt.ID, *started)
					_ = s.store.AddEvent(ctx, "task", dt.ID, "reconcile_recovered", "info", "双向对账：检测到节点重启或任务丢失，已自动重新拉起推流", "")
				} else {
					_ = s.store.UpdateTaskRuntime(ctx, dt.ID, protocol.TaskStateError, dt.ReconnectCount, err.Error(), dt.StartedAt)
					_ = s.store.AddEvent(ctx, "task", dt.ID, "reconcile_recover_failed", "error", "自动恢复推流失败: "+err.Error(), "")
				}
			} else if dt.RuntimeState != protocol.TaskStateIdle && dt.RuntimeState != protocol.TaskStateError {
				_ = s.store.UpdateTaskRuntime(ctx, dt.ID, protocol.TaskStateIdle, dt.ReconnectCount, "agent restarted without auto-recover", dt.StartedAt)
			}
		} else if dt.RuntimeState != protocol.TaskStateIdle && dt.RuntimeState != protocol.TaskStateError && dt.RuntimeState != protocol.TaskStateCompleted {
			_ = s.store.UpdateTaskRuntime(ctx, dt.ID, protocol.TaskStateIdle, dt.ReconnectCount, dt.LastError, nil)
		}
	}

	// 2. 孤儿清理对账：Agent 上存在数据库中已删除的任务 -> 立即发 stop 清理。
	for taskID, at := range agentMap {
		if _, exists := dbMap[taskID]; !exists && at.State.IsActive() {
			s.logger.Warn("reconcile: stopping orphan task on agent", "task_id", taskID, "node_id", node.ID)
			if _, err := s.agent.StopTask(ctx, node, taskID); err == nil {
				_ = s.store.AddEvent(ctx, "node", node.ID, "reconcile_orphan_stopped", "warn", fmt.Sprintf("双向对账：已清理节点残留孤儿推流任务 %s", taskID), "")
			}
		}
	}
}

func (s *Service) recordRuntimeTransitionEvent(ctx context.Context, prev store.TaskSecret, cur protocol.TaskStatus) {
	switch {
	case cur.State == protocol.TaskStateReconnecting && cur.ReconnectCount > prev.ReconnectCount:
		_ = s.store.AddEvent(ctx, "task", prev.ID, "task_reconnecting", "warn",
			fmt.Sprintf("任务 %s 断流重连（第 %d 次）：%s", prev.Name, cur.ReconnectCount, cur.LastError), "")
	case cur.State == protocol.TaskStateError && prev.RuntimeState != protocol.TaskStateError:
		_ = s.store.AddEvent(ctx, "task", prev.ID, "task_error", "error",
			fmt.Sprintf("任务 %s 进入错误状态：%s", prev.Name, cur.LastError), "")
	case cur.State == protocol.TaskStateStreaming && prev.RuntimeState != protocol.TaskStateStreaming:
		_ = s.store.AddEvent(ctx, "task", prev.ID, "task_streaming", "info",
			fmt.Sprintf("任务 %s 已正常推流", prev.Name), "")
	case cur.State == protocol.TaskStateFallback && prev.RuntimeState != protocol.TaskStateFallback:
		_ = s.store.AddEvent(ctx, "task", prev.ID, "task_fallback", "info",
			fmt.Sprintf("任务 %s 主播已下播，已自动切换视频垫播（%s）", prev.Name, cur.Mode), "")
	}
}

func (s *Service) setTaskLive(taskID string, st protocol.TaskStatus) {
	s.memMu.Lock()
	s.taskLive[taskID] = TaskLiveMetrics{
		Mode:        st.Mode,
		PID:         st.PID,
		BitrateKbps: st.BitrateKbps,
		FPS:         st.FPS,
		Speed:       st.Speed,
		UptimeSec:   st.UptimeSec,
		AnchorName:  st.AnchorName,
		RoomTitle:   st.RoomTitle,
		RecentLogs:  st.RecentLogs,
		UpdatedAt:   st.UpdatedAt,
	}
	s.memMu.Unlock()
}

func (s *Service) clearTaskLive(taskID string) {
	s.memMu.Lock()
	delete(s.taskLive, taskID)
	s.memMu.Unlock()
}

func toTaskSpec(t store.TaskSecret, dyCfg store.DouyinSettingsSecrets, maxDurationSec int) protocol.TaskSpec {
	spec := protocol.TaskSpec{
		TaskID:                 t.ID,
		SourceType:             t.SourceType,
		SourcePath:             t.SourcePath,
		RTMPURL:                t.RTMPURL,
		StreamKey:              t.StreamKey,
		LoopEnabled:            t.LoopEnabled,
		MaxDurationSec:         maxDurationSec,
		CopyCodec:              t.CopyCodec,
		ReadNativeRate:         t.ReadNativeRate,
		ExtraArgs:              t.ExtraArgs,
		DouyinQuality:          t.DouyinQuality,
		DouyinRecordEnabled:    t.DouyinRecordEnabled,
		DouyinOfflineAction:    t.DouyinOfflineAction,
		DouyinFallbackVideo:    t.DouyinFallbackVideo,
		DouyinAutoSwitchBack:   t.DouyinAutoSwitchBack,
		DouyinCheckIntervalSec: dyCfg.CheckIntervalSec,
		RecordOutputDir:        hubssh.RemoteVideosDir,
		ExistingRecordPath:     t.LatestRecordPath,
	}
	if t.SourceType == protocol.SourceTypeDouyin {
		spec.DouyinCookie = dyCfg.Cookie
	}
	return spec
}
