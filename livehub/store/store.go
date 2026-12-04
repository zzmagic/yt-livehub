package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"

	"yt-livehub/protocol"
	"yt-livehub/protocol/douyin"
)

const maxEventLogs = 5000

var (
	ErrNotFound     = errors.New("record not found")
	ErrNodeHasTasks = errors.New("node still has associated stream tasks")
)

// StreamKeyConflictError 表示同一 Stream Key 已被另一个正在运行的任务占用。
type StreamKeyConflictError struct {
	ConflictTaskID   string
	ConflictTaskName string
	ConflictNodeID   string
	ConflictNodeName string
}

func (e *StreamKeyConflictError) Error() string {
	return fmt.Sprintf("stream key is already in use by running task %q on node %q", e.ConflictTaskName, e.ConflictNodeName)
}

// Node 表示脱敏后的 VPS 节点信息（可安全对外返回）。
type Node struct {
	ID                 string              `json:"id"`
	Name               string              `json:"name"`
	Host               string              `json:"host"`
	SSHPort            int                 `json:"ssh_port"`
	SSHUser            string              `json:"ssh_user"`
	AuthType           protocol.AuthType   `json:"auth_type"`
	HasPassword        bool                `json:"has_password"`
	HasPrivateKey      bool                `json:"has_private_key"`
	HostKeyFingerprint string              `json:"host_key_fingerprint,omitempty"`
	Tags               []string            `json:"tags"`
	Note               string              `json:"note"`
	AgentListenAddr    string              `json:"agent_listen_addr"`
	AgentVersion       string              `json:"agent_version,omitempty"`
	FFmpegVersion      string              `json:"ffmpeg_version,omitempty"`
	Status             protocol.NodeStatus `json:"status"`
	LastDeployError    string              `json:"last_deploy_error,omitempty"`
	LastDeployAt       *time.Time          `json:"last_deploy_at,omitempty"`
	LastSeenAt         *time.Time          `json:"last_seen_at,omitempty"`
	CreatedAt          time.Time           `json:"created_at"`
	UpdatedAt          time.Time           `json:"updated_at"`
}

// NodeSecrets 包含解密后的 SSH 凭据与 Agent Token，仅供内部连接/部署使用，禁止序列化对外返回。
type NodeSecrets struct {
	Node
	SSHPassword   string
	SSHPrivateKey string
	AgentToken    string
}

// NodeInput 用于新增或编辑 VPS 节点；编辑时密码/私钥留空表示保持不变。
type NodeInput struct {
	Name            string            `json:"name"`
	Host            string            `json:"host"`
	SSHPort         int               `json:"ssh_port"`
	SSHUser         string            `json:"ssh_user"`
	AuthType        protocol.AuthType `json:"auth_type"`
	SSHPassword     string            `json:"ssh_password"`
	SSHPrivateKey   string            `json:"ssh_private_key"`
	Tags            []string          `json:"tags"`
	Note            string            `json:"note"`
	AgentListenAddr string            `json:"agent_listen_addr"`
}

// Task 表示脱敏后的推流任务配置与持久化状态。
type Task struct {
	ID                   string                 `json:"id"`
	Name                 string                 `json:"name"`
	NodeID               string                 `json:"node_id"`
	NodeName             string                 `json:"node_name,omitempty"`
	SourceType           protocol.SourceType    `json:"source_type"`
	SourcePath           string                 `json:"source_path"`
	RTMPURL              string                 `json:"rtmp_url"`
	HasStreamKey         bool                   `json:"has_stream_key"`
	StreamKeyMasked      string                 `json:"stream_key_masked"`
	StreamKeyHash        string                 `json:"-"`
	LoopEnabled          bool                   `json:"loop_enabled"`
	MaxDurationSec       int                    `json:"max_duration_sec"`
	CopyCodec            bool                   `json:"copy_codec"`
	ReadNativeRate       bool                   `json:"read_native_rate"`
	ExtraArgs            []string               `json:"extra_args"`
	AutoRecover          bool                   `json:"auto_recover"`
	DouyinQuality        string                 `json:"douyin_quality"`
	DouyinRecordEnabled  bool                   `json:"douyin_record_enabled"`
	DouyinOfflineAction  protocol.OfflineAction `json:"douyin_offline_action"`
	DouyinFallbackVideo  string                 `json:"douyin_fallback_video"`
	DouyinAutoSwitchBack bool                   `json:"douyin_auto_switch_back"`
	LatestRecordPath     string                 `json:"latest_record_path,omitempty"`
	DesiredState         protocol.DesiredState  `json:"desired_state"`
	RuntimeState         protocol.TaskState     `json:"runtime_state"`
	ReconnectCount       int                    `json:"reconnect_count"`
	LastError            string                 `json:"last_error,omitempty"`
	StartedAt            *time.Time             `json:"started_at,omitempty"`
	EndedAt              *time.Time             `json:"ended_at,omitempty"`
	LastStateAt          *time.Time             `json:"last_state_at,omitempty"`
	CreatedAt            time.Time              `json:"created_at"`
	UpdatedAt            time.Time              `json:"updated_at"`
}

// TaskSecret 包含解密后的 Stream Key，仅供向 stream-agent 下发启动指令使用。
type TaskSecret struct {
	Task
	StreamKey string
}

// TaskInput 用于新增或编辑推流任务；编辑时 StreamKey 留空表示保持原值不变。
type TaskInput struct {
	Name                 string                 `json:"name"`
	NodeID               string                 `json:"node_id"`
	SourceType           protocol.SourceType    `json:"source_type"`
	SourcePath           string                 `json:"source_path"`
	RTMPURL              string                 `json:"rtmp_url"`
	StreamKey            string                 `json:"stream_key"`
	LoopEnabled          bool                   `json:"loop_enabled"`
	MaxDurationSec       int                    `json:"max_duration_sec"`
	CopyCodec            bool                   `json:"copy_codec"`
	ReadNativeRate       bool                   `json:"read_native_rate"`
	ExtraArgs            []string               `json:"extra_args"`
	AutoRecover          bool                   `json:"auto_recover"`
	DouyinQuality        string                 `json:"douyin_quality"`
	DouyinRecordEnabled  bool                   `json:"douyin_record_enabled"`
	DouyinOfflineAction  protocol.OfflineAction `json:"douyin_offline_action"`
	DouyinFallbackVideo  string                 `json:"douyin_fallback_video"`
	DouyinAutoSwitchBack bool                   `json:"douyin_auto_switch_back"`
}

