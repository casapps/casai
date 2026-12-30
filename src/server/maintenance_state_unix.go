//go:build !windows

package server

import "os"

func protectMaintenanceStateFile(path string) error {
	return os.Chmod(path, 0o600)
}

func maintenanceStateFilePrivate(_ string, info os.FileInfo) bool {
	return info.Mode().Perm()&0o077 == 0
}
