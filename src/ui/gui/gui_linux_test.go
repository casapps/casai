//go:build linux

package gui

import (
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"os"
	"testing"

	"github.com/gogpu/gpucontext"
	"github.com/gogpu/ui/app"
)

func TestX11ImageDataUsesNativePixelOrder(t *testing.T) {
	frame := image.NewRGBA(image.Rect(0, 0, 1, 1))
	frame.Pix = []byte{0x11, 0x22, 0x33, 0xff}
	data, err := x11ImageData(frame, 24)
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{0x33, 0x22, 0x11, 0}
	if len(data) != len(want) {
		t.Fatalf("pixel bytes length = %d, want %d", len(data), len(want))
	}
	for index := range want {
		if data[index] != want[index] {
			t.Errorf("pixel byte %d = %#x, want %#x", index, data[index], want[index])
		}
	}
}

func TestX11ImageDataRejectsUnsupportedDepth(t *testing.T) {
	if _, err := x11ImageData(image.NewRGBA(image.Rect(0, 0, 1, 1)), 16); err == nil {
		t.Fatal("16-bit X11 visuals must be rejected instead of drawing corrupted pixels")
	}
}

func TestX11RowsPerRequestStaysWithinProtocolLimit(t *testing.T) {
	rows, err := x11RowsPerRequest(1000, 65536)
	if err != nil {
		t.Fatal(err)
	}
	if rows != 16 || rows*1000*4+64 > 65536 {
		t.Fatalf("rows per X11 request = %d, exceeds the maximum request size", rows)
	}
	for _, test := range []struct {
		width, maxBytes int
	}{
		{width: 0, maxBytes: 65536},
		{width: 1, maxBytes: 64},
		{width: 1000, maxBytes: 4063},
	} {
		if _, err := x11RowsPerRequest(test.width, test.maxBytes); err == nil {
			t.Errorf("x11RowsPerRequest(%d, %d) unexpectedly succeeded", test.width, test.maxBytes)
		}
	}
}

func TestWaylandFailureClosesHostAndPreservesFirstError(t *testing.T) {
	host := newLinuxHost()
	window := &waylandWindow{host: host}
	want := errors.New("Wayland frame failed")
	window.fail(want)
	window.fail(errors.New("secondary failure"))
	select {
	case <-host.closed:
	default:
		t.Fatal("Wayland failure did not close the host")
	}
	if !errors.Is(window.runErr, want) {
		t.Fatalf("stored Wayland error = %v, want first failure %v", window.runErr, want)
	}
}

func TestWaylandDispatchIgnoresEOFAfterNormalClose(t *testing.T) {
	host := newLinuxHost()
	host.Close()
	window := &waylandWindow{host: host}
	window.failDispatch(errors.New("closed display"))
	if window.runErr != nil {
		t.Fatalf("normal Wayland shutdown stored an error: %v", window.runErr)
	}
}

func TestWaylandBindRequestUsesUnpaddedStringLength(t *testing.T) {
	request, err := waylandBindRequest(2, 7, "wl_compositor", 6, 9)
	if err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(request[4:8]); got != uint32(len(request)<<16) {
		t.Fatalf("request header = %#x, want size %d", got, len(request))
	}
	if got := binary.LittleEndian.Uint32(request[12:16]); got != uint32(len("wl_compositor")+1) {
		t.Fatalf("interface wire length = %d, want %d", got, len("wl_compositor")+1)
	}
	if got := string(request[16:29]); got != "wl_compositor" {
		t.Fatalf("interface = %q", got)
	}
	if request[29] != 0 || request[30] != 0 || request[31] != 0 {
		t.Fatalf("interface padding is not zero terminated: %v", request[29:32])
	}
	if binary.LittleEndian.Uint32(request[32:36]) != 6 || binary.LittleEndian.Uint32(request[36:40]) != 9 {
		t.Fatalf("version/object IDs = %d/%d", binary.LittleEndian.Uint32(request[32:36]), binary.LittleEndian.Uint32(request[36:40]))
	}
	if _, err := waylandBindRequest(2, 7, "bad\x00interface", 6, 9); err == nil {
		t.Fatal("Wayland bind accepted an embedded NUL")
	}
}