// DouyinSettings 是脱敏后的全局抖音配置。
type DouyinSettings struct {
	HasCookie        bool   `json:"has_cookie"`
	CookieMasked     string `json:"cookie_masked"`
	CheckIntervalSec int    `json:"check_interval_sec"`
}

// DouyinSettingsSecrets 包含解密后的全局抖音 Cookie，仅供下发给 VPS 内存使用。
type DouyinSettingsSecrets struct {
	DouyinSettings
	Cookie string
}

// EventLog 表示轻量运维事件记录。
type EventLog struct {
	ID         int64     `json:"id"`
	EntityType string    `json:"entity_type"`
	EntityID   string    `json:"entity_id"`
	EventType  string    `json:"event_type"`
	Level      string    `json:"level"`
	Message    string    `json:"message"`
	DetailJSON string    `json:"detail_json,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// Store 封装 SQLite 持久化层与字段加密能力。
type Store struct {
	db     *sql.DB
	cipher *Cipher
}

// Open 打开 SQLite 数据库、配置 WAL/busy_timeout 并自动建表迁移。
func Open(dbPath string, cipher *Cipher) (*Store, error) {
	if cipher == nil {
		return nil, errors.New("cipher is required")
	}
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
			return nil, err
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	// 单写连接避免 modernc SQLite 并发写产生 SQLITE_BUSY。
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA synchronous=NORMAL;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("exec %s: %w", p, err)
		}
	}

	s := &Store{db: db, cipher: cipher}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close 关闭底层数据库连接。
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS settings (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS vps_nodes (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			host TEXT NOT NULL,
			ssh_port INTEGER NOT NULL DEFAULT 22,
			ssh_user TEXT NOT NULL DEFAULT 'root',
			auth_type TEXT NOT NULL DEFAULT 'password',
			ssh_password_enc TEXT NOT NULL DEFAULT '',
			ssh_private_key_enc TEXT NOT NULL DEFAULT '',
			host_key_fingerprint TEXT NOT NULL DEFAULT '',
			tags_json TEXT NOT NULL DEFAULT '[]',
			note TEXT NOT NULL DEFAULT '',
			agent_listen_addr TEXT NOT NULL DEFAULT '127.0.0.1:18080',
			agent_token_enc TEXT NOT NULL DEFAULT '',
			agent_version TEXT NOT NULL DEFAULT '',
			ffmpeg_version TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			last_deploy_error TEXT NOT NULL DEFAULT '',
			last_deploy_at TEXT,
			last_seen_at TEXT,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS stream_tasks (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			node_id TEXT NOT NULL,
			source_type TEXT NOT NULL DEFAULT 'local_file',
			source_path TEXT NOT NULL,
			rtmp_url TEXT NOT NULL,
			stream_key_enc TEXT NOT NULL DEFAULT '',
			stream_key_hash TEXT NOT NULL DEFAULT '',
			stream_key_masked TEXT NOT NULL DEFAULT '',
			loop_enabled INTEGER NOT NULL DEFAULT 1,
			copy_codec INTEGER NOT NULL DEFAULT 1,
			read_native_rate INTEGER NOT NULL DEFAULT 1,
			extra_args_json TEXT NOT NULL DEFAULT '[]',
			auto_recover INTEGER NOT NULL DEFAULT 1,
			desired_state TEXT NOT NULL DEFAULT 'stopped',
			runtime_state TEXT NOT NULL DEFAULT 'idle',
			reconnect_count INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			started_at TEXT,
			last_state_at TEXT,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			FOREIGN KEY (node_id) REFERENCES vps_nodes(id) ON DELETE RESTRICT
		);`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_tasks_running_stream_key
			ON stream_tasks(stream_key_hash)
			WHERE desired_state = 'running' AND stream_key_hash != '';`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_node_id ON stream_tasks(node_id);`,
		`CREATE TABLE IF NOT EXISTS event_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			entity_type TEXT NOT NULL,
			entity_id TEXT NOT NULL,
			event_type TEXT NOT NULL,
			level TEXT NOT NULL DEFAULT 'info',
			message TEXT NOT NULL,
			detail_json TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_event_logs_entity ON event_logs(entity_type, entity_id, id DESC);`,
	}

	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("migrate failed: %w", err)
		}
	}

	// 增量列迁移：无损兼容老版本 livehub.db，新增抖音转播与滚动录播配置字段。
	addCols := []struct {
		name string
		ddl  string
	}{
		{"douyin_quality", "ALTER TABLE stream_tasks ADD COLUMN douyin_quality TEXT NOT NULL DEFAULT 'ORIGIN';"},
		{"douyin_record_enabled", "ALTER TABLE stream_tasks ADD COLUMN douyin_record_enabled INTEGER NOT NULL DEFAULT 1;"},
		{"douyin_offline_action", "ALTER TABLE stream_tasks ADD COLUMN douyin_offline_action TEXT NOT NULL DEFAULT 'stop';"},
		{"douyin_fallback_video", "ALTER TABLE stream_tasks ADD COLUMN douyin_fallback_video TEXT NOT NULL DEFAULT '';"},
		{"douyin_auto_switch_back", "ALTER TABLE stream_tasks ADD COLUMN douyin_auto_switch_back INTEGER NOT NULL DEFAULT 1;"},
		{"latest_record_path", "ALTER TABLE stream_tasks ADD COLUMN latest_record_path TEXT NOT NULL DEFAULT '';"},
		{"ended_at", "ALTER TABLE stream_tasks ADD COLUMN ended_at TEXT;"},
		{"max_duration_sec", "ALTER TABLE stream_tasks ADD COLUMN max_duration_sec INTEGER NOT NULL DEFAULT 0;"},
	}
	existingCols, err := s.tableColumns("stream_tasks")
	if err != nil {
		return err
	}
	for _, col := range addCols {
		if !existingCols[col.name] {
			if _, err := s.db.Exec(col.ddl); err != nil {
				return fmt.Errorf("add column %s: %w", col.name, err)
			}
		}
	}
	return nil
}

