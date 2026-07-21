package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/colin/telemetry-scale/internal/meter"
	"github.com/colin/telemetry-scale/internal/server"
)

func main() {
	var configPath string
	flag.StringVar(&configPath, "config", "", "Path to YAML config")
	flag.Parse()

	cfg, err := meter.LoadConfig(configPath)
	if err != nil {
		slog.Error("load config", "err", err)
		os.Exit(1)
	}

	m := meter.New(cfg)
	s := server.NewWithLimits(m, cfg.MaxBodyBytes)
	httpServer := &http.Server{
		Addr:              cfg.Listen,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	grpcServer := s.GRPCServer()

	errs := make(chan error, 1)
	go func() {
		slog.Info("telemetry-scale HTTP receiver listening", "addr", cfg.Listen)
		errs <- httpServer.ListenAndServe()
	}()
	go func() {
		slog.Info("telemetry-scale OTLP gRPC receiver listening", "addr", cfg.GRPCListen)
		errs <- server.ListenAndServeGRPC(cfg.GRPCListen, grpcServer)
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	select {
	case sig := <-stop:
		slog.Info("shutting down", "signal", sig.String())
	case err := <-errs:
		if err != nil && err != http.ErrServerClosed {
			fmt.Fprintf(os.Stderr, "server failed: %v\n", err)
			os.Exit(1)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx, httpServer); err != nil {
		slog.Error("shutdown", "err", err)
		os.Exit(1)
	}
	grpcServer.GracefulStop()
}
