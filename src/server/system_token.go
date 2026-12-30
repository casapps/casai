package server

import (
	"fmt"
	"os"

	"github.com/casapps/casai/src/config"
)

func ensureSystemUserToken(paths config.CLIPaths, generate func() (string, error)) (string, error) {
	token, _, err := ensureSystemUserTokenWithStatus(paths, generate)
	return token, err
}

func ensureSystemUserTokenWithStatus(paths config.CLIPaths, generate func() (string, error)) (string, bool, error) {
	token, _, created, err := prepareSystemUserToken(paths, generate)
	return token, created, err
}

func prepareSystemUserToken(paths config.CLIPaths, generate func() (string, error)) (string, string, bool, error) {
	preferences, err := config.LoadCLIConfig(paths, os.Getenv)
	if err != nil {
		return "", "", false, fmt.Errorf("load user CLI configuration: %w", err)
	}
	token, created, err := config.LoadOrCreateSystemTokenWithStatus(paths.ConfigDir, generate)
	if err != nil {
		return "", "", false, fmt.Errorf("load or create user token: %w", err)
	}
	return token, preferences.String("defaults.lang"), created, nil
}