func (s *Store) tableColumns(table string) (map[string]bool, error) {
	rows, err := s.db.Query(fmt.Sprintf("PRAGMA table_info(%s);", table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := make(map[string]bool)
	for rows.Next() {
		var (
			cid        int
			name, ctyp string
			notnull    int
			dflt       sql.NullString
			pk         int
		)
		if err := rows.Scan(&cid, &name, &ctyp, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols[name] = true
	}
	return cols, rows.Err()
}

// GetDouyinSettingsSecrets 读取全局抖音配置（含解密后的 Cookie）。
func (s *Store) GetDouyinSettingsSecrets(ctx context.Context) (DouyinSettingsSecrets, error) {
	out := DouyinSettingsSecrets{
		DouyinSettings: DouyinSettings{
			CheckIntervalSec: 60,
		},
	}
	if enc, err := s.GetSetting(ctx, "douyin_cookie_enc"); err == nil && enc != "" {
		plain, decErr := s.cipher.Decrypt(enc)
		if decErr != nil {
			return out, fmt.Errorf("decrypt douyin cookie: %w", decErr)
		}
		out.Cookie = plain
		out.HasCookie = plain != ""
		out.CookieMasked = protocol.MaskStreamKey(plain)
	}
	if secStr, err := s.GetSetting(ctx, "douyin_check_interval_sec"); err == nil && secStr != "" {
		var sec int
		if _, scanErr := fmt.Sscanf(secStr, "%d", &sec); scanErr == nil && sec >= 15 {
			out.CheckIntervalSec = sec
		}
	}
	return out, nil
}

// SaveDouyinSettings 保存全局抖音配置（cookie 加密存储；留空且 clearCookie=false 保持原值不变）。
func (s *Store) SaveDouyinSettings(ctx context.Context, cookie string, clearCookie bool, checkIntervalSec int) (DouyinSettings, error) {
	if checkIntervalSec < 15 {
		checkIntervalSec = 60
	}
	if clearCookie {
		if err := s.SetSetting(ctx, "douyin_cookie_enc", ""); err != nil {
			return DouyinSettings{}, err
		}
	} else if trimmed := strings.TrimSpace(cookie); trimmed != "" {
		enc, err := s.cipher.Encrypt(trimmed)
		if err != nil {
			return DouyinSettings{}, err
		}
		if err := s.SetSetting(ctx, "douyin_cookie_enc", enc); err != nil {
			return DouyinSettings{}, err
		}
	}
	if err := s.SetSetting(ctx, "douyin_check_interval_sec", fmt.Sprintf("%d", checkIntervalSec)); err != nil {
		return DouyinSettings{}, err
	}
	sec, err := s.GetDouyinSettingsSecrets(ctx)
	if err != nil {
		return DouyinSettings{}, err
	}
	return sec.DouyinSettings, nil
}

// GetSetting 读取 settings 表配置项。
func (s *Store) GetSetting(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return v, err
}

// SetSetting 写入或更新 settings 表配置项。
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO settings(key, value, updated_at) VALUES(?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at
	`, key, value, now)
	return err
}

// CreateNode 新增 VPS 节点，自动生成加密的 agent_token。
func (s *Store) CreateNode(ctx context.Context, in NodeInput) (Node, error) {
	in = normalizeNodeInput(in)
	if in.Name == "" || in.Host == "" {
		return Node{}, errors.New("name and host are required")
	}

	pwEnc, err := s.cipher.Encrypt(in.SSHPassword)
	if err != nil {
		return Node{}, err
	}
	pkEnc, err := s.cipher.Encrypt(in.SSHPrivateKey)
	if err != nil {
		return Node{}, err
	}
	tok, err := GenerateRandomHex(32)
	if err != nil {
		return Node{}, err
	}
	tokEnc, err := s.cipher.Encrypt(tok)
	if err != nil {
		return Node{}, err
	}

	tagsJSON, _ := json.Marshal(in.Tags)
	id := uuid.NewString()
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO vps_nodes(
			id, name, host, ssh_port, ssh_user, auth_type,
			ssh_password_enc, ssh_private_key_enc, tags_json, note,
			agent_listen_addr, agent_token_enc, status, created_at, updated_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, id, in.Name, in.Host, in.SSHPort, in.SSHUser, string(in.AuthType),
		pwEnc, pkEnc, string(tagsJSON), in.Note,
		in.AgentListenAddr, tokEnc, string(protocol.NodeStatusPending), nowStr, nowStr)
	if err != nil {
		return Node{}, err
	}
	return s.GetNode(ctx, id)
}

// UpdateNode 更新节点信息；ssh_password / ssh_private_key 留空则保持原密文不变。
func (s *Store) UpdateNode(ctx context.Context, id string, in NodeInput) (Node, error) {
	existing, err := s.GetNodeWithSecrets(ctx, id)
	if err != nil {
		return Node{}, err
	}
	in = normalizeNodeInput(in)
	if in.Name == "" || in.Host == "" {
		return Node{}, errors.New("name and host are required")
	}

	pwPlain := existing.SSHPassword
	if in.SSHPassword != "" {
		pwPlain = in.SSHPassword
	}
	pkPlain := existing.SSHPrivateKey
	if in.SSHPrivateKey != "" {
		pkPlain = in.SSHPrivateKey
	}

	pwEnc, err := s.cipher.Encrypt(pwPlain)
	if err != nil {
		return Node{}, err
	}
	pkEnc, err := s.cipher.Encrypt(pkPlain)
	if err != nil {
		return Node{}, err
	}

	tagsJSON, _ := json.Marshal(in.Tags)
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)

	// 若主机或端口变更，清空旧的 Host Key 指纹以便重新学习。
	hostKeyFP := existing.HostKeyFingerprint
	if existing.Host != in.Host || existing.SSHPort != in.SSHPort {
		hostKeyFP = ""
	}

	_, err = s.db.ExecContext(ctx, `
		UPDATE vps_nodes SET
			name = ?, host = ?, ssh_port = ?, ssh_user = ?, auth_type = ?,
			ssh_password_enc = ?, ssh_private_key_enc = ?, host_key_fingerprint = ?,
			tags_json = ?, note = ?, agent_listen_addr = ?, updated_at = ?
		WHERE id = ?
	`, in.Name, in.Host, in.SSHPort, in.SSHUser, string(in.AuthType),
		pwEnc, pkEnc, hostKeyFP, string(tagsJSON), in.Note, in.AgentListenAddr, nowStr, id)
	if err != nil {
		return Node{}, err
	}
	return s.GetNode(ctx, id)
}

// ResetNodeHostKey 显式清空节点记录的 SSH Host Key 指纹（用于 VPS 重装系统后重新信任）。
func (s *Store) ResetNodeHostKey(ctx context.Context, id string) error {
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `UPDATE vps_nodes SET host_key_fingerprint = '', updated_at = ? WHERE id = ?`, nowStr, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateNodeHostKey 记录节点首次连接学习到的 SSH Host Key 指纹。
func (s *Store) UpdateNodeHostKey(ctx context.Context, id, fingerprint string) error {
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `UPDATE vps_nodes SET host_key_fingerprint = ?, updated_at = ? WHERE id = ?`, fingerprint, nowStr, id)
	return err
}

// UpdateNodeStatus 更新节点状态与最近心跳时间。
func (s *Store) UpdateNodeStatus(ctx context.Context, id string, status protocol.NodeStatus, agentVersion, ffmpegVersion string, seenAt *time.Time) error {
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	var seenStr any
	if seenAt != nil {
		seenStr = seenAt.UTC().Format(time.RFC3339Nano)
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE vps_nodes SET
			status = ?,
			agent_version = CASE WHEN ? != '' THEN ? ELSE agent_version END,
			ffmpeg_version = CASE WHEN ? != '' THEN ? ELSE ffmpeg_version END,
			last_seen_at = COALESCE(?, last_seen_at),
			updated_at = ?
		WHERE id = ?
	`, string(status), agentVersion, agentVersion, ffmpegVersion, ffmpegVersion, seenStr, nowStr, id)
	return err
}

// ResetStuckDeployingNodes 在控制端重启时，将上次异常中断遗留在 deploying 状态的节点重置，防止界面永久卡死。
func (s *Store) ResetStuckDeployingNodes(ctx context.Context) (int64, error) {
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `
		UPDATE vps_nodes
		SET status = ?, last_deploy_error = '上次部署因控制端退出而中断，请重新部署', updated_at = ?
		WHERE status = ?
	`, string(protocol.NodeStatusDeployFailed), nowStr, string(protocol.NodeStatusDeploying))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// UpdateNodeDeployResult 更新节点最近一次 SSH 自动部署结果。
func (s *Store) UpdateNodeDeployResult(ctx context.Context, id string, status protocol.NodeStatus, agentVersion, ffmpegVersion, deployErr string) error {
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	var seenStr any
	if status == protocol.NodeStatusOnline {
		seenStr = nowStr
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE vps_nodes SET
			status = ?,
			agent_version = CASE WHEN ? != '' THEN ? ELSE agent_version END,
			ffmpeg_version = CASE WHEN ? != '' THEN ? ELSE ffmpeg_version END,
			last_deploy_error = ?,
			last_deploy_at = ?,
			last_seen_at = COALESCE(?, last_seen_at),
			updated_at = ?
		WHERE id = ?
	`, string(status), agentVersion, agentVersion, ffmpegVersion, ffmpegVersion, deployErr, nowStr, seenStr, nowStr, id)
	return err
}

// GetNode 查询单个脱敏后的 VPS 节点。
func (s *Store) GetNode(ctx context.Context, id string) (Node, error) {
	sec, err := s.GetNodeWithSecrets(ctx, id)
	if err != nil {
		return Node{}, err
	}
	return sec.Node, nil
}

// GetNodeWithSecrets 查询单个节点及其解密后的 SSH/Agent 凭据。
func (s *Store) GetNodeWithSecrets(ctx context.Context, id string) (NodeSecrets, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, host, ssh_port, ssh_user, auth_type,
		       ssh_password_enc, ssh_private_key_enc, host_key_fingerprint,
		       tags_json, note, agent_listen_addr, agent_token_enc,
		       agent_version, ffmpeg_version, status, last_deploy_error,
		       last_deploy_at, last_seen_at, created_at, updated_at
		FROM vps_nodes WHERE id = ?
	`, id)
	return s.scanNodeSecrets(row)
}

// ListNodes 列出全部脱敏节点（按创建时间倒序）。
func (s *Store) ListNodes(ctx context.Context) ([]Node, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, host, ssh_port, ssh_user, auth_type,
		       ssh_password_enc, ssh_private_key_enc, host_key_fingerprint,
		       tags_json, note, agent_listen_addr, agent_token_enc,
		       agent_version, ffmpeg_version, status, last_deploy_error,
		       last_deploy_at, last_seen_at, created_at, updated_at
		FROM vps_nodes ORDER BY created_at DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	nodes := make([]Node, 0)
	for rows.Next() {
		sec, err := s.scanNodeSecrets(rows)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, sec.Node)
	}
	return nodes, rows.Err()
}

// ListNodesWithSecrets 供后台巡检器读取全部节点的连接凭据。
func (s *Store) ListNodesWithSecrets(ctx context.Context) ([]NodeSecrets, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, host, ssh_port, ssh_user, auth_type,
		       ssh_password_enc, ssh_private_key_enc, host_key_fingerprint,
		       tags_json, note, agent_listen_addr, agent_token_enc,
		       agent_version, ffmpeg_version, status, last_deploy_error,
		       last_deploy_at, last_seen_at, created_at, updated_at
		FROM vps_nodes ORDER BY created_at DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	nodes := make([]NodeSecrets, 0)
	for rows.Next() {
		sec, err := s.scanNodeSecrets(rows)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, sec)
	}
	return nodes, rows.Err()
}

