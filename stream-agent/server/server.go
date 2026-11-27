package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"yt-livehub/protocol"
	"yt-livehub/protocol/douyin"
	"yt-livehub/stream-agent/ffmpeg"
	"yt-livehub/stream-agent/metrics"
	"yt-livehub/stream-agent/supervisor"
)

// Server 提供受 Bearer Token 保护的本地 HTTP 控制与状态查询接口。
type Server struct {
	token         string
	ffmpegPath    string
	ffmpegVersion string
	agentSHA256   string
	startedAt     time.Time
	manager       *supervisor.Manager
	collector     *metrics.Collector
	douyinParser  *douyin.Parser
	logger        *slog.Logger
	mux           *http.ServeMux
}

// New 创建 stream-agent HTTP 处理器，并在启动时计算自身二进制 SHA-256 供控制端精准判断更新。
func New(token, ffmpegPath string, mgr *supervisor.Manager, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	ffVer, _ := ffmpeg.CheckVersion(context.Background(), ffmpegPath)
	s := &Server{
		token:         strings.TrimSpace(token),
		ffmpegPath:    ffmpegPath,
		ffmpegVersion: ffVer,
		agentSHA256:   computeSelfSHA256(),
		startedAt:     time.Now(),
		manager:       mgr,
		collector:     metrics.NewCollector(),
		douyinParser:  douyin.NewParser(),
		logger:        logger,
		mux:           http.NewServeMux(),
	}
	s.routes()
	return s
}

func computeSelfSHA256() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	f, err := os.Open(exe)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/v1/tasks", s.handleListTasks)
	s.mux.HandleFunc("GET /api/v1/tasks/{id}", s.handleGetTask)
	s.mux.HandleFunc("POST /api/v1/tasks/{id}/start", s.handleStartTask)
	s.mux.HandleFunc("POST /api/v1/tasks/{id}/stop", s.handleStopTask)
	s.mux.HandleFunc("POST /api/v1/files/check", s.handleCheckFile)
	s.mux.HandleFunc("POST /api/v1/douyin/probe", s.handleProbeDouyin)
}

// Handler 返回挂载了鉴权中间件的 http.Handler。
func (s *Server) Handler() http.Handler {
	return s.authMiddleware(s.mux)
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.token == "" {
			writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: "agent token is not configured"})
			return
		}
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		const prefix = "Bearer "
		if !strings.HasPrefix(auth, prefix) {
			writeJSON(w, http.StatusUnauthorized, protocol.ErrorResponse{Error: "missing bearer token"})
			return
		}
		got := strings.TrimSpace(strings.TrimPrefix(auth, prefix))
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
			writeJSON(w, http.StatusUnauthorized, protocol.ErrorResponse{Error: "invalid bearer token"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, protocol.HealthResponse{
		Status:        "ok",
		AgentVersion:  protocol.AgentVersion,
		AgentSHA256:   s.agentSHA256,
		FFmpegVersion: s.ffmpegVersion,
		UptimeSec:     int64(time.Since(s.startedAt).Seconds()),
		ActiveTasks:   s.manager.ActiveCount(),
		Metrics:       s.collector.Collect(),
	})
}

func (s *Server) handleListTasks(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"tasks": s.manager.ListTasks(),
	})
}

func (s *Server) handleGetTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	st, ok := s.manager.GetTask(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "task not found"})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleStartTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if strings.TrimSpace(id) == "" {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "task id is required"})
		return
	}

	var spec protocol.TaskSpec
	if err := decodeJSON(r, &spec); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	spec.TaskID = id

	st, err := s.manager.StartTask(spec)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{
			Error:   err.Error(),
			Details: st,
		})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleStopTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	st := s.manager.StopTask(id)
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleCheckFile(w http.ResponseWriter, r *http.Request) {
	var req protocol.FileCheckRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	resp := ffmpeg.CheckFile(r.Context(), s.ffmpegPath, req.Path)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleProbeDouyin(w http.ResponseWriter, r *http.Request) {
	var req protocol.DouyinProbeRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	info, err := s.douyinParser.Parse(r.Context(), req.URL, req.Cookie, req.Quality)
	if err != nil {
		writeJSON(w, http.StatusOK, protocol.DouyinProbeResponse{
			RateLimited: douyin.IsRateLimited(err),
			Error:       err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, protocol.DouyinProbeResponse{
		RoomID:     info.RoomID,
		AnchorName: info.AnchorName,
		RoomTitle:  info.RoomTitle,
		IsLive:     info.IsLive,
		Quality:    info.Quality,
		StreamType: info.StreamType,
		HasStream:  info.StreamURL != "",
	})
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	if err := dec.Decode(dst); err != nil {
		return errors.New("invalid json payload: " + err.Error())
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
