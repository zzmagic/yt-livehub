package api

import (
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"yt-livehub/livehub/service"
	"yt-livehub/livehub/store"
	"yt-livehub/protocol"
)

//go:embed web/*
var webAssets embed.FS

// Server 暴露 livehub 强制鉴权 REST API 与内嵌极简 Web 管理界面。
type Server struct {
	svc    *service.Service
	auth   *AuthManager
	logger *slog.Logger
	mux    *http.ServeMux
}

// New 创建 livehub HTTP Server。
func New(svc *service.Service, auth *AuthManager, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		svc:    svc,
		auth:   auth,
		logger: logger,
		mux:    http.NewServeMux(),
	}
	s.routes()
	return s
}

// Handler 返回挂载了访问日志与安全头的顶层处理器。
func (s *Server) Handler() http.Handler {
	return s.loggingMiddleware(s.mux)
}

func (s *Server) routes() {
	// 认证接口（仅 login 无需鉴权）。
	s.mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	s.mux.HandleFunc("POST /api/v1/auth/logout", s.requireAuth(s.handleLogout))
	s.mux.HandleFunc("GET /api/v1/auth/me", s.requireAuth(s.handleMe))

	// 总览与日志。
	s.mux.HandleFunc("GET /api/v1/overview", s.requireAuth(s.handleOverview))
	s.mux.HandleFunc("GET /api/v1/events", s.requireAuth(s.handleListEvents))
	s.mux.HandleFunc("GET /api/v1/settings/douyin", s.requireAuth(s.handleGetDouyinSettings))
	s.mux.HandleFunc("PUT /api/v1/settings/douyin", s.requireAuth(s.handleUpdateDouyinSettings))

	// VPS 节点管理。
	s.mux.HandleFunc("GET /api/v1/nodes", s.requireAuth(s.handleListNodes))
	s.mux.HandleFunc("POST /api/v1/nodes", s.requireAuth(s.handleCreateNode))
	s.mux.HandleFunc("GET /api/v1/nodes/{id}", s.requireAuth(s.handleGetNode))
	s.mux.HandleFunc("PUT /api/v1/nodes/{id}", s.requireAuth(s.handleUpdateNode))
	s.mux.HandleFunc("DELETE /api/v1/nodes/{id}", s.requireAuth(s.handleDeleteNode))
	s.mux.HandleFunc("POST /api/v1/nodes/{id}/test-ssh", s.requireAuth(s.handleTestNodeSSH))
	s.mux.HandleFunc("POST /api/v1/nodes/{id}/reset-host-key", s.requireAuth(s.handleResetHostKey))
	s.mux.HandleFunc("POST /api/v1/nodes/{id}/deploy", s.requireAuth(s.handleDeployNode))
	s.mux.HandleFunc("POST /api/v1/nodes/{id}/check-file", s.requireAuth(s.handleCheckNodeFile))
	s.mux.HandleFunc("POST /api/v1/nodes/{id}/douyin/probe", s.requireAuth(s.handleProbeNodeDouyin))
	s.mux.HandleFunc("GET /api/v1/nodes/{id}/videos", s.requireAuth(s.handleListNodeVideos))
	s.mux.HandleFunc("GET /api/v1/nodes/{id}/videos/{filename}/thumbnails", s.requireAuth(s.handleNodeVideoThumbnails))
	s.mux.HandleFunc("PUT /api/v1/nodes/{id}/videos/upload", s.requireAuth(s.handleUploadNodeVideo))
	s.mux.HandleFunc("POST /api/v1/nodes/{id}/videos/download", s.requireAuth(s.handleDownloadNodeVideo))
	s.mux.HandleFunc("POST /api/v1/nodes/{id}/videos/transfers/{tid}/cancel", s.requireAuth(s.handleCancelVideoTransfer))
	s.mux.HandleFunc("DELETE /api/v1/nodes/{id}/videos/{filename}", s.requireAuth(s.handleDeleteNodeVideo))

	// 推流任务管理。
	s.mux.HandleFunc("GET /api/v1/tasks", s.requireAuth(s.handleListTasks))
	s.mux.HandleFunc("POST /api/v1/tasks", s.requireAuth(s.handleCreateTask))
	s.mux.HandleFunc("GET /api/v1/tasks/{id}", s.requireAuth(s.handleGetTask))
	s.mux.HandleFunc("PUT /api/v1/tasks/{id}", s.requireAuth(s.handleUpdateTask))
	s.mux.HandleFunc("DELETE /api/v1/tasks/{id}", s.requireAuth(s.handleDeleteTask))
	s.mux.HandleFunc("GET /api/v1/tasks/{id}/stream-key", s.requireAuth(s.handleRevealStreamKey))
	s.mux.HandleFunc("POST /api/v1/tasks/{id}/start", s.requireAuth(s.handleStartTask))
	s.mux.HandleFunc("POST /api/v1/tasks/{id}/stop", s.requireAuth(s.handleStopTask))

	// 内嵌静态管理页（禁用浏览器缓存，防止重编后读到旧版页面与脚本）。
	sub, err := fs.Sub(webAssets, "web")
	if err == nil {
		fileServer := http.FileServer(http.FS(sub))
		s.mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
			w.Header().Set("Pragma", "no-cache")
			fileServer.ServeHTTP(w, r)
		}))
	}
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// 本地工具默认免密直接放行；如需恢复强制密码鉴权，取消下方注释并在 livehub/main.go 恢复 AuthManager 初始化。
		/*
			if s.auth != nil {
				if _, ok := s.auth.Validate(r); !ok {
					writeJSON(w, http.StatusUnauthorized, protocol.ErrorResponse{
						Error: "unauthorized: please login first",
						Code:  "UNAUTHORIZED",
					})
					return
				}
			}
		*/
		next(w, r)
	}
}

