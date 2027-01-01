package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/casapps/casai/src/config"
	servercache "github.com/casapps/casai/src/server/cache"
	"github.com/casapps/casai/src/server/database"
	"gopkg.in/yaml.v3"
)

const AppReset = true
const AppResetCutoff = "202701010229"
const AppResetFloor = ""
const currentSpecVersion = "202701010244"

var errRemoteTemplateResetRequired = errors.New("remote template reset required")

func prepareSpecVersion(configDir, databaseDir, databaseDriver, databaseURL, databaseToken string, cacheConfig servercache.Config, configuredDirectories ...config.Directories) (bool, string, error) {
	return prepareSpecVersionWithResetLock(configDir, databaseDir, databaseDriver, databaseURL, databaseToken, cacheConfig, nil, configuredDirectories...)
}

func prepareSpecVersionWithResetLock(configDir, databaseDir, databaseDriver, databaseURL, databaseToken string, cacheConfig servercache.Config, acquireResetLock func() error, configuredDirectories ...config.Directories) (bool, string, error) {
	if !AppReset && AppResetFloor == "" {
		recorded, _, _, err := readSpecVersion(configDir)
		if err != nil {
			return false, recorded, err
		}
		return false, recorded, nil
	}
	recorded, configExists, recordExists, err := readSpecVersion(configDir)
	if err != nil {
		return false, recorded, err
	}
	databasePath := filepath.Join(databaseDir, "server.db")
	var directories config.Directories
	if len(configuredDirectories) > 0 {
		directories = configuredDirectories[0]
	}
	dataExists, err := hasApplicationData(directories.Data)
	if err != nil {
		return false, recorded, fmt.Errorf("inspect application data for reset: %w", err)
	}
	databaseExists := false
	if databaseDriver == "libsql" {
		remoteDatabase := database.Config{Driver: databaseDriver, URL: databaseURL, Token: databaseToken}
		remoteVersion, remoteVersionFound, hasRemoteTables, inspectErr := database.ReadRemoteTemplateState(context.Background(), remoteDatabase)
		if inspectErr != nil {
			return false, recorded, fmt.Errorf("%w: shared remote database could not be inspected: %v", errRemoteTemplateResetRequired, inspectErr)
		}
		nodeExists := configExists || dataExists || hasRemoteTables
		staleNode := nodeExists && !versionAtOrAboveCutoff(recorded)
		staleDatabase := hasRemoteTables && (!remoteVersionFound || !versionAtOrAboveCutoff(remoteVersion))
		if !recordExists && !hasRemoteTables && !dataExists || !staleNode && !staleDatabase {
			return false, recorded, nil
		}
		if acquireResetLock != nil {
			if err := acquireResetLock(); err != nil {
				return false, recorded, err
			}
		}
		if staleDatabase {
			clearTemplateCache(cacheConfig)
			if err := database.ResetRemoteApplicationTables(context.Background(), remoteDatabase); err != nil {
				return false, recorded, fmt.Errorf("%w: shared remote application tables could not be reset: %v", errRemoteTemplateResetRequired, err)
			}
			if remoteVersionFound {
				recorded = remoteVersion
			}
		}
		if staleNode {
			if err := resetLocalTemplateState(configDir, databaseDir, directories, databasePath, staleDatabase); err != nil {
				return false, recorded, err
			}
		}
		return true, recorded, nil
	}
	switch databaseDriver {
	case "sqlite":
		if databaseURL != "" {
			parsed, parseErr := url.Parse(databaseURL)
			if parseErr != nil || parsed.Scheme != "" && parsed.Scheme != "file" {
				return false, recorded, errors.New("local SQLite URL is invalid for template reset inspection")
			}
			if parsed.Scheme == "file" {
				databasePath = parsed.Path
			} else {
				databasePath = databaseURL
			}
			if !filepath.IsAbs(databasePath) {
				absolute, absErr := filepath.Abs(databasePath)
				if absErr != nil {
					return false, recorded, fmt.Errorf("resolve SQLite reset path: %w", absErr)
				}
				databasePath = absolute
			}
		}
		if _, statErr := os.Lstat(databasePath); statErr == nil {
			databaseExists = true
		} else if !os.IsNotExist(statErr) {
			return false, recorded, fmt.Errorf("inspect server database: %w", statErr)
		}
	}
	if !recordExists && !databaseExists && !dataExists {
		return false, recorded, nil
	}
	databaseVersion := ""
	if databaseExists {
		databaseVersion, err = readSQLiteSpecVersion(databasePath)
		if err != nil {
			return false, recorded, err
		}
	}
	nodeExists := configExists || dataExists || databaseExists
	staleNode := nodeExists && !versionAtOrAboveCutoff(recorded)
	staleDatabase := databaseExists && !versionAtOrAboveCutoff(databaseVersion)
	if !staleNode && !staleDatabase {
		return false, recorded, nil
	}
	if acquireResetLock != nil {
		if err := acquireResetLock(); err != nil {
			return false, recorded, err
		}
	}
	if staleDatabase {
		clearTemplateCache(cacheConfig)
		if err := resetSQLiteTables(databasePath, databaseDir); err != nil {
			return false, recorded, err
		}
	}
	if staleDatabase && !staleNode {
		recorded = databaseVersion
	}
	if staleNode {
		if err := resetLocalTemplateState(configDir, databaseDir, directories, databasePath, staleDatabase); err != nil {
			return false, recorded, err
		}
	}
	return true, recorded, nil
}

