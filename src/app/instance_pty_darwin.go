//go:build darwin

package app

import (
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

func openBSDPTY() (*os.File, *os.File, error) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	if err := unix.IoctlSetInt(int(master.Fd()), unix.TIOCPTYGRANT, 0); err != nil {
		_ = master.Close()
		return nil, nil, err
	}
	if err := unix.IoctlSetInt(int(master.Fd()), unix.TIOCPTYUNLK, 0); err != nil {
		_ = master.Close()
		return nil, nil, err
	}
	name := make([]byte, 128)
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, master.Fd(), uintptr(unix.TIOCPTYGNAME), uintptr(unsafe.Pointer(&name[0])))
	if errno != 0 {
		_ = master.Close()
		return nil, nil, errno
	}
	path := unix.ByteSliceToString(name)
	if path == "" {
		_ = master.Close()
		return nil, nil, errors.New("pseudo terminal slave name is empty")
	}
	slave, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		_ = master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}
