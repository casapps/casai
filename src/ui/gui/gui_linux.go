//go:build linux

package gui

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gogpu/gg"
	"github.com/gogpu/gpucontext"
	"github.com/gogpu/ui/app"
	"github.com/gogpu/ui/render"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"

	appcore "github.com/casapps/casai/src/app"
	"github.com/casapps/casai/src/common/display"
	"github.com/casapps/casai/src/ui/tui"
)

const linuxWindowWidth = 1000
const linuxWindowHeight = 720

type linuxHost struct {
	gpucontext.NullPlatformProvider
	mu           sync.RWMutex
	width        int
	height       int
	redraw       chan struct{}
	closed       chan struct{}
	closeOnce    sync.Once
	events       linuxEventSource
	themeMu      sync.Mutex
	themeChanged func(bool)
	lastDark     bool
}

func newLinuxHost() *linuxHost {
	return &linuxHost{width: linuxWindowWidth, height: linuxWindowHeight, redraw: make(chan struct{}, 1), closed: make(chan struct{}), events: linuxEventSource{}}
}

func IsGUICompiled() bool { return true }

func IsGUIAvailable() bool {
	environment := display.DetectDisplayEnv()
	return environment.HasDisplay && !environment.IsSSH && !environment.IsMosh
}

func LaunchGUI(ctx context.Context, conversation tui.Conversation, themeName string, approval *ApprovalBroker, openWorkspace tui.WorkspaceOpener, initialPath, languageCode string, instanceManagers ...*appcore.LocalInstances) error {
	if ctx == nil {
		ctx = context.Background()
	}
	host := newLinuxHost()
	stop := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			host.Close()
		case <-stop:
		}
	}()
	defer close(stop)
	defer host.Close()
	return launchGUI(ctx, conversation, themeName, approval, openWorkspace, initialPath, languageCode, host, instanceManagers...)
}

func (host *linuxHost) Close() {
	host.closeOnce.Do(func() { close(host.closed) })
}

func (host *linuxHost) Size() (int, int) {
	host.mu.RLock()
	defer host.mu.RUnlock()
	return host.width, host.height
}

func (host *linuxHost) ScaleFactor() float64 { return 1 }

