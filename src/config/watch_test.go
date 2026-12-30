package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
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
