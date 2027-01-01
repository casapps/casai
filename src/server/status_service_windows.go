//go:build windows

package server

import (
	"fmt"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

func platformServiceStatusLine() string {
	state := "unknown"
	manager, err := mgr.Connect()
	if err == nil {
		service, openErr := manager.OpenService("casai")
		if openErr == nil {
			status, queryErr := service.Query()
			if queryErr == nil {
				switch status.State {
				case svc.Running:
					state = "running"
				case svc.Stopped:
					state = "stopped"
				case svc.StartPending:
					state = "starting"
				case svc.StopPending:
					state = "stopping"
				}
			}
			_ = service.Close()
		}
		_ = manager.Disconnect()
	}
	return fmt.Sprintf("Windows service: %s", state)
}