// DeleteNode 删除指定节点；若该节点下仍有关联任务则返回 ErrNodeHasTasks。
func (s *Store) DeleteNode(ctx context.Context, id string) error {
	var cnt int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM stream_tasks WHERE node_id = ?`, id).Scan(&cnt); err != nil {
		return err
	}
	if cnt > 0 {
		return ErrNodeHasTasks
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM vps_nodes WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// CreateTask 创建推流任务（允许初始 StreamKey 留空，但启动前必须填写）。
func (s *Store) CreateTask(ctx context.Context, in TaskInput) (Task, error) {
	in = normalizeTaskInput(in)
	if err := validateTaskInput(in); err != nil {
		return Task{}, err
	}
	if _, err := s.GetNode(ctx, in.NodeID); err != nil {
		return Task{}, fmt.Errorf("target node not found: %w", err)
	}

	keyEnc, err := s.cipher.Encrypt(in.StreamKey)
	if err != nil {
		return Task{}, err
	}
	keyHash := s.cipher.HashStreamKey(in.StreamKey)
	keyMasked := protocol.MaskStreamKey(in.StreamKey)
	extraJSON, _ := json.Marshal(in.ExtraArgs)

	id := uuid.NewString()
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO stream_tasks(
			id, name, node_id, source_type, source_path, rtmp_url,
			stream_key_enc, stream_key_hash, stream_key_masked,
			loop_enabled, max_duration_sec, copy_codec, read_native_rate, extra_args_json, auto_recover,
			douyin_quality, douyin_record_enabled, douyin_offline_action, douyin_fallback_video, douyin_auto_switch_back,
			desired_state, runtime_state, reconnect_count, last_error, created_at, updated_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, '', ?, ?)
	`, id, in.Name, in.NodeID, string(in.SourceType), in.SourcePath, in.RTMPURL,
		keyEnc, keyHash, keyMasked,
		boolToInt(in.LoopEnabled), in.MaxDurationSec, boolToInt(in.CopyCodec), boolToInt(in.ReadNativeRate),
		string(extraJSON), boolToInt(in.AutoRecover),
		in.DouyinQuality, boolToInt(in.DouyinRecordEnabled), string(in.DouyinOfflineAction), in.DouyinFallbackVideo, boolToInt(in.DouyinAutoSwitchBack),
		string(protocol.DesiredStateStopped), string(protocol.TaskStateIdle), nowStr, nowStr)
	if err != nil {
		return Task{}, err
	}
	return s.GetTask(ctx, id)
}

