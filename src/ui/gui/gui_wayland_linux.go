//go:build linux

package gui

import (
	"errors"
	"fmt"
	"image"
	"strings"
	"sync"
	"time"

	"github.com/gogpu/gg"
	"github.com/gogpu/gpucontext"
	"github.com/gogpu/ui/app"
	"github.com/gogpu/ui/render"
	"github.com/rajveermalviya/go-wayland/wayland/client"
	xdgShell "github.com/rajveermalviya/go-wayland/wayland/stable/xdg-shell"
	"golang.org/x/sys/unix"
)

type waylandWindow struct {
	host       *linuxHost
	uiApp      *app.App
	display    *client.Display
	registry   *client.Registry
	shm        *client.Shm
	compositor *client.Compositor
	wmBase     *xdgShell.WmBase
	seat       *client.Seat
	surface    *client.Surface
	xdgSurface *xdgShell.Surface
	toplevel   *xdgShell.Toplevel
	keyboard   *client.Keyboard
	pointer    *client.Pointer
	frameMu    sync.Mutex
	errMu      sync.Mutex
	ready      bool
	closed     bool
	runErr     error
	lastX      float64
	lastY      float64
	shift      bool
	modifiers  gpucontext.Modifiers
}

func (host *linuxHost) runWayland(uiApp *app.App) (runErr error) {
	display, err := client.Connect("")
	if err != nil {
		return fmt.Errorf("connect to Wayland: %w", err)
	}
	window := &waylandWindow{host: host, uiApp: uiApp, display: display}
	defer func() {
		runErr = errors.Join(runErr, display.Context().Close())
	}()
	registry, err := display.GetRegistry()
	if err != nil {
		return fmt.Errorf("get Wayland registry: %w", err)
	}
	window.registry = registry
	registry.SetGlobalHandler(window.onGlobal)
	if err := window.roundTrip(); err != nil {
		return fmt.Errorf("discover Wayland globals: %w", err)
	}
	if window.compositor == nil || window.shm == nil || window.wmBase == nil {
		return errors.New("wayland compositor lacks required xdg-shell or shared-memory interfaces")
	}
	if err := window.createSurface(); err != nil {
		return err
	}
	if err := window.surface.Commit(); err != nil {
		return fmt.Errorf("commit initial Wayland surface: %w", err)
	}
	go window.dispatch()
	themeTicker := time.NewTicker(time.Second)
	defer themeTicker.Stop()
	for {
		select {
		case <-themeTicker.C:
			host.checkTheme()
		case <-host.redraw:
			window.frameMu.Lock()
			if window.ready && !window.closed {
				if err := window.draw(); err != nil {
					window.frameMu.Unlock()
					return err
				}
			}
			window.frameMu.Unlock()
		case <-host.closed:
			window.errMu.Lock()
			err := window.runErr
			window.errMu.Unlock()
			return err
		}
	}
}

func (window *waylandWindow) onGlobal(global client.RegistryGlobalEvent) {
	switch global.Interface {
	case "wl_compositor":
		window.compositor = client.NewCompositor(window.display.Context())
		if err := bindWaylandGlobal(window.registry, global.Name, global.Interface, global.Version, window.compositor); err != nil {
			window.fail(fmt.Errorf("bind Wayland compositor: %w", err))
		}
	case "wl_shm":
		window.shm = client.NewShm(window.display.Context())
		if err := bindWaylandGlobal(window.registry, global.Name, global.Interface, global.Version, window.shm); err != nil {
			window.fail(fmt.Errorf("bind Wayland shared memory: %w", err))
		}
	case "xdg_wm_base":
		window.wmBase = xdgShell.NewWmBase(window.display.Context())
		if err := bindWaylandGlobal(window.registry, global.Name, global.Interface, global.Version, window.wmBase); err != nil {
			window.fail(fmt.Errorf("bind Wayland xdg-shell: %w", err))
		}
		window.wmBase.SetPingHandler(func(event xdgShell.WmBasePingEvent) { _ = window.wmBase.Pong(event.Serial) })
	case "wl_seat":
		window.seat = client.NewSeat(window.display.Context())
		if err := bindWaylandGlobal(window.registry, global.Name, global.Interface, global.Version, window.seat); err != nil {
			window.fail(fmt.Errorf("bind Wayland seat: %w", err))
			return
		}
		window.seat.SetCapabilitiesHandler(window.onSeatCapabilities)
	}
}

