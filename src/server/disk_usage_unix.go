//go:build darwin || freebsd || linux

package server

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func diskVolumeUsage(path string) (string, uint64, uint64, error) {
	var stats unix.Statfs_t
	if err := unix.Statfs(path, &stats); err != nil {
		return "", 0, 0, err
	}
	total := uint64(stats.Blocks) * uint64(stats.Bsize)
	free := uint64(stats.Bavail) * uint64(stats.Bsize)
	return fmt.Sprintf("%v", stats.Fsid), total, free, nil
}
