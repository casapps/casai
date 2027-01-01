package config

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

const systemTokenAlphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

var ErrSystemTokenChanged = errors.New("system token changed during rotation")
var ErrSystemTokenDurability = errors.New("replacement system token could not be confirmed durable")

// LockSystemToken serializes system-token rotations across processes for one
// user's private configuration directory.
func LockSystemToken(ctx context.Context, configDir string) (*flock.Flock, error) {
	if configDir == "" || !filepath.IsAbs(configDir) || filepath.Clean(configDir) != configDir {
		return nil, errors.New("system token configuration directory is invalid")
	}
	info, err := os.Lstat(configDir)
	if err != nil {
		return nil, fmt.Errorf("inspect system token configuration directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("system token configuration path is not a directory")
	}
	if err := os.Chmod(configDir, 0o700); err != nil {
		return nil, fmt.Errorf("protect system token configuration directory: %w", err)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	lock := flock.New(filepath.Join(configDir, "user.token.lock"), flock.SetPermissions(0o600))
	locked, err := lock.TryLockContext(ctx, 25*time.Millisecond)
	if err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("lock system token: %w", err)
	}
	if !locked {
		_ = lock.Close()
		return nil, errors.New("lock system token failed")
	}
	return lock, nil
}

// LoadOrCreateSystemToken keeps the per-user bearer token in a private file
// below the user's CLI configuration directory.
func LoadOrCreateSystemToken(configDir string, generate func() (string, error)) (string, error) {
	token, _, err := LoadOrCreateSystemTokenWithStatus(configDir, generate)
	return token, err
}

// LoadOrCreateSystemTokenWithStatus reports whether this call created the
// token, allowing the owning surface to disclose it exactly once.
func LoadOrCreateSystemTokenWithStatus(configDir string, generate func() (string, error)) (string, bool, error) {
	if configDir == "" || !filepath.IsAbs(configDir) || filepath.Clean(configDir) != configDir || generate == nil {
		return "", false, errors.New("system token configuration directory and generator are required")
	}
	info, err := os.Lstat(configDir)
	if err != nil {
		return "", false, fmt.Errorf("inspect system token configuration directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", false, errors.New("system token configuration path is not a directory")
	}
	if err := os.Chmod(configDir, 0o700); err != nil {
		return "", false, fmt.Errorf("protect system token configuration directory: %w", err)
	}
	path := filepath.Join(configDir, "user.token")
	if token, err := readSystemToken(path); err == nil {
		return token, false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", false, err
	}
	token, err := generate()
	if err != nil {
		return "", false, fmt.Errorf("generate system token: %w", err)
	}
	if !validSystemToken(token) {
		return "", false, errors.New("system token generator returned an invalid token")
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		token, readErr := readSystemToken(path)
		return token, false, readErr
	}
	if err != nil {
		return "", false, fmt.Errorf("create system token file: %w", err)
	}
	writeErr := error(nil)
	if _, writeErr = file.WriteString(token); writeErr == nil {
		writeErr = file.Sync()
	}
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(path)
		if writeErr != nil {
			return "", false, fmt.Errorf("write system token file: %w", writeErr)
		}
		return "", false, fmt.Errorf("close system token file: %w", closeErr)
	}
	directory, err := os.Open(configDir)
	if err != nil {
		return "", false, fmt.Errorf("open system token directory: %w", err)
	}
	syncErr := directory.Sync()
	closeErr = directory.Close()
	if syncErr != nil {
		return "", false, fmt.Errorf("sync system token directory: %w", syncErr)
	}
	if closeErr != nil {
		return "", false, fmt.Errorf("close system token directory: %w", closeErr)
	}
	return token, true, nil
}

// ReplaceSystemToken atomically replaces the current private token after a
// broker rotation, refusing to overwrite a token changed by another process.
func ReplaceSystemToken(configDir, currentToken, replacement string) error {
	if configDir == "" || !filepath.IsAbs(configDir) || filepath.Clean(configDir) != configDir || !validSystemToken(currentToken) || !validSystemToken(replacement) || currentToken == replacement {
		return errors.New("system token replacement is invalid")
	}
	info, err := os.Lstat(configDir)
	if err != nil {
		return fmt.Errorf("inspect system token configuration directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("system token configuration path is not a directory")
	}
	if err := os.Chmod(configDir, 0o700); err != nil {
		return fmt.Errorf("protect system token configuration directory: %w", err)
	}
	path := filepath.Join(configDir, "user.token")
	stored, err := readSystemToken(path)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(stored), []byte(currentToken)) != 1 {
		return ErrSystemTokenChanged
	}
	temporary, err := os.CreateTemp(configDir, ".user.token-*")
	if err != nil {
		return fmt.Errorf("create replacement system token file: %w", err)
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("protect replacement system token file: %w", err)
	}
	if _, err := temporary.WriteString(replacement); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("write replacement system token file: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("sync replacement system token file: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close replacement system token file: %w", err)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("replace system token file: %w", err)
	}
	directory, err := os.Open(configDir)
	if err != nil {
		return fmt.Errorf("%w: open system token directory: %v", ErrSystemTokenDurability, err)
	}
	syncErr := directory.Sync()
	closeErr := directory.Close()
	if syncErr != nil {
		return fmt.Errorf("%w: sync system token directory: %v", ErrSystemTokenDurability, syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("%w: close system token directory: %v", ErrSystemTokenDurability, closeErr)
	}
	return nil
}

func readSystemToken(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("inspect system token file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("system token path is not a regular file")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return "", fmt.Errorf("protect system token file: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read system token file: %w", err)
	}
	token := strings.TrimSuffix(string(data), "\n")
	if !validSystemToken(token) {
		return "", errors.New("system token file has an invalid value")
	}
	return token, nil
}

func validSystemToken(token string) bool {
	if len(token) != 36 || !strings.HasPrefix(token, "sys_") {
		return false
	}
	for _, character := range token[4:] {
		if !strings.ContainsRune(systemTokenAlphabet, character) {
			return false
		}
	}
	return true
}