func hasApplicationData(path string) (bool, error) {
	if path == "" {
		return false, nil
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return true, nil
	}
	found := false
	err = filepath.WalkDir(path, func(current string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if current != path && (entry.Type().IsRegular() || entry.Type()&os.ModeSymlink != 0) {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return found, nil
}

func resetSQLiteTables(databasePath, databaseDir string) error {
	for _, target := range []struct {
		path      string
		userStore bool
	}{{databasePath, false}, {filepath.Join(databaseDir, "users.db"), true}} {
		if _, err := os.Lstat(target.path); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return fmt.Errorf("inspect SQLite application database: %w", err)
		}
		if err := database.ResetSQLiteApplicationTables(context.Background(), target.path, target.userStore); err != nil {
			return fmt.Errorf("reset SQLite application database: %w", err)
		}
	}
	return nil
}

func clearTemplateCache(cacheConfig servercache.Config) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, err := servercache.Open(ctx, cacheConfig)
	if err != nil {
		fmt.Fprintln(os.Stderr, "WARN template reset could not clear application cache keys")
		return
	}
	resetter, ok := store.(servercache.Resettable)
	if !ok || resetter.Reset(ctx) != nil {
		fmt.Fprintln(os.Stderr, "WARN template reset could not clear application cache keys")
	}
	_ = store.Close()
}

func resetLocalTemplateState(configDir, databaseDir string, directories config.Directories, databasePath string, databaseWasReset bool) error {
	if err := resetTemplateFiles(configDir); err != nil {
		return err
	}
	dataKeeps := resetDataDirectoryKeeps(directories.Data, databaseDir, databasePath, databaseWasReset)
	databaseKeeps := resetDatabaseDirectoryKeeps(databasePath, databaseDir, databaseWasReset)
	directoryKeeps := []struct {
		path  string
		keep  map[string]bool
		force bool
	}{
		{configDir, map[string]bool{"server.yml": true, "secrets.yml": true, "server.d": true, "instance.lock": true, "ssl": true, "tor": true, "i2p": true}, true},
		{directories.Data, dataKeeps, false},
		{databaseDir, databaseKeeps, false},
		{directories.Cache, nil, false},
		{directories.Log, map[string]bool{"audit.log": true, "audit.log.anchor": true, "audit": true}, false},
		{directories.Backup, nil, false},
	}
	warned := false
	for _, item := range directoryKeeps {
		if item.path == "" || !item.force && !isProjectOwnedPath(item.path) {
			if item.path != "" && !item.force && !warned {
				fmt.Fprintln(os.Stderr, "WARN template reset left configured paths outside the application-owned tree unchanged")
				warned = true
			}
			continue
		}
		linkedEntriesRemain, err := wipeDirectoryContents(item.path, item.keep)
		if err != nil {
			return err
		}
		if linkedEntriesRemain && !warned {
			fmt.Fprintln(os.Stderr, "WARN template reset left unlisted contents in a linked application directory unchanged")
			warned = true
		}
		if item.path == databaseDir && databaseWasReset {
			if err := removeLinkedDatabaseFiles(databasePath, databaseDir); err != nil {
				return err
			}
		}
	}
	serverPath, err := resetWriteTarget(filepath.Join(configDir, "server.yml"))
	if err != nil {
		return err
	}
	if err := config.WriteConfigValue(serverPath, "server.spec_version", requiredSpecVersion(), ""); err != nil {
		return fmt.Errorf("finish configuration reset: %w", err)
	}
	return nil
}

func resetDataDirectoryKeeps(dataDir, databaseDir, databasePath string, databaseWasReset bool) map[string]bool {
	keeps := map[string]bool{"tor": true, "i2p": true}
	if dataDir == "" || databaseDir == "" {
		return keeps
	}
	relative, err := filepath.Rel(filepath.Clean(dataDir), filepath.Clean(databaseDir))
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return keeps
	}
	if relative != "." {
		keeps[strings.Split(relative, string(filepath.Separator))[0]] = true
		return keeps
	}
	if info, statErr := os.Lstat(databasePath); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
		keeps[filepath.Base(databasePath)] = true
	}
	if !databaseWasReset {
		for _, name := range []string{filepath.Base(databasePath), filepath.Base(databasePath) + "-wal", filepath.Base(databasePath) + "-shm", filepath.Base(databasePath) + "-journal", "users.db", "users.db-wal", "users.db-shm", "users.db-journal"} {
			keeps[name] = true
		}
	}
	return keeps
}

