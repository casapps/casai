package platform

// DisplayBackend identifies a native Linux/BSD display protocol.
type DisplayBackend string

const (
	DisplayWayland DisplayBackend = "wayland"
	DisplayX11     DisplayBackend = "x11"
)

// DisplayCandidates returns available backends in connection-attempt order.
// Wayland is preferred when its display is set, and X11 remains the fallback.
func DisplayCandidates(getenv func(string) string) []DisplayBackend {
	var candidates []DisplayBackend
	if getenv("WAYLAND_DISPLAY") != "" {
		candidates = append(candidates, DisplayWayland)
	}
	if getenv("DISPLAY") != "" {
		candidates = append(candidates, DisplayX11)
	}
	return candidates
}
