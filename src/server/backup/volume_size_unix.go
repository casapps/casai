//go:build unix

package backup

import (
	"errors"
	"math"
	"reflect"

	"golang.org/x/sys/unix"
)

func VolumeSize(path string) (int64, error) {
	total, _, err := VolumeStats(path)
	return total, err
}

func VolumeStats(path string) (int64, int64, error) {
	var stats unix.Statfs_t
	if err := unix.Statfs(path, &stats); err != nil {
		return 0, 0, err
	}
	blockSize, ok := statfsCount(stats.Bsize)
	if !ok || blockSize == 0 {
		return 0, 0, errors.New("backup volume reports an invalid block size")
	}
	totalBlocks, ok := statfsCount(stats.Blocks)
	if !ok {
		return 0, 0, errors.New("backup volume reports an invalid block count")
	}
	availableBlocks, ok := statfsCount(stats.Bavail)
	if !ok {
		return 0, 0, errors.New("backup volume reports an invalid available block count")
	}
	if totalBlocks > uint64(math.MaxInt64)/blockSize {
		return 0, 0, errors.New("backup volume size exceeds supported range")
	}
	if availableBlocks > uint64(math.MaxInt64)/blockSize {
		return 0, 0, errors.New("backup volume free size exceeds supported range")
	}
	return int64(totalBlocks * blockSize), int64(availableBlocks * blockSize), nil
}

func statfsCount(value any) (uint64, bool) {
	number := reflect.ValueOf(value)
	switch number.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		count := number.Int()
		if count < 0 {
			return 0, false
		}
		return uint64(count), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return number.Uint(), true
	default:
		return 0, false
	}
}