func resetDatabaseDirectoryKeeps(databasePath, databaseDir string, databaseWasReset bool) map[string]bool {
	keeps := make(map[string]bool)
	if !databaseWasReset {
		for _, name := range []string{"users.db", "users.db-wal", "users.db-shm", "users.db-journal"} {
			keeps[name] = true
		}
		if filepath.Clean(filepath.Dir(databasePath)) == filepath.Clean(databaseDir) {
			base := filepath.Base(databasePath)
			for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
				keeps[base+suffix] = true
			}
		}
	} else if info, err := os.Lstat(databasePath); err == nil && info.Mode()&os.ModeSymlink != 0 {
		keeps[filepath.Base(databasePath)] = true
	}
	return keeps
}

func readSpecVersion(configDir string) (string, bool, bool, error) {
	path := filepath.Join(configDir, "server.yml")
	contents, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "", hasServerConfiguration(configDir), false, nil
	}
	if err != nil {
		return "", true, false, fmt.Errorf("read specification version: %w", err)
	}
	var document map[string]any
	if err := yaml.Unmarshal(contents, &document); err != nil {
		return "", true, false, fmt.Errorf("read specification version: invalid server.yml: %w", err)
	}
	server, _ := document["server"].(map[string]any)
	value := server["spec_version"]
	if value == nil {
		return "", true, false, nil
	}
	return strings.TrimSpace(fmt.Sprint(value)), true, true, nil
}

func hasServerConfiguration(configDir string) bool {
	for _, name := range []string{"server.yml", "secrets.yml", "server.d"} {
		if _, err := os.Lstat(filepath.Join(configDir, name)); err == nil {
			return true
		}
	}
	return false
}

func readSQLiteSpecVersion(path string) (string, error) {
	dsn := "file:" + filepath.ToSlash(path) + "?mode=ro"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return "", fmt.Errorf("open server database version: %w", err)
	}
	defer func() { _ = db.Close() }()
	queryCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var version string
	err = db.QueryRowContext(queryCtx, "SELECT value FROM server_state WHERE key = 'spec_version'").Scan(&version)
	if errors.Is(err, sql.ErrNoRows) || strings.Contains(strings.ToLower(fmt.Sprint(err)), "no such table") {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read server database specification version: %w", err)
	}
	return strings.TrimSpace(version), nil
}

func versionAtOrAboveCutoff(version string) bool {
	required := requiredSpecVersion()
	return len(version) == len(required) && version >= required && allDigits(version)
}

func requiredSpecVersion() string {
	required := currentSpecVersion
	if AppResetFloor != "" && AppResetFloor > required {
		required = AppResetFloor
	}
	cutoff, err := time.ParseInLocation("200601021504", AppResetCutoff, time.UTC)
	if AppReset && err == nil && !time.Now().UTC().Before(cutoff) && AppResetCutoff > required {
		return AppResetCutoff
	}
	return required
}

