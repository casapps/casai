package server

import (
	"bufio"
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/casapps/casai/src/server/service"
)

type commandServiceRunner struct {
	calls [][]string
}

func (runner *commandServiceRunner) Run(_ context.Context, command string, args ...string) ([]byte, error) {
	runner.calls = append(runner.calls, append([]string{command}, args...))
	return []byte("active\n"), nil
}

type commandServiceFS struct{}

type commandServiceInfo struct{}

func (commandServiceInfo) Name() string       { return "casai.service" }
func (commandServiceInfo) Size() int64        { return 1 }
func (commandServiceInfo) Mode() os.FileMode  { return 0644 }
func (commandServiceInfo) ModTime() time.Time { return time.Time{} }
func (commandServiceInfo) IsDir() bool        { return false }
func (commandServiceInfo) Sys() any           { return nil }

func (commandServiceFS) MkdirAll(string, os.FileMode) error          { return nil }
func (commandServiceFS) WriteFile(string, []byte, os.FileMode) error { return nil }
func (commandServiceFS) Remove(string) error                         { return nil }
func (commandServiceFS) RemoveAll(string) error                      { return nil }
func (commandServiceFS) Symlink(string, string) error                { return nil }
func (commandServiceFS) Stat(string) (os.FileInfo, error)            { return commandServiceInfo{}, nil }

func TestRunServiceActionDispatchesEveryManagerAction(t *testing.T) {
	for _, action := range []string{"install", "start", "stop", "restart", "reload", "disable", "status", "uninstall"} {
		t.Run(action, func(t *testing.T) {
			runner := &commandServiceRunner{}
			root := t.TempDir()
			manager := &service.Manager{
				Spec: service.Spec{
					ProjectName: "casai", AppName: "casai", InternalName: "casai", InternalOrg: "casapps",
					BinaryPath: "/usr/local/bin/casai", ConfigDir: filepath.Join(root, "config"),
					DataDir: filepath.Join(root, "data"), CacheDir: filepath.Join(root, "cache"),
					LogDir: filepath.Join(root, "log"), BackupDir: filepath.Join(root, "backup"),
				},
				Runner: runner, FS: commandServiceFS{}, Kind: service.Systemd,
			}
			output, err := os.CreateTemp(root, "service-output-")
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := output.Close(); err != nil {
					t.Errorf("close service output: %v", err)
				}
			}()
			input := bufio.NewReader(strings.NewReader("y\n"))
			if err := runServiceAction(serviceRequest{action: action}, manager, input, output); err != nil {
				t.Fatalf("runServiceAction(%s) error = %v", action, err)
			}
			if len(runner.calls) == 0 {
				t.Fatalf("runServiceAction(%s) did not call the service manager", action)
			}
		})
	}
	manager := &service.Manager{Runner: &commandServiceRunner{}, Kind: service.Systemd}
	if err := runServiceAction(serviceRequest{action: "unknown"}, manager, bufio.NewReader(strings.NewReader("")), os.Stdout); err == nil || ExitCode(err) != 2 {
		t.Fatalf("unknown service action error = %v, want usage error", err)
	}
}

func TestRunServiceHelpExitsBeforePreparingService(t *testing.T) {
	if err := RunService([]string{"--service", "--help"}); err != nil {
		t.Fatalf("RunService(--help) error = %v", err)
	}
}

func TestConfirmServiceUninstallRequiresExactYes(t *testing.T) {
	for _, test := range []struct {
		answer string
		want   bool
	}{{"y\n", true}, {"Y\n", true}, {"yes\n", false}, {"\n", false}} {
		reader, writer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		if got := confirmServiceUninstall(bufio.NewReader(strings.NewReader(test.answer)), writer); got != test.want {
			t.Errorf("confirmServiceUninstall(%q) = %t, want %t", test.answer, got, test.want)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(reader); err != nil {
			t.Fatal(err)
		}
		_ = reader.Close()
	}
}

func TestParseServiceRequest(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		want    serviceRequest
		wantErr bool
	}{
		{
			name: "system install preserves startup flags",
			args: []string{"--server", "system", "--service", "--install", "--config", "/etc/casapps/casai"},
			want: serviceRequest{action: "install", startup: []string{"--server", "system", "--config", "/etc/casapps/casai"}},
		},
		{
			name: "status action",
			args: []string{"--service", "status"},
			want: serviceRequest{action: "status"},
		},
		{
			name: "help",
			args: []string{"--service", "--help"},
			want: serviceRequest{help: true},
		},
		{
			name:    "missing service selector",
			args:    []string{"--install"},
			wantErr: true,
		},
		{
			name:    "missing action",
			args:    []string{"--service"},
			wantErr: true,
		},
		{
			name:    "multiple actions",
			args:    []string{"--service", "--install", "restart"},
			wantErr: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseServiceRequest(test.args)
			if (err != nil) != test.wantErr {
				t.Fatalf("parseServiceRequest() error = %v, wantErr %t", err, test.wantErr)
			}
			if err == nil && !reflect.DeepEqual(got, test.want) {
				t.Fatalf("parseServiceRequest() = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestServicePIDDirectory(t *testing.T) {
	if got := servicePIDDirectory("system"); got != "/var/run/casapps/casai" {
		t.Fatalf("system PID directory = %q", got)
	}
	if got := servicePIDDirectory("user"); got != "" {
		t.Fatalf("user PID directory = %q, want empty", got)
	}
}

func TestPrepareServiceSettingsCreatesPrivateConfigAndUsesOverrides(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	cacheDir := filepath.Join(root, "cache")
	logDir := filepath.Join(root, "log")
	backupDir := filepath.Join(root, "backup")
	t.Setenv("DATA_DIR", dataDir)
	t.Setenv("CACHE_DIR", cacheDir)
	t.Setenv("LOG_DIR", logDir)
	t.Setenv("BACKUP_DIR", backupDir)
	t.Setenv("PORT", "")
	t.Setenv("LISTEN", "")

	settings, err := prepareServiceSettings(startupOverrides{serverScope: "system", configDir: configDir})
	if err != nil {
		t.Fatalf("prepareServiceSettings() error = %v", err)
	}
	if settings.serverScope != "system" || settings.directories.Config != configDir {
		t.Fatalf("service scope/config = %q/%q", settings.serverScope, settings.directories.Config)
	}
	if settings.directories.Data != dataDir || settings.directories.Cache != cacheDir || settings.directories.Log != logDir || settings.directories.Backup != backupDir {
		t.Fatalf("service directories = %#v", settings.directories)
	}
}

func TestPrepareServiceSettingsRejectsAgentScope(t *testing.T) {
	_, err := prepareServiceSettings(startupOverrides{serverScope: "agent"})
	if err == nil || err.Error() != "agent service mode is unavailable for this project" {
		t.Fatalf("prepareServiceSettings(agent) error = %v", err)
	}
}
