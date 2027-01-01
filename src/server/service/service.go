// Package service manages platform service definitions without coupling the
// server startup path to a particular init system.
package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// ManagerKind identifies a supported service manager.
type ManagerKind string

const (
	Systemd        ManagerKind = "systemd"
	OpenRC         ManagerKind = "openrc"
	Runit          ManagerKind = "runit"
	S6             ManagerKind = "s6"
	SysVinit       ManagerKind = "sysvinit"
	Launchd        ManagerKind = "launchd"
	BSDRCD         ManagerKind = "rc.d"
	WindowsService ManagerKind = "windows-service"
	UserSystemd    ManagerKind = "systemd-user"
	LaunchAgent    ManagerKind = "launch-agent"
	TaskScheduler  ManagerKind = "task-scheduler"
)

// ErrUnavailable indicates that no supported service manager is available.
var ErrUnavailable = errors.New("service manager unavailable")

// Spec contains resolved project identity and installation paths. All names
// are treated as data and shell-escaped where scripts require interpolation.
type Spec struct {
	ProjectName, AppName, InternalName, InternalOrg string
	BinaryPath, DocsURL, ScanDir                    string
	ConfigDir, DataDir, CacheDir, LogDir, BackupDir string
	PIDDir                                          string
	System                                          bool
}

// Runner executes a platform command. Tests can supply a fake; callers should
// use ExecRunner only when the requested operation may affect the host.
type Runner interface {
	Run(context.Context, string, ...string) ([]byte, error)
}

// ExecRunner invokes commands without a shell.
type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

// FS abstracts the writes and removals needed by installation.
type FS interface {
	MkdirAll(string, os.FileMode) error
	WriteFile(string, []byte, os.FileMode) error
	Remove(string) error
	RemoveAll(string) error
	Symlink(string, string) error
	Stat(string) (os.FileInfo, error)
}

type readFileFS interface {
	ReadFile(string) ([]byte, error)
}

type lstatFS interface {
	Lstat(string) (os.FileInfo, error)
}

type chmodFS interface {
	Chmod(string, os.FileMode) error
}

type osFS struct{}

func (osFS) MkdirAll(p string, m os.FileMode) error            { return os.MkdirAll(p, m) }
func (osFS) WriteFile(p string, b []byte, m os.FileMode) error { return os.WriteFile(p, b, m) }
func (osFS) Remove(p string) error                             { return os.Remove(p) }
func (osFS) RemoveAll(p string) error                          { return os.RemoveAll(p) }
func (osFS) Symlink(a, b string) error                         { return os.Symlink(a, b) }
func (osFS) Stat(p string) (os.FileInfo, error)                { return os.Stat(p) }
func (osFS) Lstat(p string) (os.FileInfo, error)               { return os.Lstat(p) }
func (osFS) Chmod(p string, mode os.FileMode) error            { return os.Chmod(p, mode) }
func (osFS) ReadFile(p string) ([]byte, error)                 { return os.ReadFile(p) }

// Manager is safe to construct without performing platform operations.
type Manager struct {
	Spec      Spec
	Runner    Runner
	FS        FS
	Kind      ManagerKind
	UserScope bool
	Prepare   func(context.Context) error
}

// New detects the active manager using the supplied runner and filesystem.
// A non-privileged caller receives the platform's user service when supported.
func New(ctx context.Context, spec Spec, runner Runner, fs FS, privileged bool) (*Manager, error) {
	if runner == nil {
		runner = ExecRunner{}
	}
	if fs == nil {
		fs = osFS{}
	}
	kind, err := Detect(ctx, runtime.GOOS, runner, fs)
	if err != nil {
		return nil, err
	}
	if spec.ScanDir == "" && (kind == Runit || kind == S6) {
		spec.ScanDir = discoverScanDir(ctx, kind, runner, fs)
	}
	user := !privileged
	if user {
		switch kind {
		case Systemd:
			kind = UserSystemd
		case Launchd:
			kind = LaunchAgent
		case WindowsService:
			kind = TaskScheduler
		default:
			return nil, ErrUnavailable
		}
	}
	return &Manager{Spec: spec, Runner: runner, FS: fs, Kind: kind, UserScope: user}, nil
}

