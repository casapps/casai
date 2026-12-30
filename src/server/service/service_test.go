package service

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

type fakeRunner struct {
	calls [][]string
	fail  string
}

func (f *fakeRunner) Run(_ context.Context, n string, args ...string) ([]byte, error) {
	call := append([]string{n}, args...)
	f.calls = append(f.calls, call)
	if n == f.fail {
		return nil, errors.New("injected failure")
	}
	return []byte("ok"), nil
}

type fakeFS struct {
	files map[string]os.FileMode
	data  map[string][]byte
	links map[string]string
}

func newFakeFS() *fakeFS {
	return &fakeFS{files: map[string]os.FileMode{}, data: map[string][]byte{}, links: map[string]string{}}
}
func (f *fakeFS) MkdirAll(p string, m os.FileMode) error { f.files[p] = m; return nil }
func (f *fakeFS) WriteFile(p string, data []byte, m os.FileMode) error {
	f.files[p] = m
	f.data[p] = append([]byte(nil), data...)
	return nil
}
func (f *fakeFS) ReadFile(p string) ([]byte, error) {
	data, ok := f.data[p]
	if !ok {
		return nil, os.ErrNotExist
	}
	return append([]byte(nil), data...), nil
}
func (f *fakeFS) Remove(p string) error { delete(f.files, p); delete(f.links, p); return nil }
func (f *fakeFS) RemoveAll(p string) error {
	for k := range f.files {
		if strings.HasPrefix(k, p) {
			delete(f.files, k)
		}
	}
	for k := range f.links {
		if strings.HasPrefix(k, p) {
			delete(f.links, k)
		}
	}
	return nil
}
func (f *fakeFS) Symlink(a, b string) error {
	if _, ok := f.links[b]; ok {
		return os.ErrExist
	}
	f.links[b] = a
	return nil
}
func (f *fakeFS) Stat(p string) (os.FileInfo, error) {
	if m, ok := f.files[p]; ok {
		return fakeInfo{p, m}, nil
	}
	return nil, os.ErrNotExist
}

type fakeInfo struct {
	name string
	mode os.FileMode
}

func (i fakeInfo) Name() string           { return i.name }
func (i fakeInfo) Size() int64            { return 0 }
func (i fakeInfo) Mode() os.FileMode      { return i.mode }
func (i fakeInfo) ModTime() (t time.Time) { return }
func (i fakeInfo) IsDir() bool            { return i.mode.IsDir() }
func (i fakeInfo) Sys() any               { return nil }

func testSpec() Spec {
	return Spec{ProjectName: "casai", AppName: "casai", InternalName: "casai", InternalOrg: "casapps", BinaryPath: "/usr/local/bin/casai", DocsURL: "https://docs.example.test", ConfigDir: "/etc/casapps/casai", DataDir: "/var/lib/casapps/casai", CacheDir: "/var/cache/casapps/casai", LogDir: "/var/log/casapps/casai", PIDDir: "/var/run/casapps/casai", BackupDir: "/mnt/Backups/casapps/casai"}
}

func TestDetectLinuxOrderAndOpenRCAvoidsSysV(t *testing.T) {
	fs := newFakeFS()
	fs.files["/sbin/openrc-run"] = 0755
	fs.files["/run/openrc"] = os.ModeDir | 0755
	fs.files["/etc/init.d"] = os.ModeDir | 0755
	r := &fakeRunner{}
	k, e := Detect(context.Background(), "linux", r, fs)
	if e != nil || k != OpenRC {
		t.Fatalf("Detect() = %q, %v", k, e)
	}
	delete(fs.files, "/run/openrc")
	k, e = Detect(context.Background(), "linux", r, fs)
	if e != nil || k != Runit {
		t.Fatalf("fallback Detect() = %q, %v", k, e)
	}
}

func TestRenderSystemdIncludesSystemModeAndWritablePaths(t *testing.T) {
	m := &Manager{Spec: testSpec(), Kind: Systemd}
	got, e := m.Render()
	if e != nil {
		t.Fatal(e)
	}
	for _, want := range []string{"ExecStart=/usr/local/bin/casai --server system", "Restart=on-failure", "KillMode=process", "ReadWritePaths=-/var/lib/casapps/casai", "Documentation=https://docs.example.test"} {
		if !strings.Contains(got, want) {
			t.Errorf("Render() missing %q", want)
		}
	}
}

