//go:build darwin || freebsd || openbsd || netbsd

package instances

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func systemBootID() string {
	boot, err := unix.SysctlTimeval("kern.boottime")
	if err == nil {
		return fmt.Sprintf("%d-%d", boot.Sec, boot.Usec)
	}
	return randomID()
}

func processAlive(pid int) bool {
	if pid < 1 {
		return false
	}
	err := unix.Kill(pid, 0)
	return err == nil || err == unix.EPERM
}