// Detect follows PART 4 priority for Linux, then platform service managers.
func Detect(ctx context.Context, goos string, r Runner, fs FS) (ManagerKind, error) {
	if r == nil {
		r = ExecRunner{}
	}
	if fs == nil {
		fs = osFS{}
	}
	if goos == "linux" {
		if exists(fs, "/run/systemd/system") {
			return Systemd, nil
		}
		if exists(fs, "/sbin/openrc-run") && exists(fs, "/run/openrc") {
			return OpenRC, nil
		}
		if processRunning(ctx, r, "runsvdir") {
			return Runit, nil
		}
		if commandExists(ctx, r, "s6-svc") && processRunning(ctx, r, "s6-svscan") {
			return S6, nil
		}
		if exists(fs, "/etc/init.d") && (commandExists(ctx, r, "update-rc.d") || commandExists(ctx, r, "chkconfig")) {
			return SysVinit, nil
		}
		return "", ErrUnavailable
	}
	switch goos {
	case "darwin":
		return Launchd, nil
	case "freebsd", "openbsd", "netbsd", "dragonfly":
		return BSDRCD, nil
	case "windows":
		return WindowsService, nil
	}
	return "", ErrUnavailable
}
func exists(fs FS, p string) bool { _, e := fs.Stat(p); return e == nil }

func discoverScanDir(ctx context.Context, kind ManagerKind, runner Runner, fs FS) string {
	process := "runsvdir"
	fallbacks := []string{"/var/service", "/etc/service", "/service"}
	defaultPath := "/var/service"
	if kind == S6 {
		process = "s6-svscan"
		fallbacks = []string{"/run/service"}
		defaultPath = "/run/service"
	}
	if output, err := runner.Run(ctx, "pgrep", "-x", process); err == nil {
		if reader, ok := fs.(readFileFS); ok {
			for _, pid := range strings.Fields(string(output)) {
				if _, err := strconv.Atoi(pid); err != nil {
					continue
				}
				data, err := reader.ReadFile(filepath.Join("/proc", pid, "cmdline"))
				if err != nil {
					continue
				}
				arguments := strings.Split(string(data), "\x00")
				for _, argument := range arguments[1:] {
					if argument != "" && !strings.HasPrefix(argument, "-") {
						return filepath.Clean(argument)
					}
				}
			}
		}
	}
	for _, path := range fallbacks {
		if info, err := fs.Stat(path); err == nil && info.IsDir() {
			return path
		}
	}
	return defaultPath
}

func (m *Manager) scanDirectory() string {
	if m.Spec.ScanDir != "" {
		return m.Spec.ScanDir
	}
	if m.Kind == S6 {
		return "/run/service"
	}
	return "/var/service"
}

func serviceShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func commandExists(ctx context.Context, r Runner, n string) bool {
	_, e := r.Run(ctx, "sh", "-c", "command -v "+n+" >/dev/null 2>&1")
	return e == nil
}
func processRunning(ctx context.Context, r Runner, n string) bool {
	_, e := r.Run(ctx, "pgrep", "-x", n)
	return e == nil
}

// DefinitionPath returns the manager's service definition location.
func (m *Manager) DefinitionPath() string {
	n := m.Spec.InternalName
	switch m.Kind {
	case Systemd:
		return filepath.Join("/etc/systemd/system", n+".service")
	case UserSystemd:
		return filepath.Join(".config/systemd/user", n+".service")
	case OpenRC, SysVinit:
		return filepath.Join("/etc/init.d", n)
	case Runit:
		return filepath.Join("/etc/sv", n)
	case S6:
		return filepath.Join("/etc/s6/sv", n)
	case Launchd:
		return filepath.Join("/Library/LaunchDaemons", "io.github."+m.Spec.InternalOrg+"."+n+".plist")
	case LaunchAgent:
		return filepath.Join("Library/LaunchAgents", "io.github."+m.Spec.InternalOrg+"."+n+".plist")
	case BSDRCD:
		return filepath.Join("/usr/local/etc/rc.d", n)
	case WindowsService:
		return n
	case TaskScheduler:
		return n
	default:
		return ""
	}
}

