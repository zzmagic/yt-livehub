package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"yt-livehub/protocol"
	"yt-livehub/stream-agent/ffmpeg"
	"yt-livehub/stream-agent/server"
	"yt-livehub/stream-agent/supervisor"
)

// Config 是 stream-agent 的 YAML 配置文件结构（/etc/yt-livehub/agent.yaml）。
type Config struct {
	ListenAddr      string `yaml:"listen_addr"`
	Token           string `yaml:"token"`
	FFmpegPath      string `yaml:"ffmpeg_path"`
	StallTimeoutSec int    `yaml:"stall_timeout_sec"`
	MaxFastFails    int    `yaml:"max_fast_fails"`
	LogLevel        string `yaml:"log_level"`
}

func main() {
	configPath := flag.String("config", "/etc/yt-livehub/agent.yaml", "path to agent yaml config")
	showVersion := flag.Bool("version", false, "print agent version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(protocol.AgentVersion)
		return
	}

	cfg, err := loadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config failed: %v\n", err)
		os.Exit(1)
	}

	logger := protocol.NewLogger(os.Stdout, parseLogLevel(cfg.LogLevel))
	slog.SetDefault(logger)

	ffPath := ffmpeg.ResolveBinary(cfg.FFmpegPath)
	ffVer, err := ffmpeg.CheckVersion(context.Background(), ffPath)
	if err != nil {
		logger.Warn("ffmpeg check failed on startup", "ffmpeg_path", ffPath, "error", err)
	} else {
		logger.Info("ffmpeg ready", "ffmpeg_path", ffPath, "version", ffVer)
	}

	opts := supervisor.Options{
		FFmpegPath:   ffPath,
		StallTimeout: time.Duration(cfg.StallTimeoutSec) * time.Second,
		MaxFastFails: cfg.MaxFastFails,
	}
	mgr := supervisor.NewManager(opts, logger)
	srv := server.New(cfg.Token, ffPath, mgr, logger)

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		logger.Info("stream-agent listening", "addr", cfg.ListenAddr, "version", protocol.AgentVersion)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server error", "error", err)
			os.Exit(1)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	sig := <-sigCh
	logger.Info("shutting down stream-agent", "signal", sig.String())

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	mgr.StopAll()
	logger.Info("stream-agent stopped cleanly")
}

func loadConfig(path string) (Config, error) {
	cfg := Config{
		ListenAddr:      "127.0.0.1:18080",
		StallTimeoutSec: 30,
		MaxFastFails:    5,
		LogLevel:        "info",
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return cfg, err
	}
	if strings.TrimSpace(cfg.ListenAddr) == "" {
		cfg.ListenAddr = "127.0.0.1:18080"
	}
	if strings.TrimSpace(cfg.Token) == "" {
		return cfg, errors.New("token must not be empty in config")
	}
	return cfg, nil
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
