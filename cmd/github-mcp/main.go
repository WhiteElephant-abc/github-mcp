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
	"syscall"
	"time"

	"github.com/WhiteElephant-abc/github-mcp/internal/config"
	"github.com/WhiteElephant-abc/github-mcp/internal/github"
	"github.com/WhiteElephant-abc/github-mcp/internal/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// version can be overridden at build time via -ldflags "-X main.version=...".
var version = "dev"

func main() {
	var (
		configPath  string
		showVersion bool
	)
	flag.StringVar(&configPath, "config", "", "TOML 配置文件路径（必填）")
	flag.BoolVar(&showVersion, "version", false, "打印版本号并退出")
	flag.Parse()

	if showVersion {
		fmt.Printf("github-mcp %s\n", version)
		return
	}

	if configPath == "" {
		fmt.Fprintln(os.Stderr, "错误：必须通过 --config 指定 TOML 配置文件路径")
		flag.Usage()
		os.Exit(2)
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	cfg := config.Load(configPath, logger)
	if cfg.Token == "" {
		logger.Warn("GitHub token is empty; search_code requires authentication and unauthenticated rate limits are strict")
	}

	ghClient := github.NewClient(github.Options{
		Token:      cfg.Token,
		Timeout:    cfg.Timeout(),
		MaxRetries: cfg.MaxRetries,
		Logger:     logger,
	})

	mcpServer := tools.NewServer(ghClient, cfg.DownloadRoot, version, logger)
	mcpHandler := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server {
			return mcpServer
		},
		&mcp.StreamableHTTPOptions{
			Logger:                       logger,
			SessionTimeout:               30 * time.Minute,
			PropagateRequestCancellation: true,
		},
	)

	mux := http.NewServeMux()
	mux.Handle("/mcp", mcpHandler)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})

	httpServer := &http.Server{
		Addr:              cfg.ListenAddr(),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		logger.Info("starting github-mcp server",
			"version", version,
			"addr", cfg.ListenAddr(),
			"endpoint", fmt.Sprintf("http://%s/mcp", cfg.ListenAddr()),
			"download_root", cfg.DownloadRoot,
		)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			logger.Error("server exited with error", "error", err)
			os.Exit(1)
		}
	case <-ctx.Done():
		logger.Info("shutting down github-mcp server")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			logger.Error("graceful shutdown failed", "error", err)
			os.Exit(1)
		}
		logger.Info("server stopped cleanly")
	}
}
