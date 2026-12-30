package server

import (
	"reflect"
	"testing"
)

func TestParseUpdateCommand(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		wantAction string
		wantArgs   []string
	}{
		{name: "check", args: []string{"--update", "check"}, wantAction: "check"},
		{name: "inline check", args: []string{"--update=check", "--server", "system"}, wantAction: "check", wantArgs: []string{"--server", "system"}},
		{name: "install", args: []string{"--update", "yes", "--server", "user"}, wantAction: "yes", wantArgs: []string{"--server", "user"}},
		{name: "branch", args: []string{"--update", "branch", "beta", "--server", "system"}, wantAction: "branch=beta", wantArgs: []string{"--server", "system"}},
		{name: "inline branch", args: []string{"--update=branch", "devel", "--server", "system"}, wantAction: "branch=devel", wantArgs: []string{"--server", "system"}},
		{name: "help", args: []string{"--update", "--help"}, wantAction: "help"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			action, remaining, err := parseUpdateCommand(test.args)
			if err != nil {
				t.Fatal(err)
			}
			if action != test.wantAction {
				t.Fatalf("action = %q, want %q", action, test.wantAction)
			}
			if !reflect.DeepEqual(remaining, test.wantArgs) {
				t.Fatalf("remaining = %#v, want %#v", remaining, test.wantArgs)
			}
		})
	}
}