func allDigits(value string) bool {
	for _, character := range value {
		if character < '0' || character > '9' {
			return false
		}
	}
	return value != ""
}

func resetTemplateFiles(configDir string) error {
	values, sources, err := config.LoadFilesWithSourcesRawReadOnly(configDir, config.DefaultValues(), config.ExplicitEmptyKeys())
	if err != nil {
		return fmt.Errorf("read connection settings for reset: %w", err)
	}
	serverValues := make(map[string]any)
	secretValues := make(map[string]any)
	savedConnection := false
	for key, source := range sources {
		if !strings.HasPrefix(key, "db.") || source.Kind != "file" && source.Kind != "secrets" {
			continue
		}
		savedConnection = true
		value, ok := resetConfigValue(values, key)
		if !ok {
			continue
		}
		if resetCredentialKey(key, value) {
			secretValues[key] = value
		} else {
			serverValues[key] = value
		}
	}
	if !savedConnection {
		base, secrets := config.InitOnlyConnectionValues(os.Getenv, func(message string) {
			fmt.Fprintln(os.Stderr, "WARN "+message)
		})
		flattenResetValues(serverValues, base, "")
		flattenResetValues(secretValues, secrets, "")
	}
	secretPath, err := resetWriteTarget(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		return err
	}
	if err := config.ReplaceConfigValues(secretPath, secretValues); err != nil {
		return fmt.Errorf("preserve database credentials during reset: %w", err)
	}
	serverValues["server.spec_version"] = 0
	serverPath, err := resetWriteTarget(filepath.Join(configDir, "server.yml"))
	if err != nil {
		return err
	}
	if err := config.ReplaceConfigValues(serverPath, serverValues); err != nil {
		return fmt.Errorf("preserve database settings during reset: %w", err)
	}
	dropInDir := filepath.Join(configDir, "server.d")
	if err := removeResetPath(dropInDir); err != nil {
		return err
	}
	return syncDirectory(configDir)
}

func resetWriteTarget(path string) (string, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) || err == nil && info.Mode()&os.ModeSymlink == 0 {
		return path, nil
	}
	if err != nil {
		return "", fmt.Errorf("inspect reset configuration path %q: %w", path, err)
	}
	target, err := os.Readlink(path)
	if err != nil {
		return "", fmt.Errorf("read reset configuration link %q: %w", path, err)
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(path), target)
	}
	resolved, err := filepath.EvalSymlinks(target)
	if err == nil {
		return resolved, nil
	}
	if !os.IsNotExist(err) {
		return "", fmt.Errorf("resolve reset configuration link %q: %w", path, err)
	}
	parent, parentErr := filepath.EvalSymlinks(filepath.Dir(target))
	if parentErr == nil {
		return filepath.Join(parent, filepath.Base(target)), nil
	}
	if !os.IsNotExist(parentErr) {
		return "", fmt.Errorf("resolve reset configuration directory %q: %w", filepath.Dir(target), parentErr)
	}
	return filepath.Clean(target), nil
}

func flattenResetValues(target, values map[string]any, prefix string) {
	for key, value := range values {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		if nested, ok := value.(map[string]any); ok {
			flattenResetValues(target, nested, path)
			continue
		}
		target[path] = value
	}
}

func isProjectOwnedPath(path string) bool {
	clean := filepath.Clean(path)
	parts := splitPath(clean)
	for _, part := range parts {
		if strings.EqualFold(part, "tmp") || strings.EqualFold(part, "temp") {
			return false
		}
	}
	for _, marker := range [][]string{{"casapps", "casai"}, {"data", "casai"}, {"data", "db", "sqlite"}} {
		for index := 0; index+len(marker) <= len(parts); index++ {
			match := true
			for offset, value := range marker {
				if !strings.EqualFold(parts[index+offset], value) {
					match = false
					break
				}
			}
			if match {
				return true
			}
		}
	}
	return false
}

func splitPath(path string) []string {
	return strings.FieldsFunc(filepath.ToSlash(path), func(character rune) bool { return character == '/' || character == ':' })
}

