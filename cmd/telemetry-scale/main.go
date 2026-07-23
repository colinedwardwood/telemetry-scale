package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/colin/telemetry-scale/internal/meter"
	"github.com/colin/telemetry-scale/internal/server"
	"github.com/colin/telemetry-scale/internal/ui"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "report":
			os.Exit(runReport(os.Args[2:]))
		case "serve":
			os.Exit(runServe(os.Args[2:]))
		case "help", "-h", "--help":
			printUsage()
			return
		}
	}
	os.Exit(runServe(os.Args[1:]))
}

func printUsage() {
	fmt.Fprintf(os.Stderr, `Usage:
  telemetry-scale [-config path]          Start the receiver (default)
  telemetry-scale serve [-config path]    Start the receiver
  telemetry-scale report --url URL [--out file]

`)
}

func runServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	var configPath string
	fs.StringVar(&configPath, "config", "", "Path to YAML config")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cfg, err := meter.LoadConfig(configPath)
	if err != nil {
		slog.Error("load config", "err", err)
		return 1
	}
	slog.Info("config loaded",
		"listen", cfg.Listen,
		"grpc_listen", cfg.GRPCListen,
		"ui_listen", cfg.UIListen,
		"enable_ha_dedup", cfg.EnableHADedup,
		"active_series_window", cfg.ActiveSeriesWindow.String(),
		"purge_interval", cfg.PurgeInterval.String(),
		"max_body_bytes", cfg.MaxBodyBytes,
		"facet_enabled", cfg.Facet.Enabled,
		"facet_label", cfg.Facet.Label,
		"facet_top_n", cfg.Facet.TopN,
		"buckets", cfg.BucketNames(),
		"checkpoint_enabled", cfg.Checkpoint.Enabled,
		"checkpoint_interval", cfg.Checkpoint.Interval.String(),
		"checkpoint_path", cfg.Checkpoint.Path,
	)

	m, err := meter.New(cfg)
	if err != nil {
		slog.Error("invalid config", "err", err)
		return 1
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go m.RunPurge(ctx)

	s := server.NewWithLimits(m, cfg.MaxBodyBytes)
	httpServer := &http.Server{
		Addr:              cfg.Listen,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	grpcServer := s.GRPCServer()

	var uiServer *http.Server
	if cfg.UIListen != "" {
		uiServer = &http.Server{
			Addr:              cfg.UIListen,
			Handler:           ui.New(m).Handler(),
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       60 * time.Second,
		}
	}

	if cfg.Checkpoint.Enabled {
		interval := cfg.Checkpoint.Interval
		if interval <= 0 {
			interval = 5 * time.Minute
		}
		go runCheckpoints(ctx, m, cfg.Checkpoint.Path, interval)
	}

	errs := make(chan error, 3)
	go func() {
		slog.Info("telemetry-scale HTTP receiver listening", "addr", cfg.Listen)
		errs <- httpServer.ListenAndServe()
	}()
	go func() {
		slog.Info("telemetry-scale OTLP gRPC receiver listening", "addr", cfg.GRPCListen)
		errs <- server.ListenAndServeGRPC(cfg.GRPCListen, grpcServer)
	}()
	if uiServer != nil {
		go func() {
			slog.Info("telemetry-scale UI listening", "addr", cfg.UIListen)
			errs <- uiServer.ListenAndServe()
		}()
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	select {
	case sig := <-stop:
		slog.Info("shutting down", "signal", sig.String())
	case err := <-errs:
		if err != nil && err != http.ErrServerClosed {
			fmt.Fprintf(os.Stderr, "server failed: %v\n", err)
			return 1
		}
	}

	cancel()
	if cfg.Checkpoint.Enabled {
		if err := meter.WriteReportFile(cfg.Checkpoint.Path, m.Snapshot()); err != nil {
			slog.Error("final checkpoint", "err", err)
		} else {
			slog.Info("final checkpoint written", "path", cfg.Checkpoint.Path)
		}
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := server.Shutdown(shutdownCtx, httpServer); err != nil {
		slog.Error("shutdown", "err", err)
		return 1
	}
	if uiServer != nil {
		if err := uiServer.Shutdown(shutdownCtx); err != nil {
			slog.Error("ui shutdown", "err", err)
		}
	}
	grpcServer.GracefulStop()
	return 0
}

func runCheckpoints(ctx context.Context, m *meter.Meter, path string, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := meter.WriteReportFile(path, m.Snapshot()); err != nil {
				slog.Error("checkpoint", "path", path, "err", err)
				continue
			}
			slog.Info("checkpoint written", "path", path)
		}
	}
}

func runReport(args []string) int {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	var baseURL, outPath string
	fs.StringVar(&baseURL, "url", "http://127.0.0.1:4318", "Receiver base URL")
	fs.StringVar(&outPath, "out", "", "Optional output file (default: stdout)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	body, err := fetchReport(baseURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "report: %v\n", err)
		return 1
	}

	if outPath == "" {
		_, _ = os.Stdout.Write(body)
		if len(body) == 0 || body[len(body)-1] != '\n' {
			fmt.Println()
		}
		return 0
	}
	if err := os.WriteFile(outPath, body, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "report: write %s: %v\n", outPath, err)
		return 1
	}
	return 0
}

func fetchReport(baseURL string) ([]byte, error) {
	u, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil {
		return nil, fmt.Errorf("invalid --url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("invalid --url: scheme must be http or https, got %q", u.Scheme)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("invalid --url: missing host")
	}
	u.Path = "/report"
	u.RawQuery = ""
	u.Fragment = ""

	client := &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return fmt.Errorf("stopped after 3 redirects")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("refusing redirect to non-http(s) URL")
			}
			return nil
		},
	}
	resp, err := client.Get(u.String())
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: status %d: %s", u.String(), resp.StatusCode, strings.TrimSpace(string(body)))
	}
	// Pretty-print if valid JSON; otherwise return raw.
	var pretty json.RawMessage
	if err := json.Unmarshal(body, &pretty); err == nil {
		return json.MarshalIndent(pretty, "", "  ")
	}
	return body, nil
}
