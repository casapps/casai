package app

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/casapps/casai/src/config"
)

func TestRunDispatchesConfiguredClientSurface(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	ready := make(chan struct{})
	if err := RegisterSurface("cli", func(ctx context.Context, request SurfaceRequest) error {
		if len(request.Args) != 1 || request.Args[0] != "help" {
			return errors.New("surface received unexpected arguments")
		}
		webServer := &http.Server{Handler: http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			writer.WriteHeader(http.StatusNoContent)
		})}
		go func() {
			close(ready)
			_ = webServer.Serve(listener)
		}()
		<-ctx.Done()
		shutdownContext, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		return webServer.Shutdown(shutdownContext)
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan error, 1)
	go func() {
		finished <- Run(ctx, config.ServerConfig{Args: []string{"help"}, Version: "test"})
	}()
	<-ready
	client := &http.Client{Timeout: time.Second}
	response, err := client.Get("http://" + listener.Addr().String())
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		cancel()
		t.Fatalf("local listener returned status %d", response.StatusCode)
	}
	cancel()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not shut down after context cancellation")
	}
}

func TestRunRejectsCanceledContextAndInvalidSurfaceRegistration(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Run(ctx, config.ServerConfig{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run(canceled) error = %v", err)
	}
	if err := RegisterSurface("unknown", func(context.Context, SurfaceRequest) error { return nil }); err == nil {
		t.Fatal("unknown surface registration succeeded")
	}
	if err := RegisterSurface("gui", nil); err == nil {
		t.Fatal("nil surface registration succeeded")
	}
	if err := RegisterSurface("cli", func(context.Context, SurfaceRequest) error { return nil }); err == nil {
		t.Fatal("duplicate surface registration succeeded")
	}
}

func TestHasClientCommandClassifiesFlagsAndCommands(t *testing.T) {
	for _, test := range []struct {
		args []string
		want bool
	}{
		{args: []string{"--color", "off", "--format", "table", "--lang", "en"}},
		{args: []string{"projects", "list"}, want: true},
		{args: []string{"--format"}, want: true},
		{args: []string{"--unsupported"}, want: true},
	} {
		if got := hasClientCommand(test.args); got != test.want {
			t.Errorf("hasClientCommand(%v) = %v, want %v", test.args, got, test.want)
		}
	}
}

func TestRunRoutesServerMaintenanceAndServiceHelp(t *testing.T) {
	for _, args := range [][]string{
		{"--server", "--help"},
		{"--maintenance", "--help"},
		{"--service", "--help"},
	} {
		if err := Run(context.Background(), config.ServerConfig{Args: args}); err != nil {
			t.Errorf("Run(%v) error = %v", args, err)
		}
	}
}

func TestRunReportsClientConfigurationPathFailure(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(configPath, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Run(context.Background(), config.ServerConfig{CLIPaths: config.CLIPaths{
		ConfigDir:  configPath,
		ConfigFile: filepath.Join(configPath, "cli.yml"),
	}})
	if err == nil || !strings.Contains(err.Error(), "load CLI preferences") {
		t.Fatalf("Run() error = %v, want CLI configuration path error", err)
	}
}

func TestExitErrorAndUnavailableBroker(t *testing.T) {
	exit := ExitError{Code: 69, Err: errors.New("unavailable")}
	if ExitCode(exit) != 69 || exit.Unwrap().Error() != "unavailable" {
		t.Fatalf("exit error = %+v, status %d", exit, ExitCode(exit))
	}
	if ExitCode(errors.New("failure")) != 1 {
		t.Fatal("generic failure did not use exit status 1")
	}
	if _, err := startLocalInstanceBroker(context.Background(), config.CLIPaths{}, nil, nil); err == nil {
		t.Fatal("nil instance manager was accepted")
	}
}

func TestRunServerStatusFollowsHealthResult(t *testing.T) {
	tests := []struct {
		name       string
		result     string
		wantError  string
		wantStatus int
	}{
		{name: "healthy", result: `{"status":"healthy"}`, wantStatus: 0},
		{name: "degraded", result: `{"status":"degraded"}`, wantError: "server health is degraded", wantStatus: 1},
		{name: "missing health state", result: `{}`, wantError: "server status did not answer: server status is unavailable", wantStatus: 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dialer := &instanceTestDialer{response: `{"jsonrpc":"2.0","id":"1","result":` + test.result + `}`}
			instances := &LocalInstances{BrokerPath: "/broker", Dialer: dialer}
			err := runServerStatusWithInstances(context.Background(), config.ServerConfig{}, instances)
			if test.wantStatus == 0 {
				if err != nil {
					t.Fatalf("healthy status returned error: %v", err)
				}
			} else if got := ExitCode(err); got != test.wantStatus {
				t.Fatalf("status exit code = %d, want %d (error %v)", got, test.wantStatus, err)
			}
			if test.wantError != "" && (err == nil || err.Error() != test.wantError) {
				t.Fatalf("status error = %v, want %q", err, test.wantError)
			}
			if !strings.Contains(dialer.connection.request.String(), `"method":"server.status"`) {
				t.Fatal("status did not use the local server.status broker method")
			}
		})
	}
}
