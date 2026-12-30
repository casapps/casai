//go:build windows

package service

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"
)

func refreshWindowsServiceDefinition(name, binary string, system bool) (bool, error) {
	if !system || strings.TrimSpace(name) == "" || strings.TrimSpace(binary) == "" {
		return false, errors.New("Windows system service identity is incomplete")
	}
	absolute, err := filepath.Abs(binary)
	if err != nil {
		return false, fmt.Errorf("resolve Windows service binary path: %w", err)
	}
	manager, err := mgr.Connect()
	if err != nil {
		return false, fmt.Errorf("connect to Windows service manager: %w", err)
	}
	defer manager.Disconnect()
	service, err := manager.OpenService(name)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open installed Windows service: %w", err)
	}
	defer service.Close()
	configuration, err := service.Config()
	if err != nil {
		return false, fmt.Errorf("read installed Windows service definition: %w", err)
	}
	wantBinary := `"` + absolute + `" --server system`
	wantAccount := strings.EqualFold(configuration.ServiceStartName, "LocalSystem") || strings.EqualFold(configuration.ServiceStartName, `NT AUTHORITY\SYSTEM`)
	if configuration.BinaryPathName == wantBinary && wantAccount {
		return false, nil
	}
	configuration.BinaryPathName = wantBinary
	configuration.ServiceStartName = "LocalSystem"
	if err := service.UpdateConfig(configuration); err != nil {
		return false, fmt.Errorf("refresh installed Windows service definition: %w", err)
	}
	return true, nil
}