// Render returns the complete service definition for the selected manager.
func (m *Manager) Render() (string, error) {
	s := m.Spec
	if s.InternalName == "" || s.ProjectName == "" || s.BinaryPath == "" {
		return "", errors.New("project name, internal name, and binary path are required")
	}
	q := func(v string) string { return "'" + strings.ReplaceAll(v, "'", "'\\''") + "'" }
	args := q(s.BinaryPath) + " --server system"
	if m.UserScope {
		args = q(s.BinaryPath)
	}
	switch m.Kind {
	case Systemd, UserSystemd:
		if m.UserScope {
			args = s.BinaryPath
		} else {
			args = s.BinaryPath + " --server system"
		}
		path := s.BinaryPath
		pre := ""
		if !m.UserScope {
			paths := []string{s.ConfigDir, s.DataDir, s.CacheDir, s.LogDir, s.PIDDir, s.BackupDir}
			var valid []string
			for _, p := range paths {
				if p != "" {
					valid = append(valid, p)
				}
			}
			if len(valid) > 0 {
				pre = "ExecStartPre=+/usr/bin/install -d -m 0755 " + strings.Join(valid, " ") + "\n"
			}
		}
		var rw string
		for _, p := range []string{s.ConfigDir, s.DataDir, s.CacheDir, s.LogDir, s.PIDDir, s.BackupDir, filepath.Dir(path)} {
			if p != "" && !m.UserScope {
				rw += "ReadWritePaths=-" + p + "\n"
			}
		}
		doc := ""
		if s.DocsURL != "" {
			doc = "Documentation=" + s.DocsURL + "\n"
		}
		return "[Unit]\nDescription=" + s.ProjectName + " service\n" + doc + "After=network-online.target\nWants=network-online.target\n\n[Service]\nType=simple\nExecStart=" + args + "\nRestart=on-failure\nRestartSec=5\nStandardOutput=journal\nStandardError=journal\n" + pre + "ProtectSystem=false\nProtectHome=no\nPrivateTmp=no\nKillMode=process\n" + rw + "\n[Install]\nWantedBy=multi-user.target\n", nil
	case OpenRC:
		parentPaths := []string{filepath.Dir(s.PIDDir), filepath.Dir(s.LogDir)}
		userPaths := []string{s.PIDDir, s.LogDir}
		quotedParents := make([]string, 0, len(parentPaths))
		quotedUsers := make([]string, 0, len(userPaths))
		for _, path := range parentPaths {
			if path != "" {
				quotedParents = append(quotedParents, q(path))
			}
		}
		for _, path := range userPaths {
			if path != "" {
				quotedUsers = append(quotedUsers, q(path))
			}
		}
		pre := "checkpath -d -m 0755 " + strings.Join(quotedParents, " ") + "; checkpath -d -m 0755 -o " + s.InternalName + ":" + s.InternalName + " " + strings.Join(quotedUsers, " ")
		return "#!/sbin/openrc-run\nname=\"" + s.InternalName + "\"\ndescription=\"" + s.AppName + "\"\ncommand=" + q(s.BinaryPath) + "\ncommand_args=\"--server system\"\npidfile=\"/var/run/" + s.InternalOrg + "-" + s.InternalName + ".pid\"\ncommand_background=true\noutput_log=" + q(filepath.Join(s.LogDir, "server.log")) + "\nerror_log=" + q(filepath.Join(s.LogDir, "error.log")) + "\n\ndepend() { need net; after firewall; use dns logger; }\n\nstart_pre() { " + pre + "; }\n", nil
	case SysVinit:
		return "#!/bin/sh\n### BEGIN INIT INFO\n# Provides:          " + s.InternalName + "\n# Required-Start:    $network $remote_fs $syslog\n# Required-Stop:     $network $remote_fs $syslog\n# Default-Start:     2 3 4 5\n# Default-Stop:      0 1 6\n# Short-Description: " + s.AppName + "\n### END INIT INFO\nNAME=" + s.InternalName + "\nDAEMON=" + q(s.BinaryPath) + "\nDAEMON_USER=" + s.InternalName + "\nPIDFILE=/var/run/" + s.InternalOrg + "-" + s.InternalName + ".pid\nLOGFILE=" + q(filepath.Join(s.LogDir, "server.log")) + "\ncase \"$1\" in\nstart) mkdir -p \"$(dirname \"$LOGFILE\")\"; chown -R \"$DAEMON_USER:$DAEMON_USER\" \"$(dirname \"$LOGFILE\")\"; start-stop-daemon --start --quiet --background --make-pidfile --pidfile \"$PIDFILE\" --exec \"$DAEMON\" --no-close >> \"$LOGFILE\" 2>&1 ;;\nstop) start-stop-daemon --stop --quiet --pidfile \"$PIDFILE\" --retry 30; rm -f \"$PIDFILE\" ;;\nrestart) \"$0\" stop; sleep 1; \"$0\" start ;;\nstatus) if [ -f \"$PIDFILE\" ] && kill -0 \"$(cat \"$PIDFILE\")\" 2>/dev/null; then echo \"$NAME is running (pid $(cat \"$PIDFILE\"))\"; exit 0; else echo \"$NAME is stopped\"; exit 3; fi ;;\n*) echo 'Usage: " + s.InternalName + " {start|stop|restart|status}' >&2; exit 2 ;;\nesac\nexit 0\n", nil
	case Runit, S6:
		logcmd := "svlogd -tt " + q(s.LogDir)
		if m.Kind == S6 {
			logcmd = "s6-log n10 s1000000 " + q(s.LogDir)
		}
		return "#!/bin/sh\nexec " + args + " 2>&1\n# log-run: exec " + logcmd + "\n", nil
	case BSDRCD:
		return "#!/bin/sh\n# PROVIDE: " + s.InternalName + "\n# REQUIRE: NETWORKING\n# KEYWORD: shutdown\n. /etc/rc.subr\nname=\"" + s.InternalName + "\"\nrcvar=\"" + s.InternalName + "_enable\"\npidfile=\"/var/run/" + s.InternalOrg + "-" + s.InternalName + ".pid\"\ncommand=\"/usr/sbin/daemon\"\ncommand_args=\"-P ${pidfile} -r -f " + s.BinaryPath + " --server system\"\nstart_precmd=\"" + s.InternalName + "_prestart\"\n" + s.InternalName + "_prestart() { install -d -m 0755 " + s.PIDDir + " " + s.LogDir + "; }\nload_rc_config $name\nrun_rc_command \"$1\"\n", nil
	case Launchd, LaunchAgent:
		label := "io.github." + s.InternalOrg + "." + s.InternalName
		out := "/Library/Logs/" + s.InternalOrg + "/" + s.InternalName
		if m.UserScope {
			out = filepath.Join(s.LogDir)
		}
		return "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n<plist version=\"1.0\"><dict><key>Label</key><string>" + label + "</string><key>ProgramArguments</key><array><string>" + s.BinaryPath + "</string>" + func() string {
			if m.UserScope {
				return ""
			}
			return "<string>--server</string><string>system</string>"
		}() + "</array><key>RunAtLoad</key><true/><key>KeepAlive</key><true/><key>StandardOutPath</key><string>" + out + "/stdout.log</string><key>StandardErrorPath</key><string>" + out + "/stderr.log</string></dict></plist>\n", nil
	case WindowsService, TaskScheduler:
		return "windows-service:" + s.BinaryPath + func() string {
			if m.UserScope {
				return ""
			}
			return " --server system"
		}(), nil
	default:
		return "", ErrUnavailable
	}
}

