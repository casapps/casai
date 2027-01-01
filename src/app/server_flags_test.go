package app

import "testing"

func TestHasServerStartupFlag(t *testing.T) {
	for _, args := range [][]string{
		{"--status"}, {"--daemon"}, {"--mode", "debug"}, {"--config=/tmp/casai"}, {"--baseurl", "/app"},
	} {
		if !hasServerStartupFlag(args) {
			t.Errorf("hasServerStartupFlag(%q) = false", args)
		}
	}
	for _, args := range [][]string{{"--debug"}, {"--color", "on"}, {"ask", "hello"}, {"--server", "user"}} {
		if hasServerStartupFlag(args) {
			t.Errorf("hasServerStartupFlag(%q) = true", args)
		}
	}
}