// UpdateTask 更新任务配置；StreamKey 留空表示保持原有推流码不变。
func (s *Store) UpdateTask(ctx context.Context, id string, in TaskInput) (Task, error) {
	existing, err := s.GetTaskWithSecret(ctx, id)
	if err != nil {
		return Task{}, err
	}
	in = normalizeTaskInput(in)
	if err := validateTaskInput(in); err != nil {
		return Task{}, err
	}
	if _, err := s.GetNode(ctx, in.NodeID); err != nil {
		return Task{}, fmt.Errorf("target node not found: %w", err)
	}

	keyPlain := existing.StreamKey
	if in.StreamKey != "" {
		keyPlain = in.StreamKey
	}
	keyEnc, err := s.cipher.Encrypt(keyPlain)
	if err != nil {
		return Task{}, err
	}
	keyHash := s.cipher.HashStreamKey(keyPlain)
	keyMasked := protocol.MaskStreamKey(keyPlain)
	extraJSON, _ := json.Marshal(in.ExtraArgs)
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)

	_, err = s.db.ExecContext(ctx, `
		UPDATE stream_tasks SET
			name = ?, node_id = ?, source_type = ?, source_path = ?, rtmp_url = ?,
			stream_key_enc = ?, stream_key_hash = ?, stream_key_masked = ?,
			loop_enabled = ?, max_duration_sec = ?, copy_codec = ?, read_native_rate = ?, extra_args_json = ?,
			auto_recover = ?,
			douyin_quality = ?, douyin_record_enabled = ?, douyin_offline_action = ?, douyin_fallback_video = ?, douyin_auto_switch_back = ?,
			updated_at = ?
		WHERE id = ?
	`, in.Name, in.NodeID, string(in.SourceType), in.SourcePath, in.RTMPURL,
		keyEnc, keyHash, keyMasked,
		boolToInt(in.LoopEnabled), in.MaxDurationSec, boolToInt(in.CopyCodec), boolToInt(in.ReadNativeRate),
		string(extraJSON), boolToInt(in.AutoRecover),
		in.DouyinQuality, boolToInt(in.DouyinRecordEnabled), string(in.DouyinOfflineAction), in.DouyinFallbackVideo, boolToInt(in.DouyinAutoSwitchBack),
		nowStr, id)
	if err != nil {
		return Task{}, err
	}
	return s.GetTask(ctx, id)
}

