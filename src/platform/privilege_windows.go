//go:build windows

package platform

import "golang.org/x/sys/windows"

// IsPrivileged reports whether the current Windows token is elevated.
func IsPrivileged() bool { return windows.GetCurrentProcessToken().IsElevated() }