func TestRenderOpenRCCreatesPIDDirectoryParentBeforeChild(t *testing.T) {
	manager := &Manager{Spec: testSpec(), Kind: OpenRC}
	definition, err := manager.Render()
	if err != nil {
		t.Fatal(err)
	}
	want := "checkpath -d -m 0755 '/var/run/casapps' '/var/run/casapps/casai' '/var/log/casapps/casai'"
	if !strings.Contains(definition, want) {
		t.Fatalf("OpenRC start_pre does not create the PID parent before its child: %s", definition)
	}
}

func TestInstallWritesThenEnablesAndStarts(t *testing.T) {
	r := &fakeRunner{}
	fs := newFakeFS()
	m := &Manager{Spec: testSpec(), Kind: Systemd, Runner: r, FS: fs}
	if e := m.Install(context.Background()); e != nil {
		t.Fatal(e)
	}
	if _, ok := fs.files[m.DefinitionPath()]; !ok {
		t.Fatal("service unit not written")
	}
	if len(r.calls) != 2 || r.calls[0][1] != "enable" || r.calls[1][1] != "start" {
		t.Fatalf("commands = %#v", r.calls)
	}
}

func TestRefreshInstalledRewritesOnlyChangedDefinitionAndReloadsSystemd(t *testing.T) {
	runner := &fakeRunner{}
	fs := newFakeFS()
	manager := &Manager{Spec: testSpec(), Kind: Systemd, Runner: runner, FS: fs}
	path := manager.DefinitionPath()
	fs.files[path] = 0644
	fs.data[path] = []byte("old definition")
	changed, err := manager.RefreshInstalled(context.Background())
	if err != nil || !changed {
		t.Fatalf("RefreshInstalled() = %t, %v", changed, err)
	}
	definition, _ := manager.Render()
	if string(fs.data[path]) != definition {
		t.Fatal("installed definition was not replaced with rendered content")
	}
	if len(runner.calls) != 1 || strings.Join(runner.calls[0], " ") != "systemctl daemon-reload" {
		t.Fatalf("reload calls = %#v", runner.calls)
	}
	changed, err = manager.RefreshInstalled(context.Background())
	if err != nil || changed || len(runner.calls) != 1 {
		t.Fatalf("unchanged refresh = %t, %v; calls = %#v", changed, err, runner.calls)
	}
}

func TestRefreshInstalledDoesNotInstallMissingOrReloadNonSystemd(t *testing.T) {
	runner := &fakeRunner{}
	fs := newFakeFS()
	manager := &Manager{Spec: testSpec(), Kind: OpenRC, Runner: runner, FS: fs}
	changed, err := manager.RefreshInstalled(context.Background())
	if err != nil || changed || len(runner.calls) != 0 {
		t.Fatalf("missing definition refresh = %t, %v; calls = %#v", changed, err, runner.calls)
	}
	path := manager.DefinitionPath()
	fs.files[path] = 0755
	fs.data[path] = []byte("old definition")
	changed, err = manager.RefreshInstalled(context.Background())
	if err != nil || !changed || len(runner.calls) != 0 {
		t.Fatalf("OpenRC refresh = %t, %v; calls = %#v", changed, err, runner.calls)
	}
}

func TestInstallOpenRCWritesEnablesAndStartsService(t *testing.T) {
	runner := &fakeRunner{}
	fs := newFakeFS()
	manager := &Manager{Spec: testSpec(), Kind: OpenRC, Runner: runner, FS: fs}
	if err := manager.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files[manager.DefinitionPath()]; !ok {
		t.Fatal("OpenRC service definition was not written")
	}
	if len(runner.calls) != 2 || runner.calls[0][0] != "rc-update" || runner.calls[1][0] != "rc-service" {
		t.Fatalf("OpenRC install commands = %#v, want enable then start", runner.calls)
	}
}