// SetTaskDesiredState 原子更新任务期望状态；当 desired=running 且触发同 Stream Key 唯一索引冲突时返回 StreamKeyConflictError。
func (s *Store) SetTaskDesiredState(ctx context.Context, id string, desired protocol.DesiredState) error {
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `UPDATE stream_tasks SET desired_state = ?, updated_at = ? WHERE id = ?`, string(desired), nowStr, id)
	if err != nil {
		if desired == protocol.DesiredStateRunning && isUniqueConstraintErr(err) {
			if conflict := s.lookupStreamKeyConflict(ctx, id); conflict != nil {
				return conflict
			}
		}
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) lookupStreamKeyConflict(ctx context.Context, selfID string) *StreamKeyConflictError {
	var hash string
	if err := s.db.QueryRowContext(ctx, `SELECT stream_key_hash FROM stream_tasks WHERE id = ?`, selfID).Scan(&hash); err != nil || hash == "" {
		return nil
	}
	var c StreamKeyConflictError
	err := s.db.QueryRowContext(ctx, `
		SELECT t.id, t.name, t.node_id, COALESCE(n.name, '')
		FROM stream_tasks t
		LEFT JOIN vps_nodes n ON n.id = t.node_id
		WHERE t.stream_key_hash = ? AND t.desired_state = 'running' AND t.id != ?
		LIMIT 1
	`, hash, selfID).Scan(&c.ConflictTaskID, &c.ConflictTaskName, &c.ConflictNodeID, &c.ConflictNodeName)
	if err != nil {
		return nil
	}
	return &c
}

// FindDuplicateStreamKeyTasks 返回使用相同 Stream Key 哈希的其他任务（用于创建/编辑时提示）。
func (s *Store) FindDuplicateStreamKeyTasks(ctx context.Context, streamKey, excludeTaskID string) ([]Task, error) {
	hash := s.cipher.HashStreamKey(streamKey)
	if hash == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+taskSelectCols+`
		FROM stream_tasks t
		LEFT JOIN vps_nodes n ON n.id = t.node_id
		WHERE t.stream_key_hash = ? AND t.id != ?
	`, hash, excludeTaskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Task
	for rows.Next() {
		ts, err := s.scanTaskSecret(rows, false)
		if err != nil {
			return nil, err
		}
		out = append(out, ts.Task)
	}
	return out, rows.Err()
}

// UpdateTaskRuntime 仅在运行状态、重连次数或错误变化时落库，避免高频写磁盘。
func (s *Store) UpdateTaskRuntime(ctx context.Context, id string, runtimeState protocol.TaskState, reconnectCount int, lastError string, startedAt *time.Time) error {
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	var startedStr any
	if startedAt != nil {
		startedStr = startedAt.UTC().Format(time.RFC3339Nano)
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE stream_tasks SET
			runtime_state = ?, reconnect_count = ?, last_error = ?,
			started_at = ?, last_state_at = ?, updated_at = ?
		WHERE id = ?
	`, string(runtimeState), reconnectCount, lastError, startedStr, nowStr, nowStr, id)
	return err
}

// MarkTaskCompleted 将曾经开播过的任务归档为 completed 终态（同时置 desired_state=stopped 并记录 ended_at）。
func (s *Store) MarkTaskCompleted(ctx context.Context, id string, reconnectCount int, note string) error {
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `
		UPDATE stream_tasks SET
			desired_state = ?,
			runtime_state = ?,
			reconnect_count = ?,
			last_error = ?,
			ended_at = ?,
			last_state_at = ?,
			updated_at = ?
		WHERE id = ?
	`, string(protocol.DesiredStateStopped), string(protocol.TaskStateCompleted), reconnectCount, note, nowStr, nowStr, nowStr, id)
	return err
}

// UpdateTaskLatestRecord 持久化抖音任务最新保存的 1 小时录播路径。
func (s *Store) UpdateTaskLatestRecord(ctx context.Context, id, recordPath string) error {
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `UPDATE stream_tasks SET latest_record_path = ?, updated_at = ? WHERE id = ?`, recordPath, nowStr, id)
	return err
}

// GetTask 查询单个脱敏任务。
func (s *Store) GetTask(ctx context.Context, id string) (Task, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT `+taskSelectCols+`
		FROM stream_tasks t
		LEFT JOIN vps_nodes n ON n.id = t.node_id
		WHERE t.id = ?
	`, id)
	ts, err := s.scanTaskSecret(row, false)
	if err != nil {
		return Task{}, err
	}
	return ts.Task, nil
}

// GetTaskWithSecret 查询单个任务及解密后的 Stream Key。
func (s *Store) GetTaskWithSecret(ctx context.Context, id string) (TaskSecret, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT `+taskSelectCols+`
		FROM stream_tasks t
		LEFT JOIN vps_nodes n ON n.id = t.node_id
		WHERE t.id = ?
	`, id)
	return s.scanTaskSecret(row, true)
}

// ListTasks 列出所有脱敏任务（可选按 nodeID 过滤）。
func (s *Store) ListTasks(ctx context.Context, nodeID string) ([]Task, error) {
	query := `SELECT ` + taskSelectCols + ` FROM stream_tasks t LEFT JOIN vps_nodes n ON n.id = t.node_id`
	var args []any
	if strings.TrimSpace(nodeID) != "" {
		query += ` WHERE t.node_id = ?`
		args = append(args, nodeID)
	}
	query += ` ORDER BY t.created_at DESC`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	tasks := make([]Task, 0)
	for rows.Next() {
		ts, err := s.scanTaskSecret(rows, false)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, ts.Task)
	}
	return tasks, rows.Err()
}

// ListTasksByNodeWithSecrets 供巡检器读取指定节点下全部任务及密钥以便自动恢复。
func (s *Store) ListTasksByNodeWithSecrets(ctx context.Context, nodeID string) ([]TaskSecret, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+taskSelectCols+`
		FROM stream_tasks t
		LEFT JOIN vps_nodes n ON n.id = t.node_id
		WHERE t.node_id = ?
	`, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]TaskSecret, 0)
	for rows.Next() {
		ts, err := s.scanTaskSecret(rows, true)
		if err != nil {
			return nil, err
		}
		out = append(out, ts)
	}
	return out, rows.Err()
}

// DeleteTask 删除指定推流任务。
func (s *Store) DeleteTask(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM stream_tasks WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// AddEvent 写入一条轻量运维事件，并在超过保留上限时滚动清理最旧记录。
func (s *Store) AddEvent(ctx context.Context, entityType, entityID, eventType, level, message, detailJSON string) error {
	if level == "" {
		level = "info"
	}
	if len(message) > 1000 {
		message = message[:1000]
	}
	if len(detailJSON) > 4096 {
		detailJSON = detailJSON[:4096]
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO event_logs(entity_type, entity_id, event_type, level, message, detail_json, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)
	`, entityType, entityID, eventType, level, message, detailJSON, nowStr)
	if err != nil {
		return err
	}
	// 超过 maxEventLogs 自动截断旧日志，防止磁盘无限膨胀。
	_, _ = s.db.ExecContext(ctx, `
		DELETE FROM event_logs
		WHERE id NOT IN (SELECT id FROM event_logs ORDER BY id DESC LIMIT ?)
	`, maxEventLogs)
	return nil
}