func (window *waylandWindow) createSurface() error {
	var err error
	window.surface, err = window.compositor.CreateSurface()
	if err != nil {
		return fmt.Errorf("create Wayland surface: %w", err)
	}
	window.xdgSurface, err = window.wmBase.GetXdgSurface(window.surface)
	if err != nil {
		return fmt.Errorf("create xdg surface: %w", err)
	}
	window.xdgSurface.SetConfigureHandler(func(configure xdgShell.SurfaceConfigureEvent) {
		if err := window.xdgSurface.AckConfigure(configure.Serial); err != nil {
			window.fail(fmt.Errorf("acknowledge Wayland surface configuration: %w", err))
			return
		}
		window.frameMu.Lock()
		window.ready = true
		if err := window.draw(); err != nil {
			window.fail(err)
		}
		window.frameMu.Unlock()
	})
	window.toplevel, err = window.xdgSurface.GetToplevel()
	if err != nil {
		return fmt.Errorf("create xdg toplevel: %w", err)
	}
	if err := setWaylandToplevelString(window.toplevel, 2, "casai"); err != nil {
		return fmt.Errorf("set Wayland window title: %w", err)
	}
	if err := setWaylandToplevelString(window.toplevel, 3, "casai"); err != nil {
		return fmt.Errorf("set Wayland application id: %w", err)
	}
	window.toplevel.SetConfigureHandler(func(configure xdgShell.ToplevelConfigureEvent) {
		if configure.Width <= 0 || configure.Height <= 0 {
			return
		}
		window.host.mu.Lock()
		window.host.width, window.host.height = int(configure.Width), int(configure.Height)
		window.host.mu.Unlock()
		window.host.events.resize(int(configure.Width), int(configure.Height))
		window.host.RequestRedraw()
	})
	window.toplevel.SetCloseHandler(func(xdgShell.ToplevelCloseEvent) {
		window.frameMu.Lock()
		window.closed = true
		window.frameMu.Unlock()
		window.host.Close()
	})
	return nil
}

func (window *waylandWindow) roundTrip() error {
	callback, err := window.display.Sync()
	if err != nil {
		return err
	}
	done := false
	callback.SetDoneHandler(func(client.CallbackDoneEvent) { done = true })
	for !done {
		if err := window.display.Context().Dispatch(); err != nil {
			return err
		}
	}
	return callback.Destroy()
}

func (window *waylandWindow) dispatch() {
	for {
		if err := window.display.Context().Dispatch(); err != nil {
			window.failDispatch(err)
			return
		}
	}
}

func (window *waylandWindow) failDispatch(err error) {
	select {
	case <-window.host.closed:
		return
	default:
	}
	window.fail(fmt.Errorf("dispatch Wayland events: %w", err))
}

func (window *waylandWindow) fail(err error) {
	window.errMu.Lock()
	if window.runErr == nil {
		window.runErr = err
	}
	window.errMu.Unlock()
	window.host.Close()
}

func (window *waylandWindow) draw() (drawErr error) {
	width, height := window.host.Size()
	if width < 1 || height < 1 || width > 8192 || height > 8192 || width*height > 32*1024*1024 {
		return errors.New("wayland window dimensions exceed the render limit")
	}
	window.uiApp.Frame()
	canvas := gg.NewContext(width, height)
	canvas.SetRGBA(0.94, 0.94, 0.94, 1)
	canvas.Clear()
	window.uiApp.Window().DrawTo(render.NewCanvas(canvas, width, height))
	pixels := waylandImageData(rgbaFrameImage(canvas.Image()))
	stride := width * 4
	size := stride * height
	fd, err := unix.MemfdCreate("casai-wayland-frame", unix.MFD_CLOEXEC)
	if err != nil {
		return fmt.Errorf("create Wayland frame memory: %w", err)
	}
	defer func() {
		drawErr = errors.Join(drawErr, unix.Close(fd))
	}()
	if err := unix.Ftruncate(fd, int64(size)); err != nil {
		return fmt.Errorf("size Wayland frame memory: %w", err)
	}
	mapped, err := unix.Mmap(fd, 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		return fmt.Errorf("map Wayland frame memory: %w", err)
	}
	keepMapping := false
	defer func() {
		if !keepMapping {
			drawErr = errors.Join(drawErr, unix.Munmap(mapped))
		}
	}()
	copy(mapped, pixels)
	pool, err := window.shm.CreatePool(fd, int32(size))
	if err != nil {
		return fmt.Errorf("create Wayland shared-memory pool: %w", err)
	}
	defer func() {
		drawErr = errors.Join(drawErr, pool.Destroy())
	}()
	buffer, err := pool.CreateBuffer(0, int32(width), int32(height), int32(stride), uint32(client.ShmFormatArgb8888))
	if err != nil {
		return fmt.Errorf("create Wayland buffer: %w", err)
	}
	buffer.SetReleaseHandler(func(client.BufferReleaseEvent) {
		_ = buffer.Destroy()
		_ = unix.Munmap(mapped)
	})
	if err := window.surface.Attach(buffer, 0, 0); err != nil {
		return errors.Join(fmt.Errorf("attach Wayland frame: %w", err), buffer.Destroy())
	}
	if err := window.surface.Damage(0, 0, int32(width), int32(height)); err != nil {
		return errors.Join(fmt.Errorf("damage Wayland frame: %w", err), buffer.Destroy())
	}
	if err := window.surface.Commit(); err != nil {
		return errors.Join(fmt.Errorf("commit Wayland frame: %w", err), buffer.Destroy())
	}
	keepMapping = true
	return nil
}

