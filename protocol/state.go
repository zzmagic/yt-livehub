package protocol

// HubVersion 是控制端 livehub 的独立版本号，可在构建时通过 -ldflags 覆盖。
var HubVersion = "v0.1.0"

// AgentVersion 是 VPS 执行端 stream-agent 的独立内部版本号，仅用于 stream-agent，不与控制端共用。
var AgentVersion = "v0.3.0"

// DefaultYouTubeRTMPURL 默认的 YouTube 主推流地址。
const DefaultYouTubeRTMPURL = "rtmp://a.rtmp.youtube.com/live2"

// TaskState 表示 stream-agent 维护的推流任务实时运行状态。
type TaskState string

const (
	TaskStateIdle         TaskState = "idle"
	TaskStateStarting     TaskState = "starting"
	TaskStateStreaming    TaskState = "streaming"
	TaskStateReconnecting TaskState = "reconnecting"
	TaskStateWaiting      TaskState = "waiting"
	TaskStateFallback     TaskState = "fallback"
	TaskStateStopping     TaskState = "stopping"
	TaskStateCompleted    TaskState = "completed"
	TaskStateError        TaskState = "error"
)

// IsActive 判断任务是否处于活跃（占用推流通道或守候中）状态。
func (s TaskState) IsActive() bool {
	return s == TaskStateStarting ||
		s == TaskStateStreaming ||
		s == TaskStateReconnecting ||
		s == TaskStateWaiting ||
		s == TaskStateFallback
}

// DesiredState 表示用户在 livehub 设定的任务期望状态。
type DesiredState string

const (
	DesiredStateStopped DesiredState = "stopped"
	DesiredStateRunning DesiredState = "running"
)

// SourceType 表示推流片源类型。
type SourceType string

const (
	SourceTypeLocalFile SourceType = "local_file"
	SourceTypePlaylist  SourceType = "playlist"
	SourceTypeRemoteURL SourceType = "remote_url"
	SourceTypeDouyin    SourceType = "douyin"
)

// Valid 检查片源类型是否合法。
func (t SourceType) Valid() bool {
	return t == SourceTypeLocalFile ||
		t == SourceTypePlaylist ||
		t == SourceTypeRemoteURL ||
		t == SourceTypeDouyin
}

// OfflineAction 定义抖音主播下播后的处理策略。
type OfflineAction string

const (
	OfflineActionStop   OfflineAction = "stop"   // 下播直接停止任务
	OfflineActionReplay OfflineAction = "replay" // 下播后循环推最近 1 小时录播视频（无录播时停止）
	OfflineActionVideo  OfflineAction = "video"  // 下播后循环推指定的 VPS 视频文件
)

// NormalizeOfflineAction 规范化下播动作，非法值回退为 stop。
func NormalizeOfflineAction(a OfflineAction) OfflineAction {
	switch a {
	case OfflineActionReplay, OfflineActionVideo, OfflineActionStop:
		return a
	default:
		return OfflineActionStop
	}
}

// NodeStatus 表示 VPS 节点的纳管与在线状态。
type NodeStatus string

const (
	NodeStatusPending      NodeStatus = "pending"
	NodeStatusDeploying    NodeStatus = "deploying"
	NodeStatusOnline       NodeStatus = "online"
	NodeStatusOffline      NodeStatus = "offline"
	NodeStatusDeployFailed NodeStatus = "deploy_failed"
)

// AuthType 表示 SSH 登录认证方式。
type AuthType string

const (
	AuthTypePassword   AuthType = "password"
	AuthTypePrivateKey AuthType = "private_key"
)
