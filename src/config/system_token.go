package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const systemTokenAlphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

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
