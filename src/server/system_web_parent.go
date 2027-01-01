package server

import (
	"context"
	"errors"
	"fmt"
	"os"
)

func runSystemWebParent(ctx context.Context, overrides startupOverrides) error {
	if ctx == nil {
		return errors.New("system server context is required")
	}
	return runPlatformSystemWebParent(ctx, overrides)
}

func prepareSystemWebParentTemplateReset(overrides startupOverrides) (bool, error) {
	instanceLock, err := acquireStartupInstanceLock(overrides.configDir)
	if err != nil {
		return false, fmt.Errorf("starting server: %w", err)
	}
	defer func() {
		if err := instanceLock.close(); err != nil {
			fmt.Fprintf(os.Stderr, "WARN could not release instance lock: %v\n", err)
		}
	}()
	if err := checkRuntimeEarlyServerPID(overrides, isAppContainer(), nil); err != nil {
		return false, err
	}
	settings, err := resolveSettingsReadOnly(overrides, os.Getenv("LISTEN"), os.Getenv("PORT"), isAppContainer())
	if err != nil {
		return false, fmt.Errorf("checking template reset cutoff: %w", err)
	}
	cacheConfig, err := cacheSettingsFrom(settings.values, overrides.configDir)
	if err != nil {
		return false, fmt.Errorf("checking template reset cache configuration: %w", err)
	}
	reset, recorded, err := prepareSpecVersionWithResetLock(overrides.configDir, settings.databaseDir, settings.databaseDriver, settings.databaseURL, settings.databaseToken, cacheConfig, instanceLock.acquireExclusiveForReset, settings.directories)
	if errors.Is(err, errRemoteTemplateResetRequired) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("template reset cutoff: %w", err)
	}
	if reset {
		fmt.Fprintf(os.Stderr, "WARN installation reset: recorded specification version %q is older than required %s\n", recorded, requiredSpecVersion())
	}
	return false, nil
}
