package server

import (
	"os"
	"path/filepath"

	"github.com/casapps/casai/src/config"
)

// ConfigApplicationMode returns the configured server posture from server.yml
// and ordered server.d drop-ins.
func ConfigApplicationMode(configDir string) (string, error) {
	if configDir == "" {
		configDir = os.Getenv("CONFIG_DIR")
	}
	if configDir == "" {
		directories, err := config.UserDirectories("casapps", "casai")
		if err != nil {
			return "", err
		}
		configDir = filepath.Join(directories.Config, "server")
	}
	safePath, err := config.SafeDirPath(configDir)
	if err != nil {
		return "", err
	}
	values, err := config.LoadFiles(safePath, config.DefaultValues(), config.ExplicitEmptyKeys(), startupPermissionWarning)
	if err != nil {
		return "", err
	}
	server, _ := values["server"].(map[string]any)
	mode, _ := server["mode"].(string)
	return mode, nil
}