func waylandImageData(source *image.RGBA) []byte {
	data := make([]byte, len(source.Pix))
	for i := 0; i < len(source.Pix); i += 4 {
		data[i], data[i+1], data[i+2], data[i+3] = source.Pix[i+2], source.Pix[i+1], source.Pix[i], source.Pix[i+3]
	}
	return data
}

func (window *waylandWindow) onSeatCapabilities(event client.SeatCapabilitiesEvent) {
	if event.Capabilities&uint32(client.SeatCapabilityKeyboard) != 0 && window.keyboard == nil {
		keyboard, err := window.seat.GetKeyboard()
		if err == nil {
			window.keyboard = keyboard
			keyboard.SetKeyHandler(window.onKey)
			keyboard.SetModifiersHandler(window.onModifiers)
			keyboard.SetKeymapHandler(func(keymap client.KeyboardKeymapEvent) { _ = unix.Close(keymap.Fd) })
		}
	}
	if event.Capabilities&uint32(client.SeatCapabilityPointer) != 0 && window.pointer == nil {
		pointer, err := window.seat.GetPointer()
		if err == nil {
			window.pointer = pointer
			pointer.SetMotionHandler(window.onMotion)
			pointer.SetButtonHandler(window.onButton)
		}
	}
}

func (window *waylandWindow) onKey(key client.KeyboardKeyEvent) {
	code := uint16(key.Key)
	pressed := key.State == uint32(client.KeyboardKeyStatePressed)
	if code == 42 || code == 54 {
		window.shift = pressed
	}
	physical := waylandKey(code)
	text := ""
	if pressed {
		text = waylandText(code)
		if window.shift {
			text = strings.ToUpper(text)
		}
	}
	window.host.events.key(pressed, physical, text, window.modifiers)
	if physical == gpucontext.KeyEscape && pressed {
		window.host.Close()
	}
}

func (window *waylandWindow) onModifiers(event client.KeyboardModifiersEvent) {
	var modifiers gpucontext.Modifiers
	state := event.ModsDepressed | event.ModsLatched | event.ModsLocked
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
	window.modifiers = modifiers
	window.shift = modifiers&gpucontext.ModShift != 0
}

func (window *waylandWindow) onMotion(event client.PointerMotionEvent) {
	window.lastX, window.lastY = float64(event.SurfaceX)/256, float64(event.SurfaceY)/256
	window.host.events.mouseMove(window.lastX, window.lastY)
}

func (window *waylandWindow) onButton(event client.PointerButtonEvent) {
	button := waylandMouseButton(event.Button)
	x, y := window.lastX, window.lastY
	if event.State == uint32(client.PointerButtonStatePressed) {
		window.host.events.mousePress(button, x, y)
	} else {
		window.host.events.mouseRelease(button, x, y)
	}
}

func waylandMouseButton(code uint32) gpucontext.MouseButton {
	switch code {
	case 0x111:
		return gpucontext.MouseButtonRight
	case 0x112:
		return gpucontext.MouseButtonMiddle
	case 0x113:
		return gpucontext.MouseButton4
	case 0x114:
		return gpucontext.MouseButton5
	default:
		return gpucontext.MouseButtonLeft
	}
}

