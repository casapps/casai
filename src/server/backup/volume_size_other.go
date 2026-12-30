//go:build !unix && !windows

package backup

import "errors"

func VolumeSize(string) (int64, error) {
	return 0, errors.New("backup volume size discovery is unsupported on this platform")
}

func VolumeStats(string) (int64, int64, error) {
	return 0, 0, errors.New("backup volume size discovery is unsupported on this platform")
}
