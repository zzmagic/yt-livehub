package protocol

// Version 可在编译时通过 -ldflags "-X yt-livehub/protocol.Version=..." 注入。
var Version = "dev"

// DefaultYouTubeRTMPURL 默认的 YouTube 主推流地址。
const DefaultYouTubeRTMPURL = "rtmp://a.rtmp.youtube.com/live2"

// TaskState 表示 stream-agent 维护的推流任务实时运行状态。
type TaskState string

const (
	TaskStateIdle         TaskState = "idle"
	TaskStateStarting     TaskState = "starting"
	TaskStateStreaming    TaskState = "streaming"
	TaskStateReconnecting TaskState = "reconnecting"
	TaskStateStopping     TaskState = "stopping"
	TaskStateError        TaskState = "error"
)

// IsActive 判断任务是否处于活跃（占用推流通道）状态。
func (s TaskState) IsActive() bool {
	return s == TaskStateStarting || s == TaskStateStreaming || s == TaskStateReconnecting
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
)

// Valid 检查片源类型是否合法。
func (t SourceType) Valid() bool {
	return t == SourceTypeLocalFile || t == SourceTypePlaylist || t == SourceTypeRemoteURL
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
