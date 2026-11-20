package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/dailylog"
	"device-gateway/internal/httpapi"
	"device-gateway/internal/observability"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "device-gateway: load config: %v\n", err)
		os.Exit(1)
	}
	logger, logFile, err := newLogger(cfg, os.Stdout, filepath.Join("logs", "device-gateway.jsonl"))
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "device-gateway: initialize logger: %v\n", err)
		os.Exit(1)
	}
	if logFile != nil {
		defer logFile.Close()
	}
	defer func() { _ = logger.Sync() }()
	// The HTTP server uses the existing Zap logger. The Agent bridge is a gRPC
	// client and uses slog, so send both through the same rotating sink.
	slog.SetDefault(slog.New(slog.NewJSONHandler(loggerOutput(os.Stdout, logFile, "DEVICE_GATEWAY"), nil)))
	server := httpapi.NewServer(cfg, logger)
	if err := server.StartupError(); err != nil {
		logger.Error("device_gateway.ls26_uplink.startup_rejected", map[string]any{"reason": err.Error()})
		_ = server.Close()
		os.Exit(1)
	}
	readinessTimeout := cfg.Phase6Gateway.RequestTimeout
	if readinessTimeout <= 0 {
		readinessTimeout = cfg.AgentRuntime.DialTimeout
	}
	readinessCtx, readinessCancel := context.WithTimeout(context.Background(), readinessTimeout)
	if err := server.ValidatePhase6CutoverReadiness(readinessCtx); err != nil {
		readinessCancel()
		logger.Error("device_gateway.phase6.cutover_not_ready", map[string]any{"error": err.Error()})
		_ = server.Close()
		os.Exit(1)
	}
	readinessCancel()
	defer func() { _ = server.Close() }()

	handler := server.Routes()
	httpServer := &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	type gatewayListener struct {
		server *http.Server
		scheme string
	}
	listeners := []gatewayListener{{server: httpServer, scheme: "http"}}
	if cfg.HTTPSAddr != "" {
		listeners = append(listeners, gatewayListener{
			server: &http.Server{
				Addr:              cfg.HTTPSAddr,
				Handler:           handler,
				ReadHeaderTimeout: 5 * time.Second,
			},
			scheme: "https",
		})
	}

	for _, listener := range listeners {
		listener := listener
		go func() {
			logger.Info("device_gateway.starting", map[string]any{
				"addr":            listener.server.Addr,
				"scheme":          listener.scheme,
				"environment":     cfg.Environment,
				"tenant_id":       cfg.Binding.TenantID,
				"product_id":      cfg.Binding.ProductID,
				"device_id":       cfg.Binding.DeviceID,
				"robot_device_id": cfg.Binding.RobotDeviceID,
			})
			var listenErr error
			if listener.scheme == "https" {
				listenErr = listener.server.ListenAndServeTLS(cfg.HTTPSCertificateFile, cfg.HTTPSPrivateKeyFile)
			} else {
				listenErr = listener.server.ListenAndServe()
			}
			if listenErr != nil && !errors.Is(listenErr, http.ErrServerClosed) {
				logger.Error("device_gateway.listen_failed", map[string]any{"error": listenErr.Error(), "scheme": listener.scheme, "addr": listener.server.Addr})
				os.Exit(1)
			}
		}()
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type listenerShutdownResult struct {
		listener gatewayListener
		err      error
	}
	listenerShutdownDone := make(chan listenerShutdownResult, len(listeners))
	for _, listener := range listeners {
		listener := listener
		go func() {
			listenerShutdownDone <- listenerShutdownResult{
				listener: listener,
				err:      listener.server.Shutdown(ctx),
			}
		}()
	}
	sessionShutdownErr := server.Shutdown(ctx)
	var listenerShutdownErr error
	for range listeners {
		result := <-listenerShutdownDone
		if result.err != nil {
			logger.Error("device_gateway.shutdown_failed", map[string]any{
				"error":  result.err.Error(),
				"scheme": result.listener.scheme,
				"addr":   result.listener.server.Addr,
			})
			listenerShutdownErr = errors.Join(listenerShutdownErr, result.err)
		}
	}
	if sessionShutdownErr != nil {
		logger.Error("device_gateway.session_shutdown_failed", map[string]any{"error": sessionShutdownErr.Error()})
	}
	if listenerShutdownErr != nil || sessionShutdownErr != nil {
		return
	}
	logger.Info("device_gateway.stopped", nil)
}

func newLogger(cfg config.Config, stdout io.Writer, devLogPath string) (*observability.Logger, io.WriteCloser, error) {
	if cfg.Environment != config.EnvironmentDev {
		return observability.New(stdout, cfg.LogLevel), nil, nil
	}
	path := dailylog.ResolvePath("DEVICE_GATEWAY_LOG_FILE", devLogPath, true)
	if path == "" {
		return observability.New(stdout, cfg.LogLevel), nil, nil
	}
	logFile, err := dailylog.OpenFromEnv(path, "DEVICE_GATEWAY")
	if err != nil {
		return nil, nil, err
	}
	return observability.New(loggerOutput(stdout, logFile, "DEVICE_GATEWAY"), cfg.LogLevel), logFile, nil
}

func loggerOutput(stdout io.Writer, logFile io.Writer, environmentPrefix string) io.Writer {
	if logFile == nil {
		return stdout
	}
	if dailylog.MirrorStderr(environmentPrefix) {
		return io.MultiWriter(stdout, logFile)
	}
	return logFile
}
