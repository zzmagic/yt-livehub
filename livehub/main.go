package main

import (
	"context"
	"errors"
	// "fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"yt-livehub/livehub/api"
	"yt-livehub/livehub/service"
	hubssh "yt-livehub/livehub/ssh"
	"yt-livehub/livehub/store"
	"yt-livehub/protocol"
)

func main() {
	cfg := loadConfig()
	logger := protocol.NewLogger(os.Stdout, cfg.LogLevel)
	slog.SetDefault(logger)

	masterKeyPath := filepath.Join(cfg.DataDir, "master.key")
	masterKey, keyCreated, err := store.LoadOrCreateMasterKey(cfg.MasterKey, masterKeyPath)
	if err != nil {
		logger.Error("load master key failed", "error", err)
		os.Exit(1)
	}
	if keyCreated {
		logger.Warn("generated new master encryption key; back it up securely or encrypted secrets cannot be recovered",
			"path", masterKeyPath)
	}

	cipher, err := store.NewCipher(masterKey)
	if err != nil {
		logger.Error("init cipher failed", "error", err)
		os.Exit(1)
	}

	dbPath := filepath.Join(cfg.DataDir, "livehub.db")
	st, err := store.Open(dbPath, cipher)
	if err != nil {
		logger.Error("open sqlite database failed", "path", dbPath, "error", err)
		os.Exit(1)
	}
	defer st.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 本地使用免密登录：已注释管理口令初始化与打印逻辑，如需公网部署可取消下方注释并恢复 api.Server.requireAuth。
	var authMgr *api.AuthManager
	/*
		authMgr, generatedPW, err := api.NewAuthManager(ctx, st, cfg.AdminPassword)
		if err != nil {
			logger.Error("init auth manager failed", "error", err)
			os.Exit(1)
		}
		if generatedPW != "" {
			fmt.Println("============================================================")
			fmt.Println("  yt-livehub 首次启动已生成管理员登录口令（仅本次显示）：")
			fmt.Printf("  Admin Password: %s\n", generatedPW)
			fmt.Println("  也可通过环境变量 LIVEHUB_ADMIN_PASSWORD 重置。")
			fmt.Println("============================================================")
		}
	*/

	binaries := hubssh.NewBinaryStore(cfg.AgentBinDir)
	if missing := binaries.CheckReady(); len(missing) > 0 {
		logger.Warn("deployment binaries missing; VPS deploy will fail until files are placed",
			"agent_bin_dir", binaries.Dir(),
			"missing", missing)
	} else {
		logger.Debug("deployment binaries ready", "agent_bin_dir", binaries.Dir())
	}

	sshPool := hubssh.NewPool(logger, func(cbCtx context.Context, nodeID, fp string) error {
		return st.UpdateNodeHostKey(cbCtx, nodeID, fp)
	})
	defer sshPool.Close()

	agentClient := hubssh.NewAgentClient(sshPool)
	deployer := hubssh.NewDeployer(sshPool, agentClient, binaries, cfg.FFmpegDownloadURL, logger)
	svc := service.New(st, sshPool, agentClient, deployer, binaries, cfg.PollInterval, logger)
	svc.SetThumbCacheDir(filepath.Join(cfg.DataDir, "thumbs"))
	svc.RecoverStuckDeploys(ctx)

	// 启动后台 5 秒双向状态巡检器。
	go svc.StartPoller(ctx)

	httpHandler := api.New(svc, authMgr, logger).Handler()
	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           httpHandler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	accessURL := formatAccessURL(cfg.ListenAddr)
	if host, _, err := net.SplitHostPort(cfg.ListenAddr); err == nil && (host == "" || host == "0.0.0.0" || host == "::") {
		logger.Warn("livehub is listening on all interfaces; place it behind an HTTPS reverse proxy in production", "addr", cfg.ListenAddr)
	}

	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		logger.Error("listen failed", "addr", cfg.ListenAddr, "error", err)
		os.Exit(1)
	}

	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server error", "error", err)
			os.Exit(1)
		}
	}()

	restoreTTY, hotkeyEnabled := startOpenShortcut(ctx, accessURL, logger)
	defer restoreTTY()
	printStartupBanner(accessURL, protocol.HubVersion, hotkeyEnabled)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	sig := <-sigCh
	restoreTTY()
	logger.Info("shutting down livehub", "signal", sig.String())

	cancel()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	logger.Info("livehub stopped cleanly")
}

func formatAccessURL(listenAddr string) string {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return "http://" + listenAddr
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}