func (s *Server) loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		start := time.Now()
		rw := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rw, r)
		if strings.HasPrefix(r.URL.Path, "/api/") {
			s.logger.Debug("http api",
				"method", r.Method,
				"path", r.URL.Path,
				"status", rw.status,
				"cost", time.Since(start).Round(time.Millisecond),
			)
		}
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"version": protocol.HubVersion,
		})
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	tok, err := s.auth.Login(r.Context(), req.Password)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, protocol.ErrorResponse{Error: "管理口令错误", Code: "INVALID_CREDENTIALS"})
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    tok,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"token":   tok,
		"version": protocol.HubVersion,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if s.auth != nil {
		if tok, ok := s.auth.Validate(r); ok {
			s.auth.Logout(tok)
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleMe(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": true,
		"version":       protocol.HubVersion,
	})
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	ov, err := s.svc.Overview(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) handleListEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	events, err := s.svc.ListEvents(r.Context(), q.Get("entity_type"), q.Get("entity_id"), limit)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (s *Server) handleListNodes(w http.ResponseWriter, r *http.Request) {
	nodes, err := s.svc.ListNodes(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"nodes": nodes})
}

func (s *Server) handleCreateNode(w http.ResponseWriter, r *http.Request) {
	var in store.NodeInput
	if err := decodeJSON(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	node, err := s.svc.CreateNode(r.Context(), in)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, node)
}

func (s *Server) handleGetNode(w http.ResponseWriter, r *http.Request) {
	node, err := s.svc.GetNode(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, node)
}

func (s *Server) handleUpdateNode(w http.ResponseWriter, r *http.Request) {
	var in store.NodeInput
	if err := decodeJSON(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	node, err := s.svc.UpdateNode(r.Context(), r.PathValue("id"), in)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, node)
}

