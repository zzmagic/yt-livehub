package protocol

import "time"

// HostMetrics 表示 VPS 节点轻量化系统资源指标。
type HostMetrics struct {
	CPUPercent    float64 `json:"cpu_percent"`
	MemTotalMB    uint64  `json:"mem_total_mb"`
	MemUsedMB     uint64  `json:"mem_used_mb"`
	MemPercent    float64 `json:"mem_percent"`
	DiskTotalGB   float64 `json:"disk_total_gb"`
	DiskUsedGB    float64 `json:"disk_used_gb"`
	DiskPercent   float64 `json:"disk_percent"`
	Load1         float64 `json:"load1"`
	Goroutines    int     `json:"goroutines"`
	AgentMemMB    float64 `json:"agent_mem_mb"`
	CollectedAt   time.Time `json:"collected_at"`
}

// HealthResponse 是 stream-agent GET /api/v1/health 的响应结构。
type HealthResponse struct {
	Status        string      `json:"status"`
	AgentVersion  string      `json:"agent_version"`
	AgentSHA256   string      `json:"agent_sha256,omitempty"`
	FFmpegVersion string      `json:"ffmpeg_version"`
	UptimeSec     int64       `json:"uptime_sec"`
	ActiveTasks   int         `json:"active_tasks"`
	Metrics       HostMetrics `json:"metrics"`
}

// TaskSpec 描述下发给 stream-agent 的推流任务规格。
type TaskSpec struct {
	TaskID         string     `json:"task_id"`
	SourceType     SourceType `json:"source_type"`
	SourcePath     string     `json:"source_path"`
	RTMPURL        string     `json:"rtmp_url"`
	StreamKey      string     `json:"stream_key"`
	LoopEnabled    bool       `json:"loop_enabled"`
	MaxDurationSec int        `json:"max_duration_sec,omitempty"`
	CopyCodec      bool       `json:"copy_codec"`
	ReadNativeRate bool       `json:"read_native_rate"`
	ExtraArgs      []string   `json:"extra_args,omitempty"`

	// 抖音转播专属参数（仅 SourceType == douyin 时使用）。
	DouyinQuality          string        `json:"douyin_quality,omitempty"`
	DouyinCookie           string        `json:"douyin_cookie,omitempty"`
	DouyinRecordEnabled    bool          `json:"douyin_record_enabled,omitempty"`
	DouyinOfflineAction    OfflineAction `json:"douyin_offline_action,omitempty"`
	DouyinFallbackVideo    string        `json:"douyin_fallback_video,omitempty"`
	DouyinAutoSwitchBack   bool          `json:"douyin_auto_switch_back,omitempty"`
	DouyinCheckIntervalSec int           `json:"douyin_check_interval_sec,omitempty"`
	RecordOutputDir        string        `json:"record_output_dir,omitempty"`
	ExistingRecordPath     string        `json:"existing_record_path,omitempty"`
}

// TaskStatus 是 stream-agent 维护并返回的单个任务运行态。
type TaskStatus struct {
	TaskID           string     `json:"task_id"`
	State            TaskState  `json:"state"`
	Mode             string     `json:"mode,omitempty"` // "", "live", "fallback_replay", "fallback_video", "offline_stopped", "max_duration_stopped"
	PID              int        `json:"pid,omitempty"`
	ReconnectCount   int        `json:"reconnect_count"`
	BitrateKbps      float64    `json:"bitrate_kbps,omitempty"`
	FPS              float64    `json:"fps,omitempty"`
	Speed            string     `json:"speed,omitempty"`
	UptimeSec        int64      `json:"uptime_sec,omitempty"`
	AnchorName       string     `json:"anchor_name,omitempty"`
	RoomTitle        string     `json:"room_title,omitempty"`
	LatestRecordPath string     `json:"latest_record_path,omitempty"`
	LastError        string     `json:"last_error,omitempty"`
	RecentLogs       string     `json:"recent_logs,omitempty"`
	StartedAt        *time.Time `json:"started_at,omitempty"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

// DouyinProbeRequest 请求检测抖音直播间状态与拉流可用性。
type DouyinProbeRequest struct {
	URL     string `json:"url"`
	Quality string `json:"quality,omitempty"`
	Cookie  string `json:"cookie,omitempty"`
}

// DouyinProbeResponse 返回抖音直播间解析结果。
type DouyinProbeResponse struct {
	RoomID      string `json:"room_id"`
	AnchorName  string `json:"anchor_name"`
	RoomTitle   string `json:"room_title"`
	IsLive      bool   `json:"is_live"`
	Quality     string `json:"quality"`
	StreamType  string `json:"stream_type,omitempty"` // flv | hls
	HasStream   bool   `json:"has_stream"`
	RateLimited bool   `json:"rate_limited,omitempty"`
	Error       string `json:"error,omitempty"`
}

// FileCheckRequest 请求 stream-agent 检查本地片源文件。
type FileCheckRequest struct {
	Path string `json:"path"`
}

// FileCheckResponse 返回本地片源存在性及轻量 ffmpeg -i 编码预检结果。
type FileCheckResponse struct {
	Exists      bool     `json:"exists"`
	Readable    bool     `json:"readable"`
	SizeBytes   int64    `json:"size_bytes,omitempty"`
	VideoCodec  string   `json:"video_codec,omitempty"`
	AudioCodec  string   `json:"audio_codec,omitempty"`
	Warnings    []string `json:"warnings,omitempty"`
	Error       string   `json:"error,omitempty"`
}

// ErrorResponse 统一 JSON 错误返回结构。
type ErrorResponse struct {
	Error   string `json:"error"`
	Code    string `json:"code,omitempty"`
	Details any    `json:"details,omitempty"`
}
