//go:build windows

package instances

import (
	"strconv"
	"time"

	"golang.org/x/sys/windows"
)

func systemBootID() string {
	procedure := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetTickCount64")
	if err := procedure.Find(); err != nil {
		return randomID()
	}
	milliseconds, _, _ := procedure.Call()
	bootMinute := (time.Now().Unix() - int64(milliseconds/1000)) / 60
	return strconv.FormatInt(bootMinute, 10)
}

func processAlive(pid int) bool {
	if pid < 1 {
		return false
	}
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	_ = windows.CloseHandle(process)
	return true
}
