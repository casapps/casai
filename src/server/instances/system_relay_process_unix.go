//go:build linux || darwin || freebsd || openbsd || netbsd

package instances

import (
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
)

func configureSystemUserProcess(command *exec.Cmd, account *user.User, uid string) (func(), error) {
	if os.Geteuid() != 0 {
		return nil, errors.New("system relay launcher requires root")
	}
	uidValue, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil || strconv.FormatUint(uidValue, 10) != uid {
		return nil, errors.New("system relay UID is invalid")
	}
	gidValue, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil {
		return nil, errors.New("system relay GID is invalid")
	}
	groupIDs, err := account.GroupIds()
	if err != nil {
		return nil, errors.New("system relay groups are unavailable")
	}
	groups := make([]uint32, 0, len(groupIDs))
	for _, groupID := range groupIDs {
		value, err := strconv.ParseUint(groupID, 10, 32)
		if err != nil {
			return nil, errors.New("system relay group is invalid")
		}
		groups = append(groups, uint32(value))
	}
	primaryGroupPresent := false
	for _, group := range groups {
		if group == uint32(gidValue) {
			primaryGroupPresent = true
			break
		}
	}
	if !primaryGroupPresent {
		groups = append(groups, uint32(gidValue))
	}
	if !filepath.IsAbs(account.HomeDir) {
		return nil, errors.New("system relay home directory is invalid")
	}
	command.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uidValue), Gid: uint32(gidValue), Groups: groups}}
	command.Env = []string{
		"HOME=" + account.HomeDir,
		"LOGNAME=" + account.Username,
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"USER=" + account.Username,
	}
	return func() {}, nil
}