func waylandKey(code uint16) gpucontext.Key {
	mapping := map[uint16]byte{30: 'A', 31: 'S', 32: 'D', 33: 'F', 34: 'G', 35: 'H', 36: 'J', 37: 'K', 38: 'L', 44: 'Z', 45: 'X', 46: 'C', 47: 'V', 48: 'B', 49: 'N', 50: 'M', 16: 'Q', 17: 'W', 18: 'E', 19: 'R', 20: 'T', 21: 'Y', 22: 'U', 23: 'I', 24: 'O', 25: 'P'}
	if letter, ok := mapping[code]; ok {
		key, _ := gpucontext.KeyFromString(string(letter))
		return key
	}
	switch code {
	case 1:
		return gpucontext.KeyEscape
	case 14:
		return gpucontext.KeyBackspace
	case 15:
		return gpucontext.KeyTab
	case 28:
		return gpucontext.KeyEnter
	case 102:
		return gpucontext.KeyHome
	case 103:
		return gpucontext.KeyUp
	case 105:
		return gpucontext.KeyLeft
	case 106:
		return gpucontext.KeyRight
	case 107:
		return gpucontext.KeyEnd
	case 108:
		return gpucontext.KeyDown
	case 111:
		return gpucontext.KeyDelete
	}
	return gpucontext.KeyUnknown
}

func waylandText(code uint16) string {
	if code >= 2 && code <= 11 {
		digits := "1234567890"
		return string(digits[code-2])
	}
	mapping := map[uint16]string{16: "q", 17: "w", 18: "e", 19: "r", 20: "t", 21: "y", 22: "u", 23: "i", 24: "o", 25: "p", 30: "a", 31: "s", 32: "d", 33: "f", 34: "g", 35: "h", 36: "j", 37: "k", 38: "l", 44: "z", 45: "x", 46: "c", 47: "v", 48: "b", 49: "n", 50: "m", 57: " "}
	return mapping[code]
}

func bindWaylandGlobal(registry *client.Registry, name uint32, iface string, version uint32, proxy client.Proxy) error {
	if registry == nil || proxy == nil {
		return errors.New("wayland global binding is invalid")
	}
	request, err := waylandBindRequest(registry.ID(), name, iface, version, proxy.ID())
	if err != nil {
		return err
	}
	return registry.Context().WriteMsg(request, nil)
}

func waylandBindRequest(registryID, name uint32, iface string, version, proxyID uint32) ([]byte, error) {
	if iface == "" || strings.IndexByte(iface, 0) >= 0 {
		return nil, errors.New("wayland global binding is invalid")
	}
	stringLength := len(iface) + 1
	paddedLength := client.PaddedLen(stringLength)
	requestLength := 8 + 4 + 4 + paddedLength + 4 + 4
	request := make([]byte, requestLength)
	client.PutUint32(request[0:4], registryID)
	client.PutUint32(request[4:8], uint32(requestLength<<16))
	client.PutUint32(request[8:12], name)
	client.PutUint32(request[12:16], uint32(stringLength))
	copy(request[16:16+len(iface)], iface)
	client.PutUint32(request[16+paddedLength:20+paddedLength], version)
	client.PutUint32(request[20+paddedLength:24+paddedLength], proxyID)
	return request, nil
}

func setWaylandToplevelString(toplevel *xdgShell.Toplevel, opcode uint16, value string) error {
	if toplevel == nil {
		return errors.New("wayland toplevel string request is invalid")
	}
	request, err := waylandStringRequest(toplevel.ID(), opcode, value)
	if err != nil {
		return err
	}
	return toplevel.Context().WriteMsg(request, nil)
}

func waylandStringRequest(objectID uint32, opcode uint16, value string) ([]byte, error) {
	if (opcode != 2 && opcode != 3) || strings.IndexByte(value, 0) >= 0 {
		return nil, errors.New("wayland toplevel string request is invalid")
	}
	stringLength := len(value) + 1
	paddedLength := client.PaddedLen(stringLength)
	requestLength := 8 + 4 + paddedLength
	request := make([]byte, requestLength)
	client.PutUint32(request[0:4], objectID)
	client.PutUint32(request[4:8], uint32(requestLength<<16)|uint32(opcode))
	client.PutUint32(request[8:12], uint32(stringLength))
	copy(request[12:12+len(value)], value)
	return request, nil
}
