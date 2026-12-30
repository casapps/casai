//go:build windows

package backup

import "golang.org/x/sys/windows"

func VolumeSize(path string) (int64, error) {
	total, _, err := VolumeStats(path)
	return total, err
}

func VolumeStats(path string) (int64, int64, error) {
	directory, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, err
	}
	var free, total uint64
	if err := windows.GetDiskFreeSpaceEx(directory, &free, &total, nil); err != nil {
		return 0, 0, err
	}
	if total > uint64(^uint64(0)>>1) {
		total = uint64(^uint64(0) >> 1)
	}
	if free > uint64(^uint64(0)>>1) {
		free = uint64(^uint64(0) >> 1)
	}
	return int64(total), int64(free), nil
}
