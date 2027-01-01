//go:build darwin || freebsd || openbsd || netbsd

package server

import (
	"os/exec"
	"reflect"
	"testing"
)

func TestSystemWebChildArgumentsForwardOnlyExplicitStartupOverrides(t *testing.T) {
	overrides := startupOverrides{
		configDir:  "/Library/Application Support/casapps/casai",
		address:    "127.0.0.1",
		port:       "8443",
		dataDir:    "/custom/data",
		cacheDir:   "/custom/cache",
		logDir:     "/custom/log",
		backupDir:  "/custom/backup",
		addressSet: true,
		portSet:    true,
		dataSet:    true,
		cacheSet:   true,
		logSet:     true,
		backupSet:  true,
	}
	want := []string{
		"--server", "system", "--config", "/Library/Application Support/casapps/casai",
		"--address", "127.0.0.1", "--port", "8443", "--data", "/custom/data",
		"--cache", "/custom/cache", "--log", "/custom/log", "--backup", "/custom/backup",
	}
	if got := systemWebChildArguments(overrides); !reflect.DeepEqual(got, want) {
		t.Fatalf("system web child args = %#v, want %#v", got, want)
	}
}

func TestSystemWebChildArgumentsDoNotForwardUnsetOverrides(t *testing.T) {
	overrides := startupOverrides{configDir: "/etc/casapps/casai", address: "0.0.0.0", port: "8080"}
	want := []string{"--server", "system", "--config", "/etc/casapps/casai"}
	if got := systemWebChildArguments(overrides); !reflect.DeepEqual(got, want) {
		t.Fatalf("system web child args = %#v, want only system/config arguments %#v", got, want)
	}
}

func TestSystemWebChildUsesDedicatedUIDGIDAndSupplementaryGroups(t *testing.T) {
	command := exec.Command("casai")
	if err := configureUnixSystemWebChildIdentity(command, "200", "200", []string{"200", "202"}); err != nil {
		t.Fatal(err)
	}
	credential := command.SysProcAttr.Credential
	if credential == nil || credential.Uid != 200 || credential.Gid != 200 || !reflect.DeepEqual(credential.Groups, []uint32{200, 202}) {
		t.Fatalf("child credentials = %#v, want UID/GID 200 and groups [200 202]", credential)
	}
}

func TestSystemWebChildRejectsRootOrMalformedIdentity(t *testing.T) {
	for _, test := range []struct {
		name   string
		uid    string
		gid    string
		groups []string
	}{
		{name: "root uid", uid: "0", gid: "200", groups: []string{"200"}},
		{name: "root gid", uid: "200", gid: "0", groups: []string{"200"}},
		{name: "root supplementary group", uid: "200", gid: "200", groups: []string{"200", "0"}},
		{name: "invalid uid", uid: "bad", gid: "200", groups: []string{"200"}},
		{name: "invalid supplementary group", uid: "200", gid: "200", groups: []string{"bad"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			command := exec.Command("casai")
			if err := configureUnixSystemWebChildIdentity(command, test.uid, test.gid, test.groups); err == nil {
				t.Fatal("invalid service identity was accepted")
			}
		})
	}
}
