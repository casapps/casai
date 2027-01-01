package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestChangedFingerprintPathsReportsAddedChangedAndRemovedPaths(t *testing.T) {
	previous := map[string][32]byte{"removed.yml": {1}, "changed.yml": {2}, "stable.yml": {3}}
	current := map[string][32]byte{"added.yml": {4}, "changed.yml": {5}, "stable.yml": {3}}
	want := []string{"added.yml", "changed.yml", "removed.yml"}
	if got := changedFingerprintPaths(previous, current); !reflect.DeepEqual(got, want) {
		t.Fatalf("changedFingerprintPaths() = %v, want %v", got, want)
	}
}

func TestConfigurationFingerprintDetectsPermissionOnlyChanges(t *testing.T) {
	configDir := t.TempDir()
	basePath := filepath.Join(configDir, "server.yml")
	writeConfigFile(t, basePath, "server:\n  port: 64000\n")
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	previous, err := configurationFingerprint(configDir, filepath.Join(t.TempDir(), "assets"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(basePath, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dropInDir, 0o500); err != nil {
		t.Fatal(err)
	}
	current, err := configurationFingerprint(configDir, filepath.Join(t.TempDir(), "assets"))
	if err != nil {
		t.Fatal(err)
	}
	changed := changedFingerprintPaths(previous, current)
	for _, filePath := range []string{basePath, dropInDir} {
		if !containsConfigPath(changed, filePath) {
			t.Errorf("permission-only change to %q was not detected: %v", filePath, changed)
		}
	}
}

func TestConfigurationFingerprintDetectsChangesThroughConfigLinks(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	linkedRoot := filepath.Join(t.TempDir(), "server.d")
	if err := os.Mkdir(linkedRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	linkedDropIn := filepath.Join(linkedRoot, "20-linked.yml")
	writeConfigFile(t, linkedDropIn, "server:\n  port: 64001\n")
	linkedDropInAlias := filepath.Join(linkedRoot, "30-alias.yml")
	if err := os.Symlink(linkedDropIn, linkedDropInAlias); err != nil {
		t.Skipf("file symlinks are unavailable: %v", err)
	}
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Symlink(linkedRoot, dropInDir); err != nil {
		t.Skipf("directory symlinks are unavailable: %v", err)
	}
	linkedAssets := filepath.Join(t.TempDir(), "assets")
	if err := os.Mkdir(linkedAssets, 0o700); err != nil {
		t.Fatal(err)
	}
	assetsDir := filepath.Join(dataDir, "assets")
	if err := os.Symlink(linkedAssets, assetsDir); err != nil {
		t.Skipf("asset-directory symlinks are unavailable: %v", err)
	}
	linkedAsset := filepath.Join(linkedAssets, "site.json")
	writeConfigFile(t, linkedAsset, "{}\n")
	previous, err := configurationFingerprint(configDir, assetsDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := replaceWatchedConfig(linkedDropIn, "server:\n  port: 64002\n"); err != nil {
		t.Fatal(err)
	}
	if err := replaceWatchedConfig(linkedAsset, "{\"updated\":true}\n"); err != nil {
		t.Fatal(err)
	}
	current, err := configurationFingerprint(configDir, assetsDir)
	if err != nil {
		t.Fatal(err)
	}
	changed := changedFingerprintPaths(previous, current)
	for _, path := range []string{linkedDropIn, linkedDropInAlias, linkedAsset} {
		if !containsConfigPath(changed, path) {
			t.Errorf("change through symlinked path %q was not detected: %v", path, changed)
		}
	}
}

func containsConfigPath(paths []string, target string) bool {
	for _, filePath := range paths {
		if filePath == target {
			return true
		}
	}
	return false
}

func TestWatchFilesRejectsBadEditThenReappliesOverlays(t *testing.T) {
	configDir := t.TempDir()
	base := filepath.Join(configDir, "server.yml")
	writeConfigFile(t, base, "server:\n  port: 64000\n")
	type result struct {
		event ReloadEvent
		err   error
	}
	results := make(chan result, 2)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- WatchFiles(ctx, configDir, t.TempDir(), map[string]any{
			"server": map[string]any{"port": 64000},
		}, nil, map[string]any{"server": map[string]any{"port": 64001}}, map[string]any{"server": map[string]any{"port": 64002}}, 5*time.Millisecond, func(string) {}, func(event ReloadEvent, err error) {
			results <- result{event: event, err: err}
		})
	}()
	time.Sleep(20 * time.Millisecond)
	if err := replaceWatchedConfig(base, "server: [broken\n"); err != nil {
		t.Fatal(err)
	}
	first := <-results
	if first.err == nil {
		t.Fatal("watcher accepted malformed configuration")
	}
	if first.event.Values != nil || first.event.Sources != nil {
		t.Fatalf("rejected reload exposed a partial snapshot: %#v", first.event)
	}
	if err := replaceWatchedConfig(base, "server:\n  port: 64010\n"); err != nil {
		t.Fatal(err)
	}
	second := <-results
	if second.err != nil {
		t.Fatalf("watcher rejected corrected configuration: %v", second.err)
	}
	if got := second.event.Values["server"].(map[string]any)["port"]; got != 64002 {
		t.Fatalf("reload port = %#v, want reapplied flag override", got)
	}
	if got := second.event.Sources["server.port"].Kind; got != "flag" {
		t.Fatalf("reload source = %q, want flag", got)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("watcher returned %v after cancellation", err)
	}
}

func TestWatchFilesDoesNotMoveCredentialsUntilNextStart(t *testing.T) {
	configDir := t.TempDir()
	base := filepath.Join(configDir, "server.yml")
	writeConfigFile(t, base, "provider:\n  model: test-model\n  api_key: ''\n")
	resultChannel := make(chan struct {
		event ReloadEvent
		err   error
	}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- WatchFiles(ctx, configDir, t.TempDir(), map[string]any{
			"provider": map[string]any{"model": "", "api_key": ""},
		}, ExplicitEmptyKeys(), nil, nil, 5*time.Millisecond, func(string) {}, func(event ReloadEvent, err error) {
			if err == nil {
				resultChannel <- struct {
					event ReloadEvent
					err   error
				}{event: event, err: err}
			}
		})
	}()
	time.Sleep(20 * time.Millisecond)
	if err := replaceWatchedConfig(base, "provider:\n  model: test-model\n  api_key: watched-secret\n"); err != nil {
		t.Fatal(err)
	}
	result := <-resultChannel
	if result.err != nil {
		t.Fatal(result.err)
	}
	if got := result.event.Values["provider"].(map[string]any)["api_key"]; got != "watched-secret" {
		t.Fatalf("reloaded provider credential = %#v", got)
	}
	contents, err := os.ReadFile(base)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), "api_key: watched-secret") {
		t.Fatalf("hot reload moved credential out of its source file: %s", contents)
	}
	if _, err := os.Lstat(filepath.Join(configDir, "secrets.yml")); !os.IsNotExist(err) {
		t.Fatalf("hot reload created secrets.yml: %v", err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("watcher returned %v after cancellation", err)
	}
}

func replaceWatchedConfig(path, contents string) (resultErr error) {
	file, err := os.CreateTemp(filepath.Dir(path), ".server-watch-*.tmp")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer func() {
		if err := os.Remove(temporary); err != nil && !errors.Is(err, os.ErrNotExist) {
			resultErr = errors.Join(resultErr, err)
		}
	}()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.WriteString(contents); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}