// ListEvents 查询最近的运维事件日志。
func (s *Store) ListEvents(ctx context.Context, entityType, entityID string, limit int) ([]EventLog, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	query := `SELECT id, entity_type, entity_id, event_type, level, message, detail_json, created_at FROM event_logs WHERE 1=1`
	var args []any
	if entityType != "" {
		query += ` AND entity_type = ?`
		args = append(args, entityType)
	}
	if entityID != "" {
		query += ` AND entity_id = ?`
		args = append(args, entityID)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	events := make([]EventLog, 0)
	for rows.Next() {
		var ev EventLog
		var createdStr string
		if err := rows.Scan(&ev.ID, &ev.EntityType, &ev.EntityID, &ev.EventType, &ev.Level, &ev.Message, &ev.DetailJSON, &createdStr); err != nil {
			return nil, err
		}
		ev.CreatedAt = parseTime(createdStr)
		events = append(events, ev)
	}
	return events, rows.Err()
}

type scanner interface {
	Scan(dest ...any) error
}

const taskSelectCols = `
	t.id, t.name, t.node_id, COALESCE(n.name, ''),
	t.source_type, t.source_path, t.rtmp_url,
	t.stream_key_enc, t.stream_key_hash, t.stream_key_masked,
	t.loop_enabled, t.max_duration_sec, t.copy_codec, t.read_native_rate, t.extra_args_json, t.auto_recover,
	t.douyin_quality, t.douyin_record_enabled, t.douyin_offline_action, t.douyin_fallback_video, t.douyin_auto_switch_back, t.latest_record_path,
	t.desired_state, t.runtime_state, t.reconnect_count, t.last_error,
	t.started_at, t.ended_at, t.last_state_at, t.created_at, t.updated_at
`

func (s *Store) scanNodeSecrets(sc scanner) (NodeSecrets, error) {
	var (
		out                              NodeSecrets
		authType, status, tagsJSON       string
		pwEnc, pkEnc, tokEnc             string
		deployAt, seenAt                 sql.NullString
		createdStr, updatedStr           string
	)
	err := sc.Scan(
		&out.ID, &out.Name, &out.Host, &out.SSHPort, &out.SSHUser, &authType,
		&pwEnc, &pkEnc, &out.HostKeyFingerprint,
		&tagsJSON, &out.Note, &out.AgentListenAddr, &tokEnc,
		&out.AgentVersion, &out.FFmpegVersion, &status, &out.LastDeployError,
		&deployAt, &seenAt, &createdStr, &updatedStr,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return NodeSecrets{}, ErrNotFound
		}
		return NodeSecrets{}, err
	}

	out.AuthType = protocol.AuthType(authType)
	out.Status = protocol.NodeStatus(status)
	out.HasPassword = pwEnc != ""
	out.HasPrivateKey = pkEnc != ""
	_ = json.Unmarshal([]byte(tagsJSON), &out.Tags)
	if out.Tags == nil {
		out.Tags = []string{}
	}
	out.LastDeployAt = parseNullTime(deployAt)
	out.LastSeenAt = parseNullTime(seenAt)
	out.CreatedAt = parseTime(createdStr)
	out.UpdatedAt = parseTime(updatedStr)

	if out.SSHPassword, err = s.cipher.Decrypt(pwEnc); err != nil {
		return NodeSecrets{}, fmt.Errorf("decrypt ssh_password: %w", err)
	}
	if out.SSHPrivateKey, err = s.cipher.Decrypt(pkEnc); err != nil {
		return NodeSecrets{}, fmt.Errorf("decrypt ssh_private_key: %w", err)
	}
	if out.AgentToken, err = s.cipher.Decrypt(tokEnc); err != nil {
		return NodeSecrets{}, fmt.Errorf("decrypt agent_token: %w", err)
	}
	return out, nil
}

