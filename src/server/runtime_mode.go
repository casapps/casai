package server

import (
	"os"

	"github.com/casapps/casai/src/config"
)

// ConfigRuntimeMode returns the top-level mode selected by server.yml and
// ordered server.d drop-ins. An empty mode leaves automatic detection active.
func ConfigRuntimeMode(configDir string) (string, error) {
	if configDir == "" {
		configDir = os.Getenv("CONFIG_DIR")
	}
	if configDir == "" {
		directories, err := config.DefaultDirectories("casapps", "casai")
		if err != nil {
			return "", err
		}
		configDir = directories.Config
	}
	safePath, err := config.SafeDirPath(configDir)
	if err != nil {
		return "", err
	}
	values, err := config.LoadFiles(safePath, config.DefaultValues(), config.ExplicitEmptyKeys(), startupPermissionWarning)
	if err != nil {
		return "", err
	}
	mode, _ := values["mode"].(string)
	return mode, nil
}
