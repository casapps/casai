//go:build windows

package server

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

func diskVolumeUsage(path string) (string, uint64, uint64, error) {
	directory, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", 0, 0, err
	}
	var free, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(directory, &free, &total, &totalFree); err != nil {
		return "", 0, 0, err
	}
	volume := filepath.VolumeName(path)
	if volume == "" {
		volume = path
	}
	return volume, total, free, nil
}
