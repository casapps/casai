//go:build !windows

package service

import "errors"

func refreshWindowsServiceDefinition(string, string, bool) (bool, error) {
	return false, errors.New("windows service refresh is unavailable on this platform")
}
