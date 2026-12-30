package config

import (
	"reflect"
	"testing"
)

func TestDirectoriesForLinuxUserAndSystem(t *testing.T) {
	userPaths, err := DirectoriesFor("linux", "/home/alice", false, false, "", "", "", "casapps", "casai", "casai")
	if err != nil {
		t.Fatal(err)
	}
	wantUser := Directories{
		Config: "/home/alice/.config/casapps/casai",
		Data:   "/home/alice/.local/share/casapps/casai",
		Cache:  "/home/alice/.cache/casapps/casai",
		Log:    "/home/alice/.local/log/casapps/casai",
		Backup: "/home/alice/.local/share/Backups/casapps/casai",
	}
	if !reflect.DeepEqual(userPaths, wantUser) {
		t.Fatalf("user directories = %#v, want %#v", userPaths, wantUser)
	}

	systemPaths, err := DirectoriesFor("linux", "/root", true, false, "", "", "", "casapps", "casai", "casai")
	if err != nil {
		t.Fatal(err)
	}
	wantSystem := Directories{
		Config: "/etc/casapps/casai",
		Data:   "/var/lib/casapps/casai",
		Cache:  "/var/cache/casapps/casai",
		Log:    "/var/log/casapps/casai",
		Backup: "/mnt/Backups/casapps/casai",
	}
	if !reflect.DeepEqual(systemPaths, wantSystem) {
		t.Fatalf("system directories = %#v, want %#v", systemPaths, wantSystem)
	}
}

func TestDirectoriesForRootUserScope(t *testing.T) {
	paths, err := DirectoriesFor("linux", "/root", false, false, "", "", "", "casapps", "casai", "casai")
	if err != nil {
		t.Fatal(err)
	}
	want := Directories{
		Config: "/root/.config/casapps/casai",
		Data:   "/root/.local/share/casapps/casai",
		Cache:  "/root/.cache/casapps/casai",
		Log:    "/root/.local/log/casapps/casai",
		Backup: "/root/.local/share/Backups/casapps/casai",
	}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("root user directories = %#v, want %#v", paths, want)
	}
}

func TestDirectoriesForPlatformAndContainer(t *testing.T) {
	tests := []struct {
		name       string
		goos       string
		privileged bool
		container  bool
		want       Directories
	}{
		{
			name: "macOS user",
			goos: "darwin",
			want: Directories{
				Config: "/Users/alice/Library/Application Support/casapps/casai",
				Data:   "/Users/alice/Library/Application Support/casapps/casai",
				Cache:  "/Users/alice/Library/Caches/casapps/casai",
				Log:    "/Users/alice/Library/Logs/casapps/casai",
				Backup: "/Users/alice/Library/Backups/casapps/casai",
			},
		},
		{
			name:       "macOS system",
			goos:       "darwin",
			privileged: true,
			want: Directories{
				Config: "/Library/Application Support/casapps/casai",
				Data:   "/Library/Application Support/casapps/casai/data",
				Cache:  "/Library/Caches/casapps/casai",
				Log:    "/Library/Logs/casapps/casai",
				Backup: "/Library/Backups/casapps/casai",
			},
		},
		{
			name: "Windows user",
			goos: "windows",
			want: Directories{
				Config: `C:\Users\alice\AppData\Roaming\casapps\casai`,
				Data:   `C:\Users\alice\AppData\Local\casapps\casai`,
				Cache:  `C:\Users\alice\AppData\Local\casapps\casai\cache`,
				Log:    `C:\Users\alice\AppData\Local\casapps\casai\logs`,
				Backup: `C:\Users\alice\AppData\Local\Backups\casapps\casai`,
			},
		},
		{
			name:      "container names use project name",
			goos:      "linux",
			container: true,
			want: Directories{
				Config: "/config/casai",
				Data:   "/data/casai",
				Cache:  "/data/casai/cache",
				Log:    "/data/log/casai",
				Backup: "/data/backups/casai",
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			programData, appData, localAppData := `C:\ProgramData`, `C:\Users\alice\AppData\Roaming`, `C:\Users\alice\AppData\Local`
			if test.container {
				programData, appData, localAppData = "", "", ""
			}
			got, err := DirectoriesFor(test.goos, `/Users/alice`, test.privileged, test.container,
				programData, appData, localAppData,
				"casapps", "casai", "casai")
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("directories = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestDirectoriesForRejectsMissingPlatformBasePaths(t *testing.T) {
	tests := []struct {
		name       string
		goos       string
		privileged bool
		home       string
		program    string
		app        string
		local      string
	}{
		{name: "Linux user home", goos: "linux", home: "relative"},
		{name: "macOS user home", goos: "darwin"},
		{name: "Windows system ProgramData", goos: "windows", privileged: true, program: "relative"},
		{name: "Windows user AppData", goos: "windows", app: "", local: `C:\Users\alice\AppData\Local`},
		{name: "Windows user LocalAppData", goos: "windows", app: `C:\Users\alice\AppData\Roaming`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := DirectoriesFor(test.goos, test.home, test.privileged, false,
				test.program, test.app, test.local, "casapps", "casai", "casai"); err == nil {
				t.Fatal("missing or relative platform base path was accepted")
			}
		})
	}
}

func TestDirectoriesForRejectsUnsafeNames(t *testing.T) {
	if _, err := DirectoriesFor("linux", "/home/alice", false, false, "", "", "", "../outside", "casai", "casai"); err == nil {
		t.Fatal("unsafe organization path was accepted")
	}
	if _, err := DirectoriesFor("linux", "/home/alice", false, false, "", "", "", "casapps", "casai", "bad/name"); err == nil {
		t.Fatal("unsafe project path was accepted")
	}
}
