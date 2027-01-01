package support

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestNewLoggerReturnsUsableLogger(t *testing.T) {
	for _, debug := range []bool{false, true} {
		logger := NewLogger(debug)
		if logger == nil {
			t.Fatalf("NewLogger(%v) = nil, want a logger", debug)
		}
		// Exercise the handler to make sure it doesn't panic; output goes
		// to stderr and isn't asserted here (format depends on the test
		// runner's stderr being a TTY or not).
		logger.Info("test log line", "debug", debug)
	}
}

func TestNewServerLoggerWritesConfiguredFileFormat(t *testing.T) {
	var output bytes.Buffer
	logger := NewServerLogger(false, &output, "json")
	logger.Info("server started", "mode", "user")
	line := output.String()
	if !strings.Contains(line, `"msg":"server started"`) || !strings.Contains(line, `"mode":"user"`) {
		t.Fatalf("server log did not contain structured JSON: %s", line)
	}
}

func TestServerLoggerLevelVarAppliesRuntimeChanges(t *testing.T) {
	var output bytes.Buffer
	var level slog.LevelVar
	level.Set(slog.LevelInfo)
	logger := NewServerLoggerWithLevelVar(&level, &output, "json", nil, "", nil)
	logger.Debug("hidden")
	level.Set(slog.LevelDebug)
	logger.Debug("visible")
	if strings.Contains(output.String(), "hidden") || !strings.Contains(output.String(), "visible") {
		t.Fatalf("runtime log-level change output = %s", output.String())
	}
}

func TestServerLoggerWritesNginxErrorsToSeparateErrorFile(t *testing.T) {
	var serverLog bytes.Buffer
	var errorLog bytes.Buffer
	logger := NewServerLoggerWithErrors(false, &serverLog, "json", &errorLog, "nginx")
	logger.Info("server started")
	logger.Error("database failed", "error", "timeout")
	if strings.Contains(errorLog.String(), "server started") || !strings.Contains(errorLog.String(), "[error]") || !strings.Contains(errorLog.String(), "database failed: timeout") {
		t.Fatalf("unexpected nginx error log: %s", errorLog.String())
	}
}

func TestForwardingLoggerSendsStructuredRecordsAndKeepsLocalLogging(t *testing.T) {
	forwarded := make(chan string, 1)
	base := slog.New(slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelDebug}))
	logger := NewForwardingLogger(base, func(_ time.Time, line, level string, debug bool) {
		if level != "INFO" || debug {
			t.Errorf("forwarded level/debug = %q/%v", level, debug)
		}
		forwarded <- line
	})
	logger.InfoContext(context.Background(), "request completed", "status", 204)
	line := <-forwarded
	if !strings.Contains(line, `"msg":"request completed"`) || !strings.Contains(line, `"status":204`) {
		t.Fatalf("forwarded record is not structured JSON: %s", line)
	}
}

func TestForwardingLoggerRedactsSecretsBeforeLocalAndRemoteHandlers(t *testing.T) {
	var local bytes.Buffer
	var remote string
	base := slog.New(slog.NewJSONHandler(&local, nil))
	logger := NewForwardingLogger(base, func(_ time.Time, line, _ string, _ bool) { remote = line }, []string{"secret-value"})
	logger.Info("credential secret-value", "token", "secret-value")
	if strings.Contains(local.String(), "secret-value") {
		t.Fatalf("local log retained credential: %s", local.String())
	}
	if strings.Contains(remote, "secret-value") || !strings.Contains(remote, "xxxxx") {
		t.Fatalf("remote log was not sanitized: %s", remote)
	}
}