func (s *Store) scanTaskSecret(sc scanner, decryptKey bool) (TaskSecret, error) {
	var (
		out                                         TaskSecret
		sourceType, desired, runtimeState           string
		keyEnc, extraJSON, offlineAction            string
		loopInt, copyInt, readNativeInt, recoverInt int
		dyRecInt, dySwitchInt                       int
		startedAt, endedAt, lastStateAt             sql.NullString
		createdStr, updatedStr                      string
	)
	err := sc.Scan(
		&out.ID, &out.Name, &out.NodeID, &out.NodeName,
		&sourceType, &out.SourcePath, &out.RTMPURL,
		&keyEnc, &out.StreamKeyHash, &out.StreamKeyMasked,
		&loopInt, &out.MaxDurationSec, &copyInt, &readNativeInt, &extraJSON, &recoverInt,
		&out.DouyinQuality, &dyRecInt, &offlineAction, &out.DouyinFallbackVideo, &dySwitchInt, &out.LatestRecordPath,
		&desired, &runtimeState, &out.ReconnectCount, &out.LastError,
		&startedAt, &endedAt, &lastStateAt, &createdStr, &updatedStr,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return TaskSecret{}, ErrNotFound
		}
		return TaskSecret{}, err
	}

	out.SourceType = protocol.SourceType(sourceType)
	out.DesiredState = protocol.DesiredState(desired)
	out.RuntimeState = protocol.TaskState(runtimeState)
	out.HasStreamKey = keyEnc != ""
	out.LoopEnabled = loopInt != 0
	out.CopyCodec = copyInt != 0
	out.ReadNativeRate = readNativeInt != 0
	out.AutoRecover = recoverInt != 0
	out.DouyinQuality = douyin.NormalizeQuality(out.DouyinQuality)
	out.DouyinRecordEnabled = dyRecInt != 0
	out.DouyinOfflineAction = protocol.NormalizeOfflineAction(protocol.OfflineAction(offlineAction))
	out.DouyinAutoSwitchBack = dySwitchInt != 0
	_ = json.Unmarshal([]byte(extraJSON), &out.ExtraArgs)
	if out.ExtraArgs == nil {
		out.ExtraArgs = []string{}
	}
	out.StartedAt = parseNullTime(startedAt)
	out.EndedAt = parseNullTime(endedAt)
	out.LastStateAt = parseNullTime(lastStateAt)
	out.CreatedAt = parseTime(createdStr)
	out.UpdatedAt = parseTime(updatedStr)

	if decryptKey && keyEnc != "" {
		if out.StreamKey, err = s.cipher.Decrypt(keyEnc); err != nil {
			return TaskSecret{}, fmt.Errorf("decrypt stream_key: %w", err)
		}
	}
	return out, nil
}

func normalizeNodeInput(in NodeInput) NodeInput {
	in.Name = strings.TrimSpace(in.Name)
	in.Host = strings.TrimSpace(in.Host)
	if in.SSHPort <= 0 {
		in.SSHPort = 22
	}
	in.SSHUser = strings.TrimSpace(in.SSHUser)
	if in.SSHUser == "" {
		in.SSHUser = "root"
	}
	if in.AuthType != protocol.AuthTypePrivateKey {
		in.AuthType = protocol.AuthTypePassword
	}
	in.AgentListenAddr = strings.TrimSpace(in.AgentListenAddr)
	if in.AgentListenAddr == "" {
		in.AgentListenAddr = "127.0.0.1:18080"
	}
	if in.Tags == nil {
		in.Tags = []string{}
	}
	return in
}

func normalizeTaskInput(in TaskInput) TaskInput {
	in.Name = strings.TrimSpace(in.Name)
	in.NodeID = strings.TrimSpace(in.NodeID)
	in.SourcePath = strings.TrimSpace(in.SourcePath)
	in.RTMPURL = strings.TrimSpace(in.RTMPURL)
	if in.RTMPURL == "" {
		in.RTMPURL = protocol.DefaultYouTubeRTMPURL
	}
	in.StreamKey = strings.TrimSpace(in.StreamKey)
	if in.SourceType == "" {
		in.SourceType = protocol.SourceTypeLocalFile
	}
	if in.SourceType == protocol.SourceTypeRemoteURL || in.SourceType == protocol.SourceTypeDouyin {
		in.LoopEnabled = false
		if in.SourceType == protocol.SourceTypeDouyin {
			in.ReadNativeRate = false
		}
	}
	in.DouyinQuality = douyin.NormalizeQuality(in.DouyinQuality)
	in.DouyinOfflineAction = protocol.NormalizeOfflineAction(in.DouyinOfflineAction)
	in.DouyinFallbackVideo = strings.TrimSpace(in.DouyinFallbackVideo)
	// 仅在启用循环播放（本地/播放列表勾选循环，或抖音选择下播循环垫播）时保留最大播放时长。
	supportsMaxDuration := ((in.SourceType == protocol.SourceTypeLocalFile || in.SourceType == protocol.SourceTypePlaylist) && in.LoopEnabled) ||
		(in.SourceType == protocol.SourceTypeDouyin && (in.DouyinOfflineAction == protocol.OfflineActionReplay || in.DouyinOfflineAction == protocol.OfflineActionVideo))
	if !supportsMaxDuration || in.MaxDurationSec < 0 {
		in.MaxDurationSec = 0
	}
	if in.ExtraArgs == nil {
		in.ExtraArgs = []string{}
	}
	return in
}

func validateTaskInput(in TaskInput) error {
	if in.Name == "" {
		return errors.New("task name is required")
	}
	if in.NodeID == "" {
		return errors.New("node_id is required")
	}
	if !in.SourceType.Valid() {
		return fmt.Errorf("invalid source_type: %q", in.SourceType)
	}
	if in.SourcePath == "" {
		return errors.New("source_path is required")
	}
	if in.SourceType == protocol.SourceTypeDouyin {
		if _, err := douyin.ExtractRoomID(in.SourcePath); err != nil {
			return err
		}
		if in.DouyinOfflineAction == protocol.OfflineActionVideo && in.DouyinFallbackVideo == "" {
			return errors.New("下播策略为指定 VPS 视频时，必须选择或填写垫播视频路径")
		}
	}
	if in.RTMPURL == "" {
		return errors.New("rtmp_url is required")
	}
	return nil
}

func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") || strings.Contains(msg, "idx_tasks_running_stream_key")
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

func parseNullTime(ns sql.NullString) *time.Time {
	if !ns.Valid || ns.String == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, ns.String)
	if err != nil {
		return nil
	}
	return &t
}