func TestInstallSupportsEveryServiceBackend(t *testing.T) {
	for _, kind := range []ManagerKind{UserSystemd, SysVinit, Runit, S6, BSDRCD, Launchd, LaunchAgent, WindowsService, TaskScheduler} {
		t.Run(string(kind), func(t *testing.T) {
			runner := &fakeRunner{}
			manager := &Manager{Spec: testSpec(), Runner: runner, FS: newFakeFS(), Kind: kind}
			if err := manager.Install(context.Background()); err != nil {
				t.Fatalf("Install() error = %v", err)
			}
			if len(runner.calls) == 0 {
				t.Fatal("Install() did not invoke the service manager")
			}
		})
	}
}

func TestUninstallStopsAndRemovesDefinitionButLeavesData(t *testing.T) {
	r := &fakeRunner{}
	fs := newFakeFS()
	m := &Manager{Spec: testSpec(), Kind: Systemd, Runner: r, FS: fs}
	fs.files[m.DefinitionPath()] = 0644
	fs.files[m.Spec.DataDir] = 0755
	if e := m.Uninstall(context.Background()); e != nil {
		t.Fatal(e)
	}
	if _, ok := fs.files[m.DefinitionPath()]; ok {
		t.Fatal("unit remains")
	}
	if _, ok := fs.files[m.Spec.DataDir]; !ok {
		t.Fatal("uninstall removed app data")
	}
}

func TestPublicOperationsUseManagerCommands(t *testing.T) {
	for _, tc := range []struct {
		kind ManagerKind
		want string
	}{
		{Systemd, "systemctl"},
		{OpenRC, "rc-service"},
		{SysVinit, "/etc/init.d/casai"},
		{Launchd, "launchctl"},
		{WindowsService, "sc.exe"},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			r := &fakeRunner{}
			m := &Manager{Spec: testSpec(), Kind: tc.kind, Runner: r, FS: newFakeFS()}
			if err := m.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(r.calls) == 0 || r.calls[0][0] != tc.want {
				t.Fatalf("start calls = %#v, want command %q", r.calls, tc.want)
			}
		})
	}
}

func TestPublicOperationReturnsRunnerFailure(t *testing.T) {
	r := &fakeRunner{fail: "systemctl"}
	m := &Manager{Spec: testSpec(), Kind: Systemd, Runner: r, FS: newFakeFS()}
	if err := m.Restart(context.Background()); err == nil {
		t.Fatal("Restart() must return command failure")
	}
}

func TestSelectIDUsesMatchingFreeIDsAndPlatformRange(t *testing.T) {
	used := map[int]bool{899: true, 898: true}
	id, e := SelectID("linux", used, map[int]bool{})
	if e != nil || id != 897 {
		t.Fatalf("SelectID() = %d, %v", id, e)
	}
	usedMac := map[int]bool{}
	id, e = SelectID("darwin", usedMac, map[int]bool{})
	if e != nil || id != 399 {
		t.Fatalf("macOS SelectID() = %d, %v", id, e)
	}
}

func TestPlanAccountRejectsHumanIdentity(t *testing.T) {
	_, e := PlanAccount("linux", "casai", "/var/lib/casapps/casai", "/bin/bash", 1000, 1000, nil, nil)
	if e == nil {
		t.Fatal("expected human account conflict")
	}
}

func TestManagerActionCoversServiceBackends(t *testing.T) {
	for _, kind := range []ManagerKind{Systemd, UserSystemd, OpenRC, SysVinit, Runit, S6, BSDRCD, Launchd, LaunchAgent, WindowsService, TaskScheduler} {
		t.Run(string(kind), func(t *testing.T) {
			runner := &fakeRunner{}
			fs := newFakeFS()
			manager := &Manager{Spec: testSpec(), Kind: kind, Runner: runner, FS: fs}
			if kind != WindowsService && kind != TaskScheduler {
				fs.files[manager.DefinitionPath()] = 0644
			}
			for _, action := range []string{"start", "stop", "restart", "reload", "status"} {
				_, err := manager.Action(context.Background(), action)
				if (kind == Launchd || kind == LaunchAgent || kind == TaskScheduler) && action == "restart" {
					if err == nil {
						t.Errorf("%s unexpectedly supports %s", kind, action)
					}
					continue
				}
				if err != nil {
					t.Errorf("Action(%s) failed: %v", action, err)
				}
			}
			if _, err := manager.Action(context.Background(), "unknown"); err == nil {
				t.Fatal("unsupported service action succeeded")
			}
		})
	}
}