func wipeDirectoryContents(path string, keep map[string]bool) (bool, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect reset directory %q: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		entries, err := os.ReadDir(path)
		if err != nil {
			return false, fmt.Errorf("read linked reset directory %q: %w", path, err)
		}
		for _, entry := range entries {
			if !keep[entry.Name()] {
				return true, nil
			}
		}
		return false, nil
	}
	if !info.IsDir() {
		return false, fmt.Errorf("reset path %q is not a directory", path)
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return false, fmt.Errorf("read reset directory %q: %w", path, err)
	}
	for _, entry := range entries {
		if keep[entry.Name()] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(path, entry.Name())); err != nil {
			return false, fmt.Errorf("wipe reset path %q: %w", filepath.Join(path, entry.Name()), err)
		}
	}
	return false, syncDirectory(path)
}

func removeLinkedDatabaseFiles(databasePath, databaseDir string) error {
	if databasePath == "" {
		return nil
	}
	fileInfo, fileErr := os.Lstat(databasePath)
	directoryInfo, directoryErr := os.Lstat(databaseDir)
	linkedFile := fileErr == nil && fileInfo.Mode()&os.ModeSymlink != 0
	linkedDirectory := directoryErr == nil && directoryInfo.Mode()&os.ModeSymlink != 0 && filepath.Clean(filepath.Dir(databasePath)) == filepath.Clean(databaseDir)
	if !linkedFile && !linkedDirectory {
		return nil
	}
	var resolvedPath string
	if linkedFile {
		resolved, err := filepath.EvalSymlinks(databasePath)
		if err == nil {
			resolvedPath = resolved
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("resolve linked database file %q: %w", databasePath, err)
		} else {
			target, readErr := os.Readlink(databasePath)
			if readErr != nil {
				return fmt.Errorf("read linked database file %q: %w", databasePath, readErr)
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(databasePath), target)
			}
			resolvedPath = filepath.Clean(target)
		}
	} else {
		resolvedDirectory, err := filepath.EvalSymlinks(databaseDir)
		if err != nil {
			return fmt.Errorf("resolve linked database directory %q: %w", databaseDir, err)
		}
		resolvedPath = filepath.Join(resolvedDirectory, filepath.Base(databasePath))
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		path := resolvedPath + suffix
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove linked database file %q: %w", path, err)
		}
	}
	return nil
}

func resetConfigValue(values map[string]any, dottedKey string) (any, bool) {
	current := values
	parts := strings.Split(dottedKey, ".")
	for _, part := range parts[:len(parts)-1] {
		nested, ok := current[part].(map[string]any)
		if !ok {
			return nil, false
		}
		current = nested
	}
	value, ok := current[parts[len(parts)-1]]
	return value, ok
}

func resetCredentialKey(key string, value any) bool {
	return config.IsSecretConfigValue(key, value)
}

func removeResetPath(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect reset path %q: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		entries, err := os.ReadDir(path)
		if err != nil {
			return fmt.Errorf("read linked reset path %q: %w", path, err)
		}
		unlisted := false
		for _, entry := range entries {
			name := strings.ToLower(entry.Name())
			if !entry.IsDir() && (strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml")) {
				if err := os.Remove(filepath.Join(path, entry.Name())); err != nil {
					return fmt.Errorf("remove linked configuration drop-in %q: %w", filepath.Join(path, entry.Name()), err)
				}
				continue
			}
			unlisted = true
		}
		if unlisted {
			fmt.Fprintln(os.Stderr, "WARN template reset left unlisted contents in linked server.d unchanged")
		}
		return nil
	}
	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("reset path %q: %w", path, err)
	}
	return nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("open reset directory: %w", err)
	}
	defer func() { _ = directory.Close() }()
	if err := directory.Sync(); err != nil {
		return fmt.Errorf("sync reset directory: %w", err)
	}
	return nil
}

func ensureSpecVersion(configDir string, store *database.Store) error {
	version, _, _, err := readSpecVersion(configDir)
	if err != nil {
		return err
	}
	required := requiredSpecVersion()
	if version != required {
		if err := config.WriteConfigValue(filepath.Join(configDir, "server.yml"), "server.spec_version", required, ""); err != nil {
			return fmt.Errorf("record configuration specification version: %w", err)
		}
	}
	if store != nil {
		if err := store.SetServerState(context.Background(), "spec_version", required); err != nil {
			return fmt.Errorf("record database specification version: %w", err)
		}
	}
	return nil
}
