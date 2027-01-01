//go:build darwin || freebsd || linux || netbsd || openbsd

package server

import (
	"reflect"
	"testing"
)

func TestDaemonChildArgs(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "defaults to user server and removes daemon flag",
			args: []string{"--daemon", "--port", "8080"},
			want: []string{"--server", "user", "--port", "8080"},
		},
		{
			name: "preserves explicit user server",
			args: []string{"--daemon", "--server", "user", "--config", "/etc/casai"},
			want: []string{"--server", "user", "--config", "/etc/casai"},
		},
		{
			name: "preserves explicit system server",
			args: []string{"--daemon", "--server=system", "--port=8080"},
			want: []string{"--server=system", "--port=8080"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := daemonChildArgs(test.args); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("daemonChildArgs(%v) = %v, want %v", test.args, got, test.want)
			}
		})
	}
}
