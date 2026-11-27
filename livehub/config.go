package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config 保存 livehub 控制端运行配置（全部通过环境变量覆盖，零配置文件心智负担）。
type Config struct {
	ListenAddr        string
	DataDir           string
	MasterKey         string
	AdminPassword     string
	AgentBinDir       string
	FFmpegDownloadURL string
	PollInterval      time.Duration
	LogLevel          slog.Level
}

func loadConfig() Config {
	cfg := Config{
		ListenAddr:        envOr("LIVEHUB_LISTEN_ADDR", "127.0.0.1:8080"),
		DataDir:           envOr("LIVEHUB_DATA_DIR", "./data"),
		MasterKey:         strings.TrimSpace(os.Getenv("LIVEHUB_MASTER_KEY")),
		AdminPassword:     strings.TrimSpace(os.Getenv("LIVEHUB_ADMIN_PASSWORD")),
		AgentBinDir:       envOr("LIVEHUB_AGENT_BIN_DIR", filepath.Join("stream-agent", "bin")),
		FFmpegDownloadURL: strings.TrimSpace(os.Getenv("LIVEHUB_FFMPEG_DOWNLOAD_URL")),
		PollInterval:      5 * time.Second,
		LogLevel:          parseLogLevel(os.Getenv("LIVEHUB_LOG_LEVEL")),
	}
	if sec, err := strconv.Atoi(strings.TrimSpace(os.Getenv("LIVEHUB_POLL_INTERVAL_SEC"))); err == nil && sec >= 2 {
		cfg.PollInterval = time.Duration(sec) * time.Second
	}
	return cfg
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func parseLogLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
