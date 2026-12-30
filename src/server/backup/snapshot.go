package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/casapps/casai/src/server/database"
	"gopkg.in/yaml.v3"
)

// SnapshotOptions selects the server-owned sources copied into a backup.
type SnapshotOptions struct {
	ConfigDir    string
	DataDir      string
	CacheDir     string
	DatabasePath string
	SourceDriver string
	Values       map[string]any
	Store        *database.Store
}

// CleanupSnapshotSources removes only a snapshot staging directory produced by
// SnapshotSources.
func CleanupSnapshotSources(files []FileSource) {
	if len(files) == 0 {
		return
	}
	directory := filepath.Dir(files[0].Path)
	if !strings.HasPrefix(filepath.Base(directory), "casai-backup-snapshot-") {
		return
	}
	_ = os.RemoveAll(directory)
}

// CleanStaleSnapshots removes only app-created snapshot staging directories.
func CleanStaleSnapshots(cacheDirectory string) ([]string, error) {
	root := filepath.Join(cacheDirectory, "tmp")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("create backup staging directory: %w", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var removed []string
	cutoff := time.Now().Add(-24 * time.Hour)
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "casai-backup-snapshot-") && !strings.HasPrefix(entry.Name(), "casai-restore-") {
			continue
		}
		path := filepath.Join(root, entry.Name())
		info, err := os.Lstat(path)
		if err != nil {
			return removed, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if info.ModTime().After(cutoff) {
			continue
		}
		if info.IsDir() {
			err = os.RemoveAll(path)
		} else if info.Mode().IsRegular() {
			err = os.Remove(path)
		} else {
			continue
		}
		if err != nil {
			return removed, fmt.Errorf("remove stale backup snapshot %s: %w", path, err)
		}
		removed = append(removed, path)
	}
	return removed, nil
}

