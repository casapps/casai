package platform

import (
	"reflect"
	"testing"
)

func TestDisplayCandidates(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want []DisplayBackend
	}{
		{name: "Wayland preferred with X11 fallback", env: map[string]string{"WAYLAND_DISPLAY": "wayland-0", "DISPLAY": ":0"}, want: []DisplayBackend{DisplayWayland, DisplayX11}},
		{name: "Wayland only", env: map[string]string{"WAYLAND_DISPLAY": "wayland-0"}, want: []DisplayBackend{DisplayWayland}},
		{name: "X11 only", env: map[string]string{"DISPLAY": ":0"}, want: []DisplayBackend{DisplayX11}},
		{name: "headless", env: map[string]string{}, want: nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := DisplayCandidates(func(key string) string { return test.env[key] })
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("DisplayCandidates() = %#v, want %#v", got, test.want)
			}
		})
	}
}
