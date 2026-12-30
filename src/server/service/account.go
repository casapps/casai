package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Account describes the service identity to use after privileged startup.
type Account struct {
	Name, Group, Home, Shell string
	ID                       int
	Existing, Created        bool
}

// SelectID chooses a free matching UID/GID in the platform safe range.
func SelectID(goos string, usedUID, usedGID map[int]bool) (int, error) {
	low, high := 200, 899
	if goos == "darwin" {
		high = 399
	}
	for id := high; id >= low; id-- {
		if reserved(id) || usedUID[id] || usedGID[id] {
			continue
		}
		return id, nil
	}
	return 0, errors.New("no available UID/GID in safe range")
}
func reserved(id int) bool {
	if id >= 101 && id <= 110 || id >= 170 && id <= 179 {
		return true
	}
	switch id {
	case 65534, 999, 998, 997, 996, 995, 994, 993, 992, 991, 990, 989, 988, 987, 986, 985, 984, 983, 982, 981, 980:
		return true
	}
	return false
}

// PlanAccount validates an existing identity or selects a fresh matching ID.
// Existing identity data is supplied by the caller's platform account lookup.
func PlanAccount(goos, name, home, existingShell string, existingUID, existingGID int, uidExists, gidExists map[int]bool) (Account, error) {
	if name == "" || strings.ToLower(name) != name {
		return Account{}, errors.New("service account name must be lowercase and non-empty")
	}
	if existingUID != 0 || existingGID != 0 {
		if existingUID < 1 || existingUID > 999 || existingGID < 1 || existingGID > 999 || existingShell != "/sbin/nologin" && existingShell != "/usr/sbin/nologin" && existingShell != "/usr/bin/false" && existingShell != "/bin/false" {
			return Account{}, fmt.Errorf("existing account %q is not a reusable system account", name)
		}
		return Account{Name: name, Group: name, Home: home, Shell: existingShell, ID: existingUID, Existing: true}, nil
	}
	id, e := SelectID(goos, uidExists, gidExists)
	if e != nil {
		return Account{}, e
	}
	shell := "/sbin/nologin"
	if goos == "darwin" {
		shell = "/usr/bin/false"
	}
	if goos == "freebsd" {
		shell = "/usr/sbin/nologin"
	}
	return Account{Name: name, Group: name, Home: home, Shell: shell, ID: id}, nil
}

// EnsureAccount creates the planned Unix system identity using native tools.
// It is intended for the privileged startup/install path only.
func EnsureAccount(ctx context.Context, r Runner, goos string, a Account) (Account, error) {
	if a.Existing {
		return a, nil
	}
	if r == nil {
		return Account{}, errors.New("account command runner is required")
	}
	id := strconv.Itoa(a.ID)
	var commands [][]string
	switch goos {
	case "darwin":
		commands = [][]string{{"dscl", ".", "-create", "/Groups/" + a.Group}, {"dscl", ".", "-create", "/Groups/" + a.Group, "PrimaryGroupID", id}, {"dscl", ".", "-create", "/Groups/" + a.Group, "Password", "*"}, {"dscl", ".", "-create", "/Users/" + a.Name}, {"dscl", ".", "-create", "/Users/" + a.Name, "UniqueID", id}, {"dscl", ".", "-create", "/Users/" + a.Name, "PrimaryGroupID", id}, {"dscl", ".", "-create", "/Users/" + a.Name, "UserShell", a.Shell}, {"dscl", ".", "-create", "/Users/" + a.Name, "RealName", a.Name + " service account"}, {"dscl", ".", "-create", "/Users/" + a.Name, "NFSHomeDirectory", a.Home}, {"dscl", ".", "-create", "/Users/" + a.Name, "Password", "*"}, {"dscl", ".", "-create", "/Users/" + a.Name, "IsHidden", "1"}}
	case "freebsd", "openbsd", "netbsd", "dragonfly":
		commands = [][]string{{"pw", "groupadd", "-n", a.Group, "-g", id}, {"pw", "useradd", "-n", a.Name, "-u", id, "-g", id, "-d", a.Home, "-s", a.Shell, "-c", a.Name + " service account"}}
	default:
		if commandExists(ctx, r, "groupadd") && commandExists(ctx, r, "useradd") {
			if _, err := r.Run(ctx, "groupadd", "--system", "--gid", id, a.Group); err != nil {
				return Account{}, err
			}
			if _, err := r.Run(ctx, "useradd", "--system", "--uid", id, "--gid", id, "--home-dir", a.Home, "--no-create-home", "--shell", a.Shell, "--comment", a.Name+" service account", a.Name); err != nil {
				return Account{}, err
			}
			a.Created = true
			return a, nil
		}
		commands = [][]string{{"addgroup", "-S", "-g", id, a.Group}, {"adduser", "-S", "-D", "-H", "-u", id, "-G", a.Group, "-h", a.Home, "-s", a.Shell, "-g", a.Name + " service account", a.Name}}
	}
	for _, c := range commands {
		if _, e := r.Run(ctx, c[0], c[1:]...); e != nil {
			return Account{}, fmt.Errorf("creating service account: %w", e)
		}
	}
	a.Created = true
	return a, nil
}

// EscalationAvailable checks only non-interactive capabilities; su is never a
// detection criterion. GUI prompting and final prompting belong to the CLI.
func EscalationAvailable(ctx context.Context, r Runner, goos string, root bool) bool {
	if root {
		return true
	}
	if r == nil {
		return false
	}
	switch goos {
	case "darwin":
		if _, e := r.Run(ctx, "sudo", "-n", "true"); e == nil {
			return true
		}
		return memberOf(ctx, r, "admin")
	case "windows":
		// Elevated-token and UAC detection is supplied by Windows CLI integration.
		return false
	default:
		if _, e := r.Run(ctx, "sudo", "-n", "true"); e == nil {
			return true
		}
		if memberOf(ctx, r, "sudo") || memberOf(ctx, r, "wheel") || memberOf(ctx, r, "admin") {
			return true
		}
		if _, e := r.Run(ctx, "doas", "-n", "true"); e == nil {
			return true
		}
		if _, e := r.Run(ctx, "doas", "-C", "/etc/doas.conf", "true"); e == nil {
			return true
		}
		if commandExists(ctx, r, "pkexec") {
			if _, e := r.Run(ctx, "sh", "-c", "test -n \"$DISPLAY$WAYLAND_DISPLAY\""); e == nil {
				return true
			}
		}
		return false
	}
}

func memberOf(ctx context.Context, r Runner, group string) bool {
	out, err := r.Run(ctx, "id", "-Gn")
	if err != nil {
		return false
	}
	for _, name := range strings.Fields(string(out)) {
		if name == group {
			return true
		}
	}
	return false
}
