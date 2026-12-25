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
			got, err := DirectoriesFor(test.goos, `/Users/alice`, test.privileged, test.container,
				`C:\ProgramData`, `C:\Users\alice\AppData\Roaming`, `C:\Users\alice\AppData\Local`,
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

func TestDirectoriesForRejectsUnsafeNames(t *testing.T) {
	if _, err := DirectoriesFor("linux", "/home/alice", false, false, "", "", "", "../outside", "casai", "casai"); err == nil {
		t.Fatal("unsafe organization path was accepted")
	}
	if _, err := DirectoriesFor("linux", "/home/alice", false, false, "", "", "", "casapps", "casai", "bad/name"); err == nil {
		t.Fatal("unsafe project path was accepted")
	}
}
