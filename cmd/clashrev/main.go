// Command clashrev runs the local Clash subscription engine.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"clashrev/internal/config"
	"clashrev/internal/doctor"
	"clashrev/internal/dotenv"
	"clashrev/internal/server"
	"clashrev/internal/service"
	"clashrev/internal/store"
	"clashrev/web"
)

var version = "dev"

func main() {
	os.Exit(run())
}

func run() int {
	// Local runs (go run / IDE / ./bin/clashrev from the project root) pick up
	// .env automatically. Existing process environment variables always win,
	// and only CLASHREV_* keys are applied.
	envLoaded, err := dotenv.Load(".env", "CLASHREV_")
	if err != nil {
		fmt.Fprintln(os.Stderr, "读取 .env 失败:", err)
		return 1
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "配置错误:", err)
		return 1
	}

	// `doctor` is a one-shot, read-only report command. It must not start the
	// HTTP server or the background scheduler.
	if len(os.Args) > 1 && os.Args[1] == "doctor" {
		return doctor.Run(os.Args[2:], cfg, version, os.Stdout, os.Stderr)
	}

	showVersion := flag.Bool("version", false, "print version and exit")
	flag.StringVar(&cfg.Addr, "addr", cfg.Addr, "HTTP listen address")
	flag.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "data directory")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return 0
	}
	if err := cfg.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, "配置错误:", err)
		return 1
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)
	if cfg.AdminToken == "" && !isLoopback(cfg.Addr) {
		logger.Error("服务监听在非回环地址时必须设置 CLASHREV_ADMIN_TOKEN；已拒绝启动")
		return 1
	}
	if cfg.CoreEnabled && cfg.CoreAllowLAN && cfg.CoreAuth == "" {
		logger.Warn("内置代理已开放到局域网且未设置 CLASHREV_CORE_AUTH，任何局域网设备都可使用",
			"port", cfg.CoreMixedPort)
	}

	st, err := store.Open(cfg.DataDir)
	if err != nil {
		logger.Error("初始化数据目录失败", "error", err)
		return 1
	}
	svc, err := service.New(cfg, st, logger, version)
	if err != nil {
		logger.Error("加载本地状态失败", "error", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	svc.Start(ctx)
	defer svc.Close()

	httpServer := &http.Server{
		Addr:              cfg.Addr,
		Handler:           server.New(cfg, svc, logger, web.FS).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      150 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
	}

	listenErr := make(chan error, 1)
	go func() {
		listenErr <- httpServer.ListenAndServe()
	}()

	if envLoaded > 0 {
		logger.Info("已从 .env 加载本地配置", "count", envLoaded)
	}
	logger.Info("ClashRev 已启动",
		"version", version,
		"url", displayURL(cfg.Addr),
		"data_dir", cfg.DataDir,
		"admin_auth", cfg.AdminToken != "",
	)

	select {
	case <-ctx.Done():
	case err := <-listenErr:
		if !errors.Is(err, http.ErrServerClosed) {
			logger.Error("HTTP 服务异常退出", "error", err)
			return 1
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		logger.Error("优雅关闭失败", "error", err)
		return 1
	}
	logger.Info("ClashRev 已停止")
	return 0
}

func displayURL(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return "http://" + host + ":" + port
}

func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