func (host *linuxHost) DarkMode() bool {
	if theme := strings.ToLower(os.Getenv("GTK_THEME")); theme != "" {
		return strings.Contains(theme, "dark")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	for _, path := range []string{home + "/.config/gtk-4.0/settings.ini", home + "/.config/gtk-3.0/settings.ini"} {
		settings, readErr := os.ReadFile(path)
		if readErr == nil {
			value := strings.ToLower(string(settings))
			if strings.Contains(value, "gtk-application-prefer-dark-theme=true") || strings.Contains(value, "gtk-application-prefer-dark-theme=1") {
				return true
			}
		}
	}
	return false
}

func (host *linuxHost) RequestRedraw() {
	select {
	case host.redraw <- struct{}{}:
	default:
	}
}

func (host *linuxHost) EventSource() gpucontext.EventSource { return &host.events }

func (host *linuxHost) WatchTheme(changed func(bool)) func() {
	host.themeMu.Lock()
	host.themeChanged = changed
	host.lastDark = host.DarkMode()
	host.themeMu.Unlock()
	return func() {
		host.themeMu.Lock()
		host.themeChanged = nil
		host.themeMu.Unlock()
	}
}

func (host *linuxHost) checkTheme() {
	dark := host.DarkMode()
	host.themeMu.Lock()
	changed := host.themeChanged
	if dark == host.lastDark || changed == nil {
		host.themeMu.Unlock()
		return
	}
	host.lastDark = dark
	host.themeMu.Unlock()
	changed(dark)
}

func (host *linuxHost) Run(uiApp *app.App) error {
	if strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != "" {
		if err := host.runWayland(uiApp); err == nil {
			return nil
		} else if strings.TrimSpace(os.Getenv("DISPLAY")) == "" {
			return err
		}
	}
	return host.runX11(uiApp)
}

func (host *linuxHost) runX11(uiApp *app.App) error {
	connection, err := xgb.NewConn()
	if err != nil {
		return fmt.Errorf("connect to X11: %w", err)
	}
	defer connection.Close()
	setup := xproto.Setup(connection)
	screen := setup.DefaultScreen(connection)
	window, err := xproto.NewWindowId(connection)
	if err != nil {
		return fmt.Errorf("allocate X11 window: %w", err)
	}
	gc, err := xproto.NewGcontextId(connection)
	if err != nil {
		return fmt.Errorf("allocate X11 graphics context: %w", err)
	}
	mask := uint32(xproto.CwBackPixel | xproto.CwEventMask)
	values := []uint32{screen.WhitePixel, xproto.EventMaskExposure | xproto.EventMaskStructureNotify | xproto.EventMaskKeyPress | xproto.EventMaskKeyRelease | xproto.EventMaskButtonPress | xproto.EventMaskButtonRelease | xproto.EventMaskPointerMotion | xproto.EventMaskFocusChange}
	if err := xproto.CreateWindowChecked(connection, screen.RootDepth, window, screen.Root, 0, 0, linuxWindowWidth, linuxWindowHeight, 0, xproto.WindowClassInputOutput, screen.RootVisual, mask, values).Check(); err != nil {
		return fmt.Errorf("create X11 window: %w", err)
	}
	defer xproto.DestroyWindow(connection, window)
	if err := xproto.CreateGCChecked(connection, gc, xproto.Drawable(window), 0, nil).Check(); err != nil {
		return fmt.Errorf("create X11 graphics context: %w", err)
	}
	defer xproto.FreeGC(connection, gc)
	if err := xproto.ChangePropertyChecked(connection, xproto.PropModeReplace, window, xproto.AtomWmName, xproto.AtomString, 8, uint32(len("casai")), []byte("casai")).Check(); err != nil {
		return fmt.Errorf("set X11 window title: %w", err)
	}
	protocols, err := xproto.InternAtom(connection, false, uint16(len("WM_PROTOCOLS")), "WM_PROTOCOLS").Reply()
	if err != nil {
		return fmt.Errorf("get WM_PROTOCOLS atom: %w", err)
	}
	deleteWindow, err := xproto.InternAtom(connection, false, uint16(len("WM_DELETE_WINDOW")), "WM_DELETE_WINDOW").Reply()
	if err != nil {
		return fmt.Errorf("get WM_DELETE_WINDOW atom: %w", err)
	}
	deleteData := make([]byte, 4)
	binary.LittleEndian.PutUint32(deleteData, uint32(deleteWindow.Atom))
	if err := xproto.ChangePropertyChecked(connection, xproto.PropModeReplace, window, protocols.Atom, xproto.AtomAtom, 32, 1, deleteData).Check(); err != nil {
		return fmt.Errorf("register X11 close protocol: %w", err)
	}
	if err := xproto.MapWindowChecked(connection, window).Check(); err != nil {
		return fmt.Errorf("show X11 window: %w", err)
	}
	xEvents := make(chan xgb.Event, 64)
	xErrors := make(chan error, 1)
	go func() {
		for {
			value, waitErr := connection.WaitForEvent()
			if waitErr != nil {
				xErrors <- waitErr
				return
			}
			xEvents <- value
		}
	}()
	if err := host.drawX11(connection, screen, window, gc, uiApp); err != nil {
		return err
	}
	themeTicker := time.NewTicker(time.Second)
	defer themeTicker.Stop()
	for {
		select {
		case <-themeTicker.C:
			host.checkTheme()
		case <-host.closed:
			return nil
		case <-host.redraw:
			if err := host.drawX11(connection, screen, window, gc, uiApp); err != nil {
				return err
			}
		case err := <-xErrors:
			return fmt.Errorf("read X11 event: %w", err)
		case eventValue := <-xEvents:
			switch value := eventValue.(type) {
			case xproto.ExposeEvent:
				host.RequestRedraw()
			case xproto.ConfigureNotifyEvent:
				host.mu.Lock()
				host.width, host.height = int(value.Width), int(value.Height)
				host.mu.Unlock()
				host.events.resize(int(value.Width), int(value.Height))
				host.RequestRedraw()
			case xproto.MotionNotifyEvent:
				host.events.mouseMove(float64(value.EventX), float64(value.EventY))
			case xproto.ButtonPressEvent:
				if value.Detail >= 4 && value.Detail <= 7 {
					dx, dy := 0.0, 0.0
					if value.Detail == 4 {
						dy = -1
					}
					if value.Detail == 5 {
						dy = 1
					}
					if value.Detail == 6 {
						dx = -1
					}
					if value.Detail == 7 {
						dx = 1
					}
					host.events.scroll(dx, dy)
				} else {
					host.events.mousePress(x11MouseButton(byte(value.Detail)), float64(value.EventX), float64(value.EventY))
				}
			case xproto.ButtonReleaseEvent:
				if value.Detail < 4 || value.Detail > 7 {
					host.events.mouseRelease(x11MouseButton(byte(value.Detail)), float64(value.EventX), float64(value.EventY))
				}
			case xproto.KeyPressEvent:
				key, text := x11Key(connection, setup, byte(value.Detail), value.State)
				host.events.key(true, key, text, x11Modifiers(value.State))
				if key == gpucontext.KeyEscape {
					return nil
				}
			case xproto.KeyReleaseEvent:
				key, _ := x11Key(connection, setup, byte(value.Detail), value.State)
				host.events.key(false, key, "", x11Modifiers(value.State))
			case xproto.ClientMessageEvent:
				if value.Type == protocols.Atom && value.Data.Data32[0] == uint32(deleteWindow.Atom) {
					return nil
				}
			case xproto.DestroyNotifyEvent:
				return nil
			case xproto.FocusInEvent:
				host.events.focus(true)
			case xproto.FocusOutEvent:
				host.events.focus(false)
			}
			if err := host.drawX11(connection, screen, window, gc, uiApp); err != nil {
				return err
			}
		}
	}
}

func (host *linuxHost) drawX11(connection *xgb.Conn, screen *xproto.ScreenInfo, window xproto.Window, gc xproto.Gcontext, uiApp *app.App) error {
	width, height := host.Size()
	if width < 1 || height < 1 || width > 8192 || height > 8192 || width*height > 32*1024*1024 {
		return errors.New("X11 window dimensions exceed the render limit")
	}
	uiApp.Frame()
	context := gg.NewContext(width, height)
	context.SetRGBA(0.94, 0.94, 0.94, 1)
	context.Clear()
	uiApp.Window().DrawTo(render.NewCanvas(context, width, height))
	data, err := x11ImageData(context.Image(), screen.RootDepth)
	if err != nil {
		return err
	}
	requestBytes := int(xproto.Setup(connection).MaximumRequestLength) * 4
	rowsPerRequest, err := x11RowsPerRequest(width, requestBytes)
	if err != nil {
		return err
	}
	rowBytes := width * 4
	for row := 0; row < height; row += rowsPerRequest {
		rows := min(rowsPerRequest, height-row)
		start, end := row*rowBytes, (row+rows)*rowBytes
		if err := xproto.PutImageChecked(connection, xproto.ImageFormatZPixmap, xproto.Drawable(window), gc, uint16(width), uint16(rows), 0, int16(row), 0, screen.RootDepth, data[start:end]).Check(); err != nil {
			return fmt.Errorf("present X11 frame: %w", err)
		}
	}
	return nil
}

func x11RowsPerRequest(width, maxRequestBytes int) (int, error) {
	const requestHeaderBytes = 64
	if width < 1 || maxRequestBytes <= requestHeaderBytes {
		return 0, errors.New("X11 maximum request size is invalid")
	}
	rowBytes := width * 4
	rows := (maxRequestBytes - requestHeaderBytes) / rowBytes
	if rows < 1 {
		return 0, errors.New("X11 frame row exceeds the maximum request size")
	}
	return rows, nil
}

func x11ImageData(source image.Image, depth byte) ([]byte, error) {
	if depth != 24 && depth != 32 {
		return nil, fmt.Errorf("unsupported X11 root depth %d", depth)
	}
	rgba := rgbaFrameImage(source)
	data := make([]byte, rgba.Bounds().Dx()*rgba.Bounds().Dy()*4)
	for i, sourceIndex := 0, 0; sourceIndex < len(rgba.Pix); sourceIndex, i = sourceIndex+4, i+4 {
		data[i], data[i+1], data[i+2], data[i+3] = rgba.Pix[sourceIndex+2], rgba.Pix[sourceIndex+1], rgba.Pix[sourceIndex], 0
	}
	return data, nil
}

func rgbaFrameImage(source image.Image) *image.RGBA {
	if rgba, ok := source.(*image.RGBA); ok {
		return rgba
	}
	converted := image.NewRGBA(source.Bounds())
	draw.Draw(converted, converted.Bounds(), source, source.Bounds().Min, draw.Src)
	return converted
}

func x11Modifiers(state uint16) gpucontext.Modifiers {
	var modifiers gpucontext.Modifiers
	if state&1 != 0 {
		modifiers |= gpucontext.ModShift
	}
	if state&4 != 0 {
		modifiers |= gpucontext.ModControl
	}
	if state&8 != 0 {
		modifiers |= gpucontext.ModAlt
	}
	if state&64 != 0 {
		modifiers |= gpucontext.ModSuper
	}
	return modifiers
}

func x11MouseButton(detail byte) gpucontext.MouseButton {
	switch detail {
	case 3:
		return gpucontext.MouseButtonRight
	case 2:
		return gpucontext.MouseButtonMiddle
	case 8:
		return gpucontext.MouseButton4
	case 9:
		return gpucontext.MouseButton5
	default:
		return gpucontext.MouseButtonLeft
	}
}

func x11Key(connection *xgb.Conn, setup *xproto.SetupInfo, code byte, state uint16) (gpucontext.Key, string) {
	mapping, err := xproto.GetKeyboardMapping(connection, xproto.Keycode(code), byte(setup.MaxKeycode-setup.MinKeycode+1)).Reply()
	if err != nil || mapping.KeysymsPerKeycode == 0 {
		return gpucontext.KeyUnknown, ""
	}
	index := int(code-byte(setup.MinKeycode)) * int(mapping.KeysymsPerKeycode)
	if state&xproto.KeyButMaskShift != 0 && mapping.KeysymsPerKeycode > 1 {
		index++
	}
	if index >= len(mapping.Keysyms) {
		return gpucontext.KeyUnknown, ""
	}
	symbol := mapping.Keysyms[index]
	if symbol >= 0x20 && symbol <= 0x7e {
		text := string(rune(symbol))
		key, ok := gpucontext.KeyFromString(strings.ToUpper(text))
		if ok {
			return key, text
		}
		return gpucontext.KeyUnknown, text
	}
	switch symbol {
	case 0xff1b:
		return gpucontext.KeyEscape, "\x1b"
	case 0xff08:
		return gpucontext.KeyBackspace, "\b"
	case 0xff09:
		return gpucontext.KeyTab, "\t"
	case 0xff0d:
		return gpucontext.KeyEnter, "\r"
	case 0xff50:
		return gpucontext.KeyHome, ""
	case 0xff51:
		return gpucontext.KeyLeft, ""
	case 0xff52:
		return gpucontext.KeyUp, ""
	case 0xff53:
		return gpucontext.KeyRight, ""
	case 0xff54:
		return gpucontext.KeyDown, ""
	case 0xff55:
		return gpucontext.KeyPageUp, ""
	case 0xff56:
		return gpucontext.KeyPageDown, ""
	case 0xff57:
		return gpucontext.KeyEnd, ""
	case 0xffff:
		return gpucontext.KeyDelete, ""
	case 0xffe1:
		return gpucontext.KeyLeftShift, ""
	case 0xffe2:
		return gpucontext.KeyRightShift, ""
	case 0xffe3:
		return gpucontext.KeyLeftControl, ""
	case 0xffe4:
		return gpucontext.KeyRightControl, ""
	case 0xffe9:
		return gpucontext.KeyLeftAlt, ""
	case 0xffea:
		return gpucontext.KeyRightAlt, ""
	}
	if symbol >= 0x01000000 {
		value := rune(symbol & 0x00ffffff)
		if utf8.ValidRune(value) {
			return gpucontext.KeyUnknown, string(value)
		}
	}
	return gpucontext.KeyUnknown, ""
}

type linuxEventSource struct {
	onKeyPress, onKeyRelease func(gpucontext.KeyEvent)
	onTextInput              func(string)
	onMouseMove              func(float64, float64)
	onMousePress             func(gpucontext.MouseButton, float64, float64)
	onMouseRelease           func(gpucontext.MouseButton, float64, float64)
	onScroll                 func(float64, float64)
	onResize                 func(int, int)
	onFocus                  func(bool)
	onIMEStart               func()
	onIMEUpdate              func(gpucontext.IMEState)
	onIMEEnd                 func(string)
}

func (e *linuxEventSource) OnKeyPress(fn func(gpucontext.KeyEvent))   { e.onKeyPress = fn }
func (e *linuxEventSource) OnKeyRelease(fn func(gpucontext.KeyEvent)) { e.onKeyRelease = fn }
func (e *linuxEventSource) OnTextInput(fn func(string))               { e.onTextInput = fn }
func (e *linuxEventSource) OnMouseMove(fn func(float64, float64))     { e.onMouseMove = fn }
func (e *linuxEventSource) OnMousePress(fn func(gpucontext.MouseButton, float64, float64)) {
	e.onMousePress = fn
}
func (e *linuxEventSource) OnMouseRelease(fn func(gpucontext.MouseButton, float64, float64)) {
	e.onMouseRelease = fn
}
func (e *linuxEventSource) OnScroll(fn func(float64, float64))                  { e.onScroll = fn }
func (e *linuxEventSource) OnResize(fn func(int, int))                          { e.onResize = fn }
func (e *linuxEventSource) OnFocus(fn func(bool))                               { e.onFocus = fn }
func (e *linuxEventSource) OnIMECompositionStart(fn func())                     { e.onIMEStart = fn }
func (e *linuxEventSource) OnIMECompositionUpdate(fn func(gpucontext.IMEState)) { e.onIMEUpdate = fn }
func (e *linuxEventSource) OnIMECompositionEnd(fn func(string))                 { e.onIMEEnd = fn }
func (e *linuxEventSource) key(pressed bool, key gpucontext.Key, text string, modifiers gpucontext.Modifiers) {
	value := gpucontext.KeyEvent{Key: key, Pressed: pressed, LayoutText: text, Mods: modifiers}
	if pressed {
		if e.onKeyPress != nil {
			e.onKeyPress(value)
		}
		if text != "" && e.onTextInput != nil {
			e.onTextInput(text)
		}
	} else if e.onKeyRelease != nil {
		e.onKeyRelease(value)
	}
}
func (e *linuxEventSource) mouseMove(x, y float64) {
	if e.onMouseMove != nil {
		e.onMouseMove(x, y)
	}
}
func (e *linuxEventSource) mousePress(button gpucontext.MouseButton, x, y float64) {
	if e.onMousePress != nil {
		e.onMousePress(button, x, y)
	}
}
func (e *linuxEventSource) mouseRelease(button gpucontext.MouseButton, x, y float64) {
	if e.onMouseRelease != nil {
		e.onMouseRelease(button, x, y)
	}
}
func (e *linuxEventSource) scroll(dx, dy float64) {
	if e.onScroll != nil {
		e.onScroll(dx, dy)
	}
}
func (e *linuxEventSource) resize(width, height int) {
	if e.onResize != nil {
		e.onResize(width, height)
	}
}
func (e *linuxEventSource) focus(focused bool) {
	if e.onFocus != nil {
		e.onFocus(focused)
	}
}

var _ guiHost = (*linuxHost)(nil)
var _ gpucontext.EventSource = (*linuxEventSource)(nil)