func TestUninstallAllRequiresConfirmationAndRemovesNamedPaths(t *testing.T) {
	runner := &fakeRunner{}
	fs := newFakeFS()
	manager := &Manager{Spec: testSpec(), Kind: Systemd, Runner: runner, FS: fs}
	if err := manager.UninstallAll(context.Background(), false, Account{}); err == nil {
		t.Fatal("unconfirmed uninstall succeeded")
	}
	for _, path := range []string{manager.Spec.ConfigDir, manager.Spec.DataDir, manager.Spec.CacheDir, manager.Spec.LogDir, manager.Spec.BackupDir, manager.Spec.PIDDir} {
		fs.files[path] = 0700
	}
	if err := manager.UninstallAll(context.Background(), true, Account{}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{manager.Spec.ConfigDir, manager.Spec.DataDir, manager.Spec.CacheDir, manager.Spec.LogDir, manager.Spec.BackupDir, manager.Spec.PIDDir} {
		if _, ok := fs.files[path]; ok {
			t.Errorf("uninstall retained %s", path)
		}
	}
}

func TestUninstallAllRemovesOnlyCreatedServiceAccount(t *testing.T) {
	runner := &fakeRunner{}
	manager := &Manager{Spec: testSpec(), Kind: Systemd, Runner: runner, FS: newFakeFS()}
	account := Account{Name: "casai", Group: "casai", Created: true}
	if err := manager.UninstallAll(context.Background(), true, account); err != nil {
		t.Fatal(err)
	}
	commands := make([]string, 0, len(runner.calls))
	for _, call := range runner.calls {
		commands = append(commands, call[0])
	}
	if !strings.Contains(strings.Join(commands, ","), "userdel") || !strings.Contains(strings.Join(commands, ","), "groupdel") {
		t.Fatalf("created service account cleanup commands = %#v", runner.calls)
	}
}

func TestDisableAndUninstallCoverManagerCleanup(t *testing.T) {
	t.Setenv("UID", "1000")
	for _, kind := range []ManagerKind{Systemd, UserSystemd, OpenRC, SysVinit, Runit, S6, BSDRCD, Launchd, LaunchAgent, WindowsService, TaskScheduler} {
		t.Run(string(kind), func(t *testing.T) {
			runner := &fakeRunner{}
			fs := newFakeFS()
			manager := &Manager{Spec: testSpec(), Kind: kind, Runner: runner, FS: fs}
			fs.files[manager.DefinitionPath()] = 0600
			if err := manager.Disable(context.Background()); err != nil {
				t.Fatalf("Disable(): %v", err)
			}
			if err := manager.Uninstall(context.Background()); err != nil {
				t.Fatalf("Uninstall(): %v", err)
			}
			if kind != Runit && kind != S6 && kind != WindowsService && kind != TaskScheduler {
				if _, exists := fs.files[manager.DefinitionPath()]; exists {
					t.Errorf("service definition remains after uninstall: %s", manager.DefinitionPath())
				}
			}
		})
	}
}

func TestRenderSupportsEveryServiceManager(t *testing.T) {
	for _, kind := range []ManagerKind{Systemd, UserSystemd, OpenRC, SysVinit, Runit, S6, BSDRCD, Launchd, LaunchAgent, WindowsService, TaskScheduler} {
		t.Run(string(kind), func(t *testing.T) {
			manager := &Manager{Spec: testSpec(), Kind: kind}
			definition, err := manager.Render()
			if err != nil || strings.TrimSpace(definition) == "" {
				t.Fatalf("Render() = (%q, %v)", definition, err)
			}
		})
	}
}
