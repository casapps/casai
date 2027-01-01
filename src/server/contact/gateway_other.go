//go:build !linux && !darwin && !freebsd && !openbsd && !netbsd && !dragonfly && !windows

package contact

func defaultGatewayIP() string { return "" }
