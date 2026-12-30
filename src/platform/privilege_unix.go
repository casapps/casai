//go:build !windows

package platform

import "os"

// IsPrivileged reports whether the current Unix process has root privileges.
func IsPrivileged() bool { return os.Geteuid() == 0 }