func (s *Server) handleDeleteNode(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.DeleteNode(r.Context(), r.PathValue("id")); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleTestNodeSSH(w http.ResponseWriter, r *http.Request) {
	out, err := s.svc.TestNodeSSH(r.Context(), r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uname": out})
}

func (s *Server) handleResetHostKey(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.ResetNodeHostKey(r.Context(), r.PathValue("id")); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDeployNode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ForceRestart bool `json:"force_restart"`
	}
	if r.ContentLength > 0 {
		_ = decodeJSON(r, &req)
	}
	if r.URL.Query().Get("force_restart") == "true" {
		req.ForceRestart = true
	}

	res, err := s.svc.DeployNode(r.Context(), r.PathValue("id"), req.ForceRestart)
	if err != nil {
		var cErr *service.ConflictError
		if errors.As(err, &cErr) {
			writeJSON(w, http.StatusConflict, protocol.ErrorResponse{
				Error:   cErr.Message,
				Code:    cErr.Code,
				Details: cErr.Details,
			})
			return
		}
		writeJSON(w, http.StatusBadGateway, protocol.ErrorResponse{
			Error:   err.Error(),
			Details: res,
		})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCheckNodeFile(w http.ResponseWriter, r *http.Request) {
	var req protocol.FileCheckRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	resp, err := s.svc.CheckNodeFile(r.Context(), r.PathValue("id"), req.Path)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGetDouyinSettings(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.svc.GetDouyinSettings(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) handleUpdateDouyinSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Cookie           string `json:"cookie"`
		ClearCookie      bool   `json:"clear_cookie"`
		CheckIntervalSec int    `json:"check_interval_sec"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	cfg, err := s.svc.UpdateDouyinSettings(r.Context(), req.Cookie, req.ClearCookie, req.CheckIntervalSec)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) handleProbeNodeDouyin(w http.ResponseWriter, r *http.Request) {
	var req protocol.DouyinProbeRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	resp, err := s.svc.ProbeDouyinOnNode(r.Context(), r.PathValue("id"), req)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleListNodeVideos(w http.ResponseWriter, r *http.Request) {
	resp, err := s.svc.ListNodeVideos(r.Context(), r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleNodeVideoThumbnails(w http.ResponseWriter, r *http.Request) {
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("refresh")))
	forceRefresh := q == "1" || q == "true"
	resp, err := s.svc.CaptureNodeVideoThumbnails(r.Context(), r.PathValue("id"), r.PathValue("filename"), forceRefresh)
	if err != nil {
		var vErr *service.ValidationError
		if errors.As(err, &vErr) {
			writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: vErr.Message})
			return
		}
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusBadGateway, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleUploadNodeVideo(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	q := r.URL.Query()
	filename := q.Get("filename")
	transferID := q.Get("transfer_id")

	tr, err := s.svc.UploadNodeVideo(r.Context(), r.PathValue("id"), transferID, filename, r.Body, r.ContentLength)
	if err != nil {
		var vErr *service.ValidationError
		if errors.As(err, &vErr) {
			writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: vErr.Message})
			return
		}
		writeJSON(w, http.StatusBadGateway, protocol.ErrorResponse{Error: err.Error(), Details: tr})
		return
	}
	writeJSON(w, http.StatusOK, tr)
}

func (s *Server) handleDownloadNodeVideo(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL      string `json:"url"`
		Filename string `json:"filename"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	tr, err := s.svc.StartNodeVideoDownload(r.Context(), r.PathValue("id"), req.URL, req.Filename)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, tr)
}

func (s *Server) handleCancelVideoTransfer(w http.ResponseWriter, r *http.Request) {
	canceled := s.svc.CancelVideoTransfer(r.PathValue("tid"))
	writeJSON(w, http.StatusOK, map[string]bool{"canceled": canceled})
}

func (s *Server) handleDeleteNodeVideo(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.DeleteNodeVideo(r.Context(), r.PathValue("id"), r.PathValue("filename")); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleListTasks(w http.ResponseWriter, r *http.Request) {
	tasks, err := s.svc.ListTasks(r.Context(), r.URL.Query().Get("node_id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}

func (s *Server) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	var in store.TaskInput
	if err := decodeJSON(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	res, err := s.svc.CreateTask(r.Context(), in)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handleGetTask(w http.ResponseWriter, r *http.Request) {
	t, err := s.svc.GetTask(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleUpdateTask(w http.ResponseWriter, r *http.Request) {
	var in store.TaskInput
	if err := decodeJSON(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	res, err := s.svc.UpdateTask(r.Context(), r.PathValue("id"), in)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDeleteTask(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("force") == "true"
	if err := s.svc.DeleteTask(r.Context(), r.PathValue("id"), force); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleStartTask(w http.ResponseWriter, r *http.Request) {
	t, err := s.svc.StartTask(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleStopTask(w http.ResponseWriter, r *http.Request) {
	t, err := s.svc.StopTask(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleRevealStreamKey(w http.ResponseWriter, r *http.Request) {
	key, err := s.svc.RevealTaskStreamKey(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"stream_key": key})
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 2<<20))
	if err := dec.Decode(dst); err != nil {
		return errors.New("invalid json payload: " + err.Error())
	}
	return nil
}

func writeError(w http.ResponseWriter, err error) {
	var cErr *service.ConflictError
	if errors.As(err, &cErr) {
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{
			Error:   cErr.Message,
			Code:    cErr.Code,
			Details: cErr.Details,
		})
		return
	}
	var vErr *service.ValidationError
	if errors.As(err, &vErr) {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{
			Error: vErr.Message,
			Code:  "VALIDATION_ERROR",
		})
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{
			Error: "resource not found",
			Code:  "NOT_FOUND",
		})
		return
	}
	writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{
		Error: err.Error(),
		Code:  "INTERNAL_ERROR",
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
