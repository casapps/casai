package config

import (
	"reflect"
	"testing"
)

func TestLoadCopiesArgumentsAndResolvesUserPaths(t *testing.T) {
	args := []string{"--server", "--port=8123"}
	loaded, err := Load(args)
	if err != nil {
		t.Fatal(err)
	}
	args[0] = "changed"
	if !reflect.DeepEqual(loaded.Args, []string{"--server", "--port=8123"}) {
		t.Fatalf("Load() args = %v", loaded.Args)
	}
	if loaded.CLIPaths.ConfigFile == "" || loaded.Values == nil || loaded.Sections["server"] == nil {
		t.Fatalf("Load() omitted paths or defaults: %+v", loaded)
	}
	if !reflect.DeepEqual(loaded.Flags["port"], []string{"8123"}) {
		t.Fatalf("Load() flags = %v", loaded.Flags)
	}
	if !loaded.HasArgument("--port") || loaded.HasArgument("--server-mode") {
		t.Fatal("HasArgument() did not match an exact flag or its value form")
	}
}

func TestLoadSystemServerDoesNotRequireUserHome(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")

	loaded, err := Load([]string{"--server", "system"})
	if err != nil {
		t.Fatalf("Load() with system server arguments failed without a user home: %v", err)
	}
	if loaded.CLIPaths.ConfigDir != "" {
		t.Fatalf("system server resolved user CLI paths: %+v", loaded.CLIPaths)
	}
}