func TestWaylandStringRequestUsesUnpaddedStringLength(t *testing.T) {
	request, err := waylandStringRequest(12, 2, "casai")
	if err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(request[4:8]); got != uint32(len(request)<<16)|2 {
		t.Fatalf("request header = %#x, want size %d and opcode 2", got, len(request))
	}
	if got := binary.LittleEndian.Uint32(request[8:12]); got != 6 {
		t.Fatalf("string wire length = %d, want 6", got)
	}
	if string(request[12:17]) != "casai" || request[17] != 0 || request[18] != 0 || request[19] != 0 {
		t.Fatalf("string data/padding = %v", request[12:20])
	}
	for _, test := range []struct {
		opcode uint16
		value  string
	}{{opcode: 1, value: "title"}, {opcode: 2, value: "bad\x00title"}} {
		if _, err := waylandStringRequest(12, test.opcode, test.value); err == nil {
			t.Errorf("Wayland string request accepted opcode=%d value=%q", test.opcode, test.value)
		}
	}
}

func TestLinuxHostLifecycleAndThemeCallbacks(t *testing.T) {
	host := newLinuxHost()
	if width, height := host.Size(); width != linuxWindowWidth || height != linuxWindowHeight {
		t.Fatalf("initial size = %dx%d", width, height)
	}
	if host.ScaleFactor() != 1 || host.EventSource() != &host.events {
		t.Fatal("host scale factor or event source is invalid")
	}
	host.RequestRedraw()
	host.RequestRedraw()
	if len(host.redraw) != 1 {
		t.Fatalf("redraw queue length = %d, want coalesced event", len(host.redraw))
	}
	host.Close()
	host.Close()
	select {
	case <-host.closed:
	default:
		t.Fatal("host close signal was not published")
	}

	changed := 0
	stop := host.WatchTheme(func(bool) { changed++ })
	host.checkTheme()
	if changed != 0 {
		t.Fatalf("unchanged theme emitted %d callbacks", changed)
	}
	stop()
	host.checkTheme()
	if changed != 0 {
		t.Fatalf("stopped theme watcher emitted %d callbacks", changed)
	}
}

func TestLinuxEventSourceDispatchesRegisteredCallbacks(t *testing.T) {
	events := &linuxEventSource{}
	var pressed, released gpucontext.KeyEvent
	var text string
	var mouseX, mouseY, scrollX, scrollY float64
	var button gpucontext.MouseButton
	var resizedWidth, resizedHeight int
	var focused bool
	var imeStarted, imeUpdated, imeEnded int
	events.OnKeyPress(func(value gpucontext.KeyEvent) { pressed = value })
	events.OnKeyRelease(func(value gpucontext.KeyEvent) { released = value })
	events.OnTextInput(func(value string) { text = value })
	events.OnMouseMove(func(x, y float64) { mouseX, mouseY = x, y })
	events.OnMousePress(func(value gpucontext.MouseButton, x, y float64) { button, mouseX, mouseY = value, x, y })
	events.OnMouseRelease(func(value gpucontext.MouseButton, x, y float64) { button, mouseX, mouseY = value, x, y })
	events.OnScroll(func(x, y float64) { scrollX, scrollY = x, y })
	events.OnResize(func(width, height int) { resizedWidth, resizedHeight = width, height })
	events.OnFocus(func(value bool) { focused = value })
	events.OnIMECompositionStart(func() { imeStarted++ })
	events.OnIMECompositionUpdate(func(gpucontext.IMEState) { imeUpdated++ })
	events.OnIMECompositionEnd(func(string) { imeEnded++ })

	events.key(true, gpucontext.KeyA, "a", gpucontext.ModShift)
	events.key(false, gpucontext.KeyA, "", gpucontext.ModControl)
	events.mouseMove(2, 3)
	events.mousePress(gpucontext.MouseButtonRight, 4, 5)
	events.mouseRelease(gpucontext.MouseButtonRight, 6, 7)
	events.scroll(8, 9)
	events.resize(10, 11)
	events.focus(true)
	events.OnIMECompositionStart(func() { imeStarted++ })
	events.onIMEStart()
	events.onIMEUpdate(gpucontext.IMEState{})
	events.onIMEEnd("")

	if pressed.Key != gpucontext.KeyA || !pressed.Pressed || pressed.LayoutText != "a" || text != "a" {
		t.Fatalf("press event = %+v, text = %q", pressed, text)
	}
	if released.Key != gpucontext.KeyA || released.Pressed || released.Mods != gpucontext.ModControl {
		t.Fatalf("release event = %+v", released)
	}
	if mouseX != 6 || mouseY != 7 || button != gpucontext.MouseButtonRight || scrollX != 8 || scrollY != 9 {
		t.Fatalf("pointer state = (%v,%v), button=%v, scroll=(%v,%v)", mouseX, mouseY, button, scrollX, scrollY)
	}
	if resizedWidth != 10 || resizedHeight != 11 || !focused || imeStarted != 1 || imeUpdated != 1 || imeEnded != 1 {
		t.Fatalf("other events: size=%dx%d focus=%t ime=%d/%d/%d", resizedWidth, resizedHeight, focused, imeStarted, imeUpdated, imeEnded)
	}
}