// SnapshotSources copies selected files into cache/tmp and creates a SQLite
// snapshot there. The returned cleanup removes only files created by this run.
func SnapshotSources(ctx context.Context, options SnapshotOptions) ([]FileSource, func([]FileSource), error) {
	if options.ConfigDir == "" || options.DataDir == "" || options.CacheDir == "" || options.SourceDriver == "" || options.Store == nil {
		return nil, nil, errors.New("backup snapshot paths, source driver, and store are required")
	}
	stageDir := filepath.Join(options.CacheDir, "tmp")
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("create backup snapshot staging directory: %w", err)
	}
	if err := os.Chmod(stageDir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("secure backup snapshot staging directory: %w", err)
	}
	stage, err := os.MkdirTemp(stageDir, "casai-backup-snapshot-")
	if err != nil {
		return nil, nil, fmt.Errorf("create backup snapshot: %w", err)
	}
	if err := os.Chmod(stage, 0o700); err != nil {
		_ = os.RemoveAll(stage)
		return nil, nil, fmt.Errorf("secure backup snapshot: %w", err)
	}
	cleanup := func([]FileSource) { _ = os.RemoveAll(stage) }
	var sources []FileSource
	addFile := func(source, name string) error {
		info, err := os.Lstat(source)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("inspect backup source %s: %w", source, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("backup source is not a regular file: %s", source)
		}
		destination := filepath.Join(stage, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
			return err
		}
		if err := copyRegular(source, destination); err != nil {
			return backupSourceError(source, info, err)
		}
		if err := os.Chtimes(destination, info.ModTime(), info.ModTime()); err != nil {
			return fmt.Errorf("preserve backup source timestamp %s: %w", source, err)
		}
		sources = append(sources, FileSource{Path: destination, Name: filepath.ToSlash(name)})
		return nil
	}
	addTree := func(root, archiveRoot string, omitDatabase bool) error {
		info, err := os.Lstat(root)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("backup directory is not a real directory: %s", root)
		}
		return filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if path == root || entry.IsDir() {
				return nil
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return nil
			}
			if !entry.Type().IsRegular() {
				return nil
			}
			relative, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if omitDatabase && (filepath.Base(path) == "server.db" || strings.HasPrefix(filepath.Base(path), "server.db-")) {
				return nil
			}
			return addFile(path, filepath.ToSlash(filepath.Join(archiveRoot, relative)))
		})
	}
	serverConfig := filepath.Join(options.ConfigDir, "server.yml")
	if err := addFile(serverConfig, "server.yml"); err != nil {
		cleanup(nil)
		return nil, nil, err
	}
	if len(sources) == 0 {
		cleanup(nil)
		return nil, nil, fmt.Errorf("required backup source is missing: %s", serverConfig)
	}
	if err := addTree(filepath.Join(options.ConfigDir, "server.d"), "server.d", false); err != nil {
		cleanup(nil)
		return nil, nil, err
	}
	secretsPath := filepath.Join(options.ConfigDir, "secrets.yml")
	if info, err := os.Lstat(secretsPath); err == nil {
		if !info.Mode().IsRegular() {
			cleanup(nil)
			return nil, nil, errors.New("secrets.yml is not a regular file")
		}
		content, readErr := os.ReadFile(secretsPath)
		if readErr != nil {
			cleanup(nil)
			return nil, nil, fmt.Errorf("read backup source %s: %w", secretsPath, readErr)
		}
		var values map[string]any
		if err := yaml.Unmarshal(content, &values); err != nil {
			cleanup(nil)
			return nil, nil, fmt.Errorf("parse backup source %s: %w", secretsPath, err)
		}
		blankNested(values, []string{"server", "token"})
		blankNested(values, []string{"backup", "encryption", "password"})
		redacted, err := yaml.Marshal(values)
		if err != nil {
			cleanup(nil)
			return nil, nil, fmt.Errorf("redact backup source %s: %w", secretsPath, err)
		}
		destination := filepath.Join(stage, "secrets.yml")
		if err := os.WriteFile(destination, redacted, 0o600); err != nil {
			cleanup(nil)
			return nil, nil, err
		}
		sources = append(sources, FileSource{Path: destination, Name: "secrets.yml"})
	} else if !errors.Is(err, os.ErrNotExist) {
		cleanup(nil)
		return nil, nil, err
	}
	for _, item := range []struct{ path, name string }{
		{filepath.Join(options.DataDir, "assets"), "assets"},
		{filepath.Join(options.ConfigDir, "template"), "template"},
	} {
		if err := addTree(item.path, item.name, false); err != nil {
			cleanup(nil)
			return nil, nil, err
		}
	}
	for _, name := range []string{"pgp.pub.asc", "pgp.priv.asc.enc", "keyservers.state"} {
		if err := addFile(filepath.Join(options.ConfigDir, "security", name), filepath.ToSlash(filepath.Join("security", name))); err != nil {
			cleanup(nil)
			return nil, nil, err
		}
	}
	if boolSetting(options.Values, "backup.include_ssl") {
		if err := addTree(filepath.Join(options.ConfigDir, "ssl"), "ssl", false); err != nil {
			cleanup(nil)
			return nil, nil, err
		}
	}
	if boolSetting(options.Values, "backup.include_data") {
		if err := addTree(options.DataDir, "data", true); err != nil {
			cleanup(nil)
			return nil, nil, err
		}
	}
	for _, setting := range []struct{ key, name string }{
		{"cache.tls_ca", "tls/cache-ca"}, {"cache.tls_cert", "tls/cache-cert"}, {"cache.tls_key", "tls/cache-key"},
		{"log.syslog.tls_ca_file", "tls/syslog-ca"}, {"log.syslog.tls_client_cert_file", "tls/syslog-client-cert"}, {"log.syslog.tls_client_key_file", "tls/syslog-client-key"},
	} {
		if path := stringAt(options.Values, setting.key); path != "" {
			if err := addFile(resolveSnapshotPath(options.ConfigDir, path), setting.name); err != nil {
				cleanup(nil)
				return nil, nil, err
			}
		}
	}
	sslDirectory := filepath.Join(options.ConfigDir, "ssl")
	for _, setting := range []struct{ key, name string }{{"ssl.cert", "ssl-external/cert.pem"}, {"ssl.key", "ssl-external/key.pem"}} {
		configured := stringAt(options.Values, setting.key)
		if configured == "" {
			continue
		}
		path := resolveSnapshotPath(options.ConfigDir, configured)
		relative, err := filepath.Rel(sslDirectory, path)
		if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			continue
		}
		if err := addFile(path, setting.name); err != nil {
			cleanup(nil)
			return nil, nil, err
		}
	}
	if options.SourceDriver == "sqlite" {
		if options.DatabasePath == "" {
			cleanup(nil)
			return nil, nil, errors.New("local SQLite backup requires a database path")
		}
		destination := filepath.Join(stage, "server.db")
		if err := options.Store.SnapshotSQLite(ctx, destination); err != nil {
			cleanup(nil)
			return nil, nil, err
		}
		sources = append(sources, FileSource{Path: destination, Name: "server.db"})
	}
	secrets, err := options.Store.ListAppSecrets(ctx)
	if err != nil {
		cleanup(nil)
		return nil, nil, fmt.Errorf("export application secrets for backup: %w", err)
	}
	content, err := json.Marshal(secrets)
	if err != nil {
		cleanup(nil)
		return nil, nil, err
	}
	secretPath := filepath.Join(stage, "app_secrets.json")
	if err := os.WriteFile(secretPath, content, 0o600); err != nil {
		cleanup(nil)
		return nil, nil, err
	}
	sources = append(sources, FileSource{Path: secretPath, Name: "app_secrets.json"})
	sort.Slice(sources, func(i, j int) bool { return sources[i].Name < sources[j].Name })
	return sources, cleanup, nil
}

