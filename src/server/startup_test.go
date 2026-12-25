package server

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/casapps/casai/src/config"
)

func TestParsePorts(t *testing.T) {
	tests := []struct {
		value string
		want  []int
		bad   bool
	}{
		{value: "80", want: []int{80}},
		{value: "64000,443", want: []int{64000, 443}},
		{value: "0", bad: true},
		{value: "65536", bad: true},
		{value: "80,443,8443", bad: true},
		{value: "abc", bad: true},
	}
	for _, test := range tests {
		t.Run(test.value, func(t *testing.T) {
			got, err := parsePorts(test.value)
			if test.bad {
				if err == nil {
					t.Fatalf("parsePorts(%q) succeeded, want an error", test.value)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("parsePorts(%q) = %v, want %v", test.value, got, test.want)
			}
		})
	}
}

func TestResolveSettingsPrecedence(t *testing.T) {
	configDir := t.TempDir()
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "server:\n  address: 127.0.0.1\n  port: 64010\n")
	settings, err := resolveSettings(startupOverrides{
		configDir:  configDir,
		address:    "0.0.0.0",
		port:       "64020",
		addressSet: true,
		portSet:    true,
	}, "127.0.0.2", "64015", false)
	if err != nil {
		t.Fatal(err)
	}
	if settings.address != "0.0.0.0" {
		t.Fatalf("address = %q, want CLI override", settings.address)
	}
	if !reflect.DeepEqual(settings.ports, []int{64020}) {
		t.Fatalf("ports = %v, want CLI override", settings.ports)
	}
	if settings.persist {
		t.Fatal("CLI port override must not be persisted")
	}

	settings, err = resolveSettings(startupOverrides{configDir: configDir}, "127.0.0.2", "64015", false)
	if err != nil {
		t.Fatal(err)
	}
	if settings.address != "127.0.0.2" || !reflect.DeepEqual(settings.ports, []int{64015}) {
		t.Fatalf("environment settings = %#v, want LISTEN and PORT overrides", settings)
	}
	if settings.persist {
		t.Fatal("PORT override must not be persisted")
	}

	settings, err = resolveSettings(startupOverrides{configDir: configDir}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if settings.address != "127.0.0.1" || !reflect.DeepEqual(settings.ports, []int{64010}) {
		t.Fatalf("file settings = %#v, want server.yml values", settings)
	}
	if settings.persist {
		t.Fatal("configured port must not be persisted again")
	}
}

func TestResolveSettingsDefaultsAndInvalidEnvironment(t *testing.T) {
	configDir := t.TempDir()
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "server:\n  port: 64011\n")
	settings, err := resolveSettings(startupOverrides{configDir: configDir}, "not-an-ip", "0", false)
	if err != nil {
		t.Fatal(err)
	}
	if settings.address != "[::]" || !reflect.DeepEqual(settings.ports, []int{64011}) {
		t.Fatalf("settings = %#v, want lower file/default values after invalid environment", settings)
	}

	settings, err = resolveSettings(startupOverrides{configDir: t.TempDir()}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if settings.address != "[::]" || len(settings.ports) != 0 || !settings.persist {
		t.Fatalf("native defaults = %#v, want random port pending persistence", settings)
	}

	settings, err = resolveSettings(startupOverrides{configDir: t.TempDir()}, "", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if settings.address != "[::]" || !reflect.DeepEqual(settings.ports, []int{80}) || !settings.persist {
		t.Fatalf("container defaults = %#v, want persisted port 80", settings)
	}
}

func TestReadConfigSettingsAppliesOrderedDropIns(t *testing.T) {
	configDir := t.TempDir()
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "server:\n  address: 127.0.0.1\n  port: 64010\n")
	writeServerConfig(t, filepath.Join(dropInDir, "10-first.yml"), "server:\n  port: 64011\n")
	writeServerConfig(t, filepath.Join(dropInDir, "20-last.yaml"), "server:\n  address: 0.0.0.0\n  port: 64012\n")
	address, ports, set, err := readConfigSettings(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if address != "0.0.0.0" || !reflect.DeepEqual(ports, []int{64012}) || !set {
		t.Fatalf("settings = (%q, %v, %v), want final ordered drop-in", address, ports, set)
	}
}

func TestReadConfigSettingsMigratesLegacyBaseFile(t *testing.T) {
	configDir := t.TempDir()
	legacy := filepath.Join(configDir, "server.yaml")
	writeServerConfig(t, legacy, "server:\n  port: 64016\n")
	_, ports, set, err := readConfigSettings(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if !set || !reflect.DeepEqual(ports, []int{64016}) {
		t.Fatalf("ports = %v (set %t), want migrated server.yaml setting", ports, set)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy base file remains after startup load: %v", err)
	}
}

func TestReadConfigSettingsEnforcesPrivateFileAndDropInModes(t *testing.T) {
	configDir := t.TempDir()
	serverFile := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(serverFile, []byte("server:\n  port: 64012\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := readConfigSettings(configDir); err != nil {
		t.Fatal(err)
	}
	serverInfo, err := os.Stat(serverFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := serverInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("server.yml mode = %o, want 600", got)
	}
	dropInInfo, err := os.Stat(dropInDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dropInInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("server.d mode = %o, want 700", got)
	}
}

func TestOpenRandomListenerUses64xxxRange(t *testing.T) {
	listener, port, err := openRandomListener("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := listener.Close(); err != nil {
			t.Errorf("closing random listener: %v", err)
		}
	}()
	if port < 64000 || port > 64999 {
		t.Fatalf("random port = %d, outside 64000-64999", port)
	}
	if got := listener.Addr().(*net.TCPAddr).Port; got != port {
		t.Fatalf("listener port = %d, selected port = %d", got, port)
	}
}

func TestOpenListenersReportsOccupiedPort(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := occupied.Close(); err != nil {
			t.Errorf("closing occupied listener: %v", err)
		}
	}()
	port := occupied.Addr().(*net.TCPAddr).Port
	_, err = openListeners("127.0.0.1", []int{port})
	if err == nil || !strings.Contains(err.Error(), "listening on") {
		t.Fatalf("openListeners() error = %v, want a clear bind error", err)
	}
}

func TestListenerBindErrorExplainsPrivilegedPorts(t *testing.T) {
	err := listenerBindError("::", 80, syscall.EACCES)
	for _, expected := range []string{"requires elevated privileges", "explicit port >=1024", "service privileges"} {
		if !strings.Contains(err.Error(), expected) {
			t.Errorf("listenerBindError() = %q, missing %q", err, expected)
		}
	}
	ordinary := listenerBindError("::", 64000, syscall.EACCES)
	if strings.Contains(ordinary.Error(), "elevated privileges") {
		t.Fatalf("ordinary port error was described as a privileged-port failure: %v", ordinary)
	}
}

func TestParseStartupArgsRecognizesOverrides(t *testing.T) {
	got, err := parseStartupArgs([]string{"server", "--config", "/tmp/casai", "--address=127.0.0.1", "--port", "64001,443"})
	if err != nil {
		t.Fatal(err)
	}
	want := startupOverrides{
		configDir:  "/tmp/casai",
		address:    "127.0.0.1",
		port:       "64001,443",
		addressSet: true,
		portSet:    true,
	}
	if got != want {
		t.Fatalf("parseStartupArgs() = %#v, want %#v", got, want)
	}
}

func writeServerConfig(t *testing.T, filePath, contents string) {
	t.Helper()
	if err := os.WriteFile(filePath, []byte(contents), 0o600); err != nil {
		t.Fatalf("writing config %s: %v", filePath, err)
	}
}

func TestMalformedDropInLeavesEarlierServerPort(t *testing.T) {
	configDir := t.TempDir()
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "server:\n  port: 64010\n")
	writeServerConfig(t, filepath.Join(dropInDir, "10-bad.yml"), "server:\n  port: invalid\n")
	address, ports, set, err := readConfigSettings(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if address != "" || !reflect.DeepEqual(ports, []int{64010}) || !set {
		t.Fatalf("settings = (%q, %v, %v), want previous valid layer", address, ports, set)
	}
}

func TestInvalidAddressDoesNotDiscardValidPortFromSameLayer(t *testing.T) {
	configDir := t.TempDir()
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "server:\n  address: 8080\n  port: 64014\n")
	address, ports, set, err := readConfigSettings(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if address != "" || !set || !reflect.DeepEqual(ports, []int{64014}) {
		t.Fatalf("settings = (%q, %v, %v), want invalid address skipped and port retained", address, ports, set)
	}
}

func TestSaveSelectedPortPersistsAndCreatesPrivateConfig(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "new-config")
	if err := saveSelectedPort(configDir, 64015, config.ConfigSource{Kind: "default"}); err != nil {
		t.Fatal(err)
	}
	_, ports, set, err := readConfigSettings(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if !set || !reflect.DeepEqual(ports, []int{64015}) {
		t.Fatalf("persisted ports = %v (set=%v), want [64015]", ports, set)
	}
	info, err := os.Stat(filepath.Join(configDir, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("server.yml permissions = %o, want 600", info.Mode().Perm())
	}
}

func TestServerConfigPortCanBeString(t *testing.T) {
	configDir := t.TempDir()
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), fmt.Sprintf("server:\n  port: %q\n", "64013,443"))
	_, ports, set, err := readConfigSettings(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if !set || !reflect.DeepEqual(ports, []int{64013, 443}) {
		t.Fatalf("ports = %v (set=%v), want configured port pair", ports, set)
	}
}

func TestServerConfigEmptyPortSelectsAndPersistsRandomPort(t *testing.T) {
	configDir := t.TempDir()
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "server:\n  port: ''\n")
	settings, err := resolveSettings(startupOverrides{configDir: configDir}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(settings.ports) != 0 || !settings.persist {
		t.Fatalf("settings = %#v, want random port selection persisted", settings)
	}
}

func TestRandomPortPersistsToTheEffectiveDropIn(t *testing.T) {
	configDir := t.TempDir()
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dropInFile := filepath.Join(dropInDir, "10-listener.yml")
	writeServerConfig(t, dropInFile, "server:\n  # Select a random port on startup.\n  port: ''\n")
	settings, err := resolveSettings(startupOverrides{configDir: configDir}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !settings.persist || settings.portSource.Name != dropInFile {
		t.Fatalf("port settings = %#v, want persistence to the effective drop-in", settings)
	}
	if err := saveSelectedPort(configDir, 64017, settings.portSource); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(dropInFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), "port: 64017") || !strings.Contains(string(contents), "# Select a random port on startup.") {
		t.Fatalf("effective drop-in was not updated while preserving its comment: %s", contents)
	}
	if _, err := os.Stat(filepath.Join(configDir, "server.yml")); !os.IsNotExist(err) {
		t.Fatalf("random port was written to server.yml instead of its source: %v", err)
	}
}

func TestServerConfigRandomPortMarkerSelectsRandomPort(t *testing.T) {
	ports, err := parsePortValue("{random}")
	if err != nil || len(ports) != 0 {
		t.Fatalf("parsePortValue({random}) = %v, %v; want no fixed ports", ports, err)
	}
}

func TestConfigRequestsServerReadsTopLevelRuntimeMode(t *testing.T) {
	configDir := t.TempDir()
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "mode: development\n")
	requested, err := ConfigRequestsServer(configDir)
	if err != nil || requested {
		t.Fatalf("ConfigRequestsServer() = %v, %v; want false, nil", requested, err)
	}

	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeServerConfig(t, filepath.Join(dropInDir, "20-server.yml"), "mode: server\n")
	requested, err = ConfigRequestsServer(configDir)
	if err != nil || !requested {
		t.Fatalf("ConfigRequestsServer() = %v, %v; want true, nil", requested, err)
	}
	writeServerConfig(t, filepath.Join(dropInDir, "30-native.yml"), "mode: cli\n")
	requested, err = ConfigRequestsServer(configDir)
	if err != nil || requested {
		t.Fatalf("later runtime-mode drop-in = %v, %v; want false, nil", requested, err)
	}
}