func TestX11MappingAndRGBAConversion(t *testing.T) {
	mods := x11Modifiers(1 | 4 | 8 | 64)
	if mods != gpucontext.ModShift|gpucontext.ModControl|gpucontext.ModAlt|gpucontext.ModSuper {
		t.Fatalf("x11Modifiers() = %v", mods)
	}
	for detail, want := range map[byte]gpucontext.MouseButton{
		1: gpucontext.MouseButtonLeft, 2: gpucontext.MouseButtonMiddle,
		3: gpucontext.MouseButtonRight, 8: gpucontext.MouseButton4,
		9: gpucontext.MouseButton5, 10: gpucontext.MouseButtonLeft,
	} {
		if got := x11MouseButton(detail); got != want {
			t.Errorf("x11MouseButton(%d) = %v, want %v", detail, got, want)
		}
	}
	converted := rgbaFrameImage(image.NewGray(image.Rect(0, 0, 1, 1)))
	if got := converted.RGBAAt(0, 0); got != (color.RGBA{A: 255}) {
		t.Fatalf("converted blank pixel = %+v", got)
	}
}

type launchGUIHost struct {
	*linuxHost
	appRan bool
}

func (host *launchGUIHost) Run(uiApp *app.App) error {
	host.appRan = uiApp != nil
	if err := os.Setenv("GTK_THEME", "Adwaita:dark"); err != nil {
		return err
	}
	host.checkTheme()
	return nil
}

type launchGUIConversation struct{}

func (launchGUIConversation) Send(context.Context, string) (string, error) { return "answer", nil }

func TestLaunchGUIBuildsClientAndTracksSystemTheme(t *testing.T) {
	t.Setenv("DISPLAY", ":test")
	t.Setenv("GTK_THEME", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("SSH_CLIENT", "")
	t.Setenv("MOSH_CONNECTION", "")
	host := &launchGUIHost{linuxHost: newLinuxHost()}
	err := launchGUI(context.Background(), launchGUIConversation{}, "system", nil, nil, ".", "en", host)
	if err != nil {
		t.Fatalf("launchGUI() error = %v", err)
	}
	if !host.appRan || host.lastDark != true {
		t.Fatalf("GUI run/theme state = appRan:%t dark:%t", host.appRan, host.lastDark)
	}
}

func TestLaunchGUIRequiresAgentOrWorkspace(t *testing.T) {
	host := &launchGUIHost{linuxHost: newLinuxHost()}
	if err := launchGUI(context.Background(), nil, "dark", nil, nil, ".", "en", host); err == nil {
		t.Fatal("launchGUI() accepted a request with no agent or workspace")
	}
	if host.appRan {
		t.Fatal("GUI host ran after configuration validation failed")
	}
}

func TestSafeGUITextReplacesUnsafeControls(t *testing.T) {
	if got := safeGUIText("line\r\n\t\x00done"); got != "line�\n\t�done" {
		t.Fatalf("safeGUIText() = %q", got)
	}
}