func backupSourceError(path string, info os.FileInfo, err error) error {
	if !errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("open %s: %w", path, err)
	}
	mode := os.FileMode(0)
	owner := "unknown"
	if info != nil {
		mode = info.Mode().Perm()
		metadata := reflect.ValueOf(info.Sys())
		if metadata.IsValid() && metadata.Kind() == reflect.Pointer {
			metadata = metadata.Elem()
		}
		if metadata.IsValid() && metadata.Kind() == reflect.Struct {
			uid := metadata.FieldByName("Uid")
			if uid.IsValid() && uid.CanUint() {
				owner = fmt.Sprintf("%d", uid.Uint())
			}
		}
	}
	return fmt.Errorf("open %s: permission denied (owner %s, mode %04o, running as %d)", path, owner, mode, os.Geteuid())
}

func copyRegular(source, destination string) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := output.ReadFrom(input)
	closeErr := output.Close()
	return errors.Join(copyErr, closeErr)
}

func blankNested(values map[string]any, path []string) {
	current := values
	for _, key := range path[:len(path)-1] {
		next, ok := current[key].(map[string]any)
		if !ok {
			return
		}
		current = next
	}
	if _, exists := current[path[len(path)-1]]; exists {
		current[path[len(path)-1]] = ""
	}
}

func stringAt(values map[string]any, dotted string) string {
	current := any(values)
	for _, key := range strings.Split(dotted, ".") {
		mapping, ok := current.(map[string]any)
		if !ok {
			return ""
		}
		current = mapping[key]
	}
	value, _ := current.(string)
	return value
}

func resolveSnapshotPath(configDirectory, configured string) string {
	clean := filepath.Clean(strings.TrimSpace(configured))
	if filepath.IsAbs(clean) {
		return clean
	}
	return filepath.Join(configDirectory, clean)
}

func boolSetting(values map[string]any, dotted string) bool {
	current := any(values)
	for _, key := range strings.Split(dotted, ".") {
		mapping, ok := current.(map[string]any)
		if !ok {
			return false
		}
		current = mapping[key]
	}
	value, _ := current.(bool)
	return value
}