// Install writes, enables and starts the service. It is idempotent for files
// owned by the service; command failures stop the sequence immediately.
func (m *Manager) Install(ctx context.Context) error {
	if m.Prepare != nil {
		if e := m.Prepare(ctx); e != nil {
			return fmt.Errorf("service startup preparation: %w", e)
		}
	}
	if m.Kind == WindowsService {
		binaryPath := `"` + m.Spec.BinaryPath + `" --server system`
		args := []string{"create", m.Spec.InternalName, "binPath=", binaryPath, "start=", "auto"}
		if !m.Spec.System {
			args = append(args, "obj=", `NT SERVICE\`+m.Spec.InternalName)
		}
		_, e := m.Runner.Run(ctx, "sc.exe", args...)
		if e != nil {
			return e
		}
		_, e = m.Runner.Run(ctx, "sc.exe", "start", m.Spec.InternalName)
		return e
	}
	if m.Kind == TaskScheduler {
		_, e := m.Runner.Run(ctx, "schtasks.exe", "/Create", "/F", "/SC", "ONLOGON", "/TN", m.Spec.InternalName, "/TR", m.Spec.BinaryPath)
		if e != nil {
			return e
		}
		_, e = m.Runner.Run(ctx, "schtasks.exe", "/Run", "/TN", m.Spec.InternalName)
		return e
	}
	def, e := m.Render()
	if e != nil {
		return e
	}
	path := m.DefinitionPath()
	if m.Kind == UserSystemd || m.Kind == LaunchAgent {
		if e = m.FS.MkdirAll(filepath.Dir(path), 0700); e != nil {
			return e
		}
	}
	mode := os.FileMode(0644)
	if m.Kind == OpenRC || m.Kind == SysVinit || m.Kind == BSDRCD {
		mode = 0755
	}
	if m.Kind == Runit || m.Kind == S6 {
		if e = m.FS.MkdirAll(filepath.Join(path, "log"), 0755); e != nil {
			return e
		}
		run := serviceShellQuote(m.Spec.BinaryPath) + " --server system"
		if e = m.FS.WriteFile(filepath.Join(path, "run"), []byte("#!/bin/sh\nexec "+run+" 2>&1\n"), 0755); e != nil {
			return e
		}
		logcmd := "svlogd -tt " + serviceShellQuote(m.Spec.LogDir)
		if m.Kind == S6 {
			logcmd = "s6-log n10 s1000000 " + serviceShellQuote(m.Spec.LogDir)
		}
		if e = m.FS.WriteFile(filepath.Join(path, "log/run"), []byte("#!/bin/sh\nexec "+logcmd+"\n"), 0755); e != nil {
			return e
		}
	} else if e = m.FS.WriteFile(path, []byte(def), mode); e != nil {
		return e
	}
	if e = m.enable(ctx); e != nil {
		return e
	}
	return m.Start(ctx)
}
func (m *Manager) enable(ctx context.Context) error {
	switch m.Kind {
	case Systemd:
		_, e := m.Runner.Run(ctx, "systemctl", "enable", m.Spec.InternalName)
		return e
	case UserSystemd:
		_, e := m.Runner.Run(ctx, "systemctl", "--user", "enable", m.Spec.InternalName)
		return e
	case OpenRC:
		_, e := m.Runner.Run(ctx, "rc-update", "add", m.Spec.InternalName, "default")
		return e
	case SysVinit:
		if commandExists(ctx, m.Runner, "update-rc.d") {
			_, e := m.Runner.Run(ctx, "update-rc.d", m.Spec.InternalName, "defaults")
			return e
		}
		_, e := m.Runner.Run(ctx, "chkconfig", "--add", m.Spec.InternalName)
		if e == nil {
			_, e = m.Runner.Run(ctx, "chkconfig", m.Spec.InternalName, "on")
		}
		return e
	case Runit, S6:
		scan := m.scanDirectory()
		if e := m.FS.Symlink(m.DefinitionPath(), filepath.Join(scan, m.Spec.InternalName)); e != nil && !errors.Is(e, os.ErrExist) {
			return e
		}
		if m.Kind == S6 {
			_, e := m.Runner.Run(ctx, "s6-svscanctl", "-a", scan)
			return e
		}
		return nil
	case Launchd:
		_, e := m.Runner.Run(ctx, "launchctl", "load", m.DefinitionPath())
		return e
	case LaunchAgent:
		_, e := m.Runner.Run(ctx, "launchctl", "bootstrap", "gui/"+strconv.Itoa(os.Getuid()), m.DefinitionPath())
		return e
	case BSDRCD:
		_, e := m.Runner.Run(ctx, "sysrc", m.Spec.InternalName+"_enable=YES")
		return e
	case TaskScheduler:
		return nil
	default:
		return nil
	}
}

// Action performs start, stop, restart, reload, or status.
func (m *Manager) Action(ctx context.Context, action string) ([]byte, error) {
	if action != "start" && action != "stop" && action != "restart" && action != "reload" && action != "status" {
		return nil, fmt.Errorf("unsupported service action %q", action)
	}
	if action == "reload" {
		if m.Kind == WindowsService {
			if _, err := m.Runner.Run(ctx, "sc.exe", "query", m.Spec.InternalName); err != nil {
				return nil, errors.New("no service is installed")
			}
			return []byte("Windows Service Control Manager has no reload operation"), nil
		}
		if m.Kind == TaskScheduler {
			if _, err := m.Runner.Run(ctx, "schtasks.exe", "/Query", "/TN", m.Spec.InternalName); err != nil {
				return nil, errors.New("no service is installed")
			}
			return []byte("Windows Service Control Manager has no reload operation"), nil
		}
		if _, err := m.FS.Stat(m.DefinitionPath()); errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("no service is installed")
		} else if err != nil {
			return nil, fmt.Errorf("inspect installed service definition: %w", err)
		}
		switch m.Kind {
		case Systemd:
			return m.Runner.Run(ctx, "systemctl", "daemon-reload")
		case UserSystemd:
			return m.Runner.Run(ctx, "systemctl", "--user", "daemon-reload")
		default:
			return []byte("service definition is read at the next start; no reload operation is needed"), nil
		}
	}
	if m.Kind == WindowsService {
		return m.Runner.Run(ctx, "sc.exe", action, m.Spec.InternalName)
	}
	if m.Kind == TaskScheduler {
		if action == "start" {
			return m.Runner.Run(ctx, "schtasks.exe", "/Run", "/TN", m.Spec.InternalName)
		}
		if action == "stop" {
			return m.Runner.Run(ctx, "schtasks.exe", "/End", "/TN", m.Spec.InternalName)
		}
		if action == "status" {
			return m.Runner.Run(ctx, "schtasks.exe", "/Query", "/TN", m.Spec.InternalName, "/V")
		}
		return nil, fmt.Errorf("task scheduler does not support %s", action)
	}
	var name string
	var args []string
	switch m.Kind {
	case Systemd:
		name = "systemctl"
		args = []string{action, m.Spec.InternalName}
	case UserSystemd:
		name = "systemctl"
		args = []string{"--user", action, m.Spec.InternalName}
	case OpenRC:
		name = "rc-service"
		args = []string{m.Spec.InternalName, action}
	case SysVinit:
		name = m.DefinitionPath()
		args = []string{action}
	case Runit:
		name = "sv"
		verb := map[string]string{"start": "up", "stop": "down", "restart": "restart", "status": "status"}[action]
		args = []string{verb, filepath.Join(m.scanDirectory(), m.Spec.InternalName)}
	case S6:
		name = "s6-svc"
		verb := map[string]string{"start": "-u", "stop": "-d", "restart": "-r", "status": ""}[action]
		if action == "status" {
			name = "s6-svstat"
			args = []string{filepath.Join(m.scanDirectory(), m.Spec.InternalName)}
		} else {
			args = []string{verb, filepath.Join(m.scanDirectory(), m.Spec.InternalName)}
		}
	case BSDRCD:
		name = m.DefinitionPath()
		args = []string{action}
	case Launchd:
		name = "launchctl"
		switch action {
		case "start":
			args = []string{"load", m.DefinitionPath()}
		case "stop":
			args = []string{"unload", m.DefinitionPath()}
		case "restart":
			return nil, errors.New("launchd restart requires unload followed by load")
		case "reload":
			return nil, errors.New("launchd does not support reload")
		case "status":
			args = []string{"list", m.Spec.InternalName}
		}
	case LaunchAgent:
		name = "launchctl"
		target := "gui/" + strconv.Itoa(os.Getuid()) + "/io.github." + m.Spec.InternalOrg + "." + m.Spec.InternalName
		switch action {
		case "start":
			args = []string{"kickstart", target}
		case "restart":
			args = []string{"kickstart", "-k", target}
		case "stop":
			args = []string{"bootout", "gui/" + strconv.Itoa(os.Getuid()), m.DefinitionPath()}
		case "status":
			args = []string{"print", "gui/" + strconv.Itoa(os.Getuid()) + "/io.github." + m.Spec.InternalOrg + "." + m.Spec.InternalName}
		default:
			return nil, errors.New("launch agents do not support this action")
		}
	}
	return m.Runner.Run(ctx, name, args...)
}
func (m *Manager) Start(ctx context.Context) error            { _, e := m.Action(ctx, "start"); return e }
func (m *Manager) Stop(ctx context.Context) error             { _, e := m.Action(ctx, "stop"); return e }
func (m *Manager) Restart(ctx context.Context) error          { _, e := m.Action(ctx, "restart"); return e }
func (m *Manager) Status(ctx context.Context) ([]byte, error) { return m.Action(ctx, "status") }
func (m *Manager) Reload(ctx context.Context) error           { _, e := m.Action(ctx, "reload"); return e }

// RefreshInstalled updates an already installed definition and reloads only
// managers that have a non-disruptive configuration reload operation.
func (m *Manager) RefreshInstalled(ctx context.Context) (bool, error) {
	if m.Kind == WindowsService {
		return refreshWindowsServiceDefinition(m.Spec.InternalName, m.Spec.BinaryPath, m.Spec.System)
	}
	path := m.DefinitionPath()
	if path == "" {
		return false, errors.New("service definition path is empty")
	}
	if checker, ok := m.FS.(lstatFS); ok {
		info, err := checker.Lstat(path)
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return false, errors.New("installed service definition is a symlink")
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("inspect installed service definition: %w", err)
		}
	}
	if _, err := m.FS.Stat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("inspect installed service definition: %w", err)
	}
	if m.Kind == Runit || m.Kind == S6 {
		return m.refreshSupervisedDefinition(ctx, path)
	}
	want, err := m.Render()
	if err != nil {
		return false, err
	}
	var have []byte
	if reader, ok := m.FS.(readFileFS); ok {
		have, err = reader.ReadFile(path)
	} else {
		have, err = os.ReadFile(path)
	}
	if err != nil {
		return false, fmt.Errorf("read installed service definition: %w", err)
	}
	mode := os.FileMode(0644)
	if m.Kind == OpenRC || m.Kind == SysVinit || m.Kind == Runit || m.Kind == S6 || m.Kind == BSDRCD {
		mode = 0755
	}
	info, err := m.FS.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		if err != nil {
			return false, fmt.Errorf("inspect service definition file: %w", err)
		}
		return false, errors.New("installed service definition is not a regular file")
	}
	if string(have) == want {
		if changer, ok := m.FS.(chmodFS); ok {
			if err := changer.Chmod(path, mode); err != nil {
				return false, fmt.Errorf("set installed service definition mode: %w", err)
			}
		}
		return false, nil
	}
	if err := m.FS.WriteFile(path, []byte(want), mode); err != nil {
		return false, fmt.Errorf("write refreshed service definition: %w", err)
	}
	if changer, ok := m.FS.(chmodFS); ok {
		if err := changer.Chmod(path, mode); err != nil {
			return false, fmt.Errorf("set refreshed service definition mode: %w", err)
		}
	}
	switch m.Kind {
	case Systemd:
		if _, err := m.Runner.Run(ctx, "systemctl", "daemon-reload"); err != nil {
			return false, err
		}
	case UserSystemd:
		if _, err := m.Runner.Run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (m *Manager) refreshSupervisedDefinition(ctx context.Context, directory string) (bool, error) {
	info, err := m.FS.Stat(directory)
	if err != nil {
		return false, fmt.Errorf("inspect installed supervised service: %w", err)
	}
	if !info.IsDir() {
		return false, errors.New("installed supervised service definition is not a directory")
	}
	if changer, ok := m.FS.(chmodFS); ok {
		if err := changer.Chmod(directory, 0755); err != nil {
			return false, fmt.Errorf("set supervised service directory mode: %w", err)
		}
	}
	logCommand := "svlogd -tt " + serviceShellQuote(m.Spec.LogDir)
	if m.Kind == S6 {
		logCommand = "s6-log n10 s1000000 " + serviceShellQuote(m.Spec.LogDir)
	}
	wantFiles := map[string][]byte{
		filepath.Join(directory, "run"):        []byte("#!/bin/sh\nexec " + serviceShellQuote(m.Spec.BinaryPath) + " --server system 2>&1\n"),
		filepath.Join(directory, "log", "run"): []byte("#!/bin/sh\nexec " + logCommand + "\n"),
	}
	if checker, ok := m.FS.(lstatFS); ok {
		logDirectory := filepath.Join(directory, "log")
		if info, statErr := checker.Lstat(logDirectory); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
			return false, errors.New("installed supervised service log directory is a symlink")
		} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return false, fmt.Errorf("inspect supervised service log directory: %w", statErr)
		}
	}
	changed := false
	for path, want := range wantFiles {
		if err := m.FS.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return false, fmt.Errorf("prepare supervised service path: %w", err)
		}
		if changer, ok := m.FS.(chmodFS); ok {
			if err := changer.Chmod(filepath.Dir(path), 0755); err != nil {
				return false, fmt.Errorf("set supervised service path mode: %w", err)
			}
		}
		if checker, ok := m.FS.(lstatFS); ok {
			info, statErr := checker.Lstat(path)
			if statErr == nil && info.Mode()&os.ModeSymlink != 0 {
				return false, errors.New("installed supervised service contains a symlink")
			}
			if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
				return false, fmt.Errorf("inspect supervised service file: %w", statErr)
			}
		}
		var have []byte
		if reader, ok := m.FS.(readFileFS); ok {
			have, err = reader.ReadFile(path)
		} else {
			have, err = os.ReadFile(path)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("read supervised service file: %w", err)
		}
		if string(have) == string(want) {
			if changer, ok := m.FS.(chmodFS); ok {
				if err := changer.Chmod(path, 0755); err != nil {
					return false, fmt.Errorf("set supervised service file mode: %w", err)
				}
			}
			continue
		}
		if err := m.FS.WriteFile(path, want, 0755); err != nil {
			return false, fmt.Errorf("refresh supervised service file: %w", err)
		}
		if changer, ok := m.FS.(chmodFS); ok {
			if err := changer.Chmod(path, 0755); err != nil {
				return false, fmt.Errorf("set supervised service file mode: %w", err)
			}
		}
		changed = true
	}
	if changed && m.Kind == S6 {
		scan := m.scanDirectory()
		if _, err := m.Runner.Run(ctx, "s6-svscanctl", "-a", scan); err != nil {
			return false, fmt.Errorf("reload s6 service scan: %w", err)
		}
	}
	return changed, nil
}

// Disable stops the service and removes boot activation, retaining its file/data.
func (m *Manager) Disable(ctx context.Context) error {
	if e := m.Stop(ctx); e != nil {
		return e
	}
	switch m.Kind {
	case Systemd:
		_, e := m.Runner.Run(ctx, "systemctl", "disable", m.Spec.InternalName)
		return e
	case UserSystemd:
		_, e := m.Runner.Run(ctx, "systemctl", "--user", "disable", m.Spec.InternalName)
		return e
	case OpenRC:
		_, e := m.Runner.Run(ctx, "rc-update", "del", m.Spec.InternalName, "default")
		return e
	case Runit, S6:
		scan := m.scanDirectory()
		link := filepath.Join(scan, m.Spec.InternalName)
		e := m.FS.Remove(link)
		if e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
		if m.Kind == S6 {
			_, e = m.Runner.Run(ctx, "s6-svscanctl", "-a", scan)
		}
		return e
	case Launchd:
		_, e := m.Runner.Run(ctx, "launchctl", "unload", m.DefinitionPath())
		return e
	case LaunchAgent:
		_, e := m.Runner.Run(ctx, "launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid()), m.DefinitionPath())
		return e
	case BSDRCD:
		_, e := m.Runner.Run(ctx, "sysrc", m.Spec.InternalName+"_enable=NO")
		return e
	case WindowsService:
		_, e := m.Runner.Run(ctx, "sc.exe", "config", m.Spec.InternalName, "start=", "disabled")
		return e
	case TaskScheduler:
		_, e := m.Runner.Run(ctx, "schtasks.exe", "/Change", "/TN", m.Spec.InternalName, "/DISABLE")
		return e
	case SysVinit:
		if commandExists(ctx, m.Runner, "update-rc.d") {
			_, e := m.Runner.Run(ctx, "update-rc.d", "-f", m.Spec.InternalName, "remove")
			return e
		}
		_, e := m.Runner.Run(ctx, "chkconfig", m.Spec.InternalName, "off")
		return e
	}
	return ErrUnavailable
}

// Uninstall removes service registration and definition. Data/account removal
// is deliberately an explicit caller operation after confirmation.
func (m *Manager) Uninstall(ctx context.Context) error {
	if e := m.Disable(ctx); e != nil {
		return e
	}
	switch m.Kind {
	case WindowsService:
		_, e := m.Runner.Run(ctx, "sc.exe", "delete", m.Spec.InternalName)
		return e
	case TaskScheduler:
		_, e := m.Runner.Run(ctx, "schtasks.exe", "/Delete", "/F", "/TN", m.Spec.InternalName)
		return e
	case Runit, S6:
		return m.FS.RemoveAll(m.DefinitionPath())
	}
	e := m.FS.Remove(m.DefinitionPath())
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		return e
	}
	if m.Kind == Systemd {
		_, e = m.Runner.Run(ctx, "systemctl", "daemon-reload")
		return e
	}
	return nil
}

// UninstallAll removes the registration and application state after the caller
// has obtained the explicit confirmation required by PART 4. Created accounts
// are removed only when account.Created is true; reused accounts are preserved.
func (m *Manager) UninstallAll(ctx context.Context, confirmed bool, account Account) error {
	if !confirmed {
		return errors.New("uninstall requires explicit confirmation")
	}
	if err := m.Uninstall(ctx); err != nil {
		return err
	}
	for _, p := range []string{m.Spec.ConfigDir, m.Spec.DataDir, m.Spec.CacheDir, m.Spec.LogDir, m.Spec.BackupDir, m.Spec.PIDDir} {
		if p == "" {
			continue
		}
		if err := m.FS.RemoveAll(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("removing service data %q: %w", p, err)
		}
	}
	if account.Created {
		if runtime.GOOS == "darwin" {
			_, err := m.Runner.Run(ctx, "dscl", ".", "-delete", "/Users/"+account.Name)
			if err != nil {
				return err
			}
			_, err = m.Runner.Run(ctx, "dscl", ".", "-delete", "/Groups/"+account.Group)
			return err
		}
		if runtime.GOOS == "freebsd" || runtime.GOOS == "openbsd" || runtime.GOOS == "netbsd" || runtime.GOOS == "dragonfly" {
			_, err := m.Runner.Run(ctx, "pw", "userdel", "-n", account.Name)
			if err != nil {
				return err
			}
			_, err = m.Runner.Run(ctx, "pw", "groupdel", "-n", account.Group)
			return err
		}
		_, err := m.Runner.Run(ctx, "userdel", account.Name)
		if err != nil {
			return err
		}
		_, err = m.Runner.Run(ctx, "groupdel", account.Group)
		return err
	}
	return nil
}
