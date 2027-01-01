package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/casapps/casai/src/common/display"
	"github.com/casapps/casai/src/config"
	"github.com/casapps/casai/src/platform"
	"github.com/casapps/casai/src/server"
	"github.com/casapps/casai/src/server/auth"
	localinstances "github.com/casapps/casai/src/server/instances"
	"github.com/casapps/casai/src/support"
)

// SurfaceRequest contains the configuration shared by the CLI, TUI and GUI.
type SurfaceRequest struct {
	Args        []string
	Paths       config.CLIPaths
	Preferences config.CLIConfig
	Instances   *LocalInstances
	Version     string
}

// SurfaceRunner starts one native client surface.
type SurfaceRunner func(context.Context, SurfaceRequest) error

var surfaceRunners = struct {
	sync.RWMutex
	values map[string]SurfaceRunner
	active map[string]bool
}{values: make(map[string]SurfaceRunner), active: make(map[string]bool)}

// ExitError carries a command's intended process exit status.
type ExitError struct {
	Code int
	Err  error
}

func (err ExitError) Error() string {
	if err.Err == nil {
		return fmt.Sprintf("command exited with status %d", err.Code)
	}
	return err.Err.Error()
}

func (err ExitError) Unwrap() error { return err.Err }

// ExitCode returns an explicit client or server exit status when present.
func ExitCode(err error) int {
	var exit ExitError
	if errors.As(err, &exit) {
		return exit.Code
	}
	return server.ExitCode(err)
}

// RegisterSurface registers a native client implementation.
func RegisterSurface(name string, runner SurfaceRunner, enabled ...bool) error {
	if name != "cli" && name != "gui" && name != "tui" {
		return errors.New("unknown client surface")
	}
	if runner == nil {
		return errors.New("client surface runner is required")
	}
	surfaceRunners.Lock()
	defer surfaceRunners.Unlock()
	if _, exists := surfaceRunners.values[name]; exists {
		return errors.New("client surface is already registered")
	}
	surfaceRunners.values[name] = runner
	surfaceRunners.active[name] = len(enabled) == 0 || enabled[0]
	return nil
}

// Run starts the configured server or native client surface.
func Run(ctx context.Context, cfg config.ServerConfig) error {
	if ctx == nil {
		return errors.New("application context is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	support.Version = cfg.Version
	support.CommitID = cfg.CommitID
	support.BuildEpoch = cfg.BuildEpoch
	support.OfficialSite = cfg.OfficialSite
	support.DeriveBuildDate()
	args := append([]string(nil), cfg.Args...)
	if hasArgument(args, "--update") {
		return server.RunUpdateCommand(ctx, args)
	}
	if hasArgument(args, "--maintenance") {
		return server.RunContext(ctx, args)
	}
	if hasArgument(args, "--service") {
		return server.RunService(args)
	}
	if hasArgument(args, "--status") {
		return runServerStatus(ctx, cfg)
	}
	if hasArgument(args, "--server") || hasServerStartupFlag(args) {
		if !hasSystemServerMode(args) {
			instances := NewLocalInstances(cfg.CLIPaths.SocketDir, nil)
			broker, err := startLocalInstanceBroker(ctx, cfg.CLIPaths, instances, args)
			if err != nil {
				return err
			}
			if broker != nil {
				defer func() { _ = broker.Close() }()
			}
		}
		return server.RunContext(ctx, args)
	}
	if exitsBeforeClient(args) || hasClientCommand(args) {
		return runSurface(ctx, "cli", SurfaceRequest{Args: args, Version: cfg.Version})
	}
	if platform.NewOSEnv("").ServiceManager() {
		return server.RunContext(ctx, args)
	}
	return runNativeClient(ctx, cfg, args, true)
}

func hasSystemServerMode(args []string) bool {
	for index, arg := range args {
		if arg == "--server=system" || arg == "--server" && index+1 < len(args) && args[index+1] == "system" {
			return true
		}
	}
	return false
}

func runServerStatus(ctx context.Context, cfg config.ServerConfig) error {
	return runServerStatusWithInstances(ctx, cfg, NewLocalInstances(cfg.CLIPaths.SocketDir, nil))
}

func runServerStatusWithInstances(ctx context.Context, cfg config.ServerConfig, instances *LocalInstances) error {
	statusContext, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	document, err := instances.Status(statusContext)
	if err != nil {
		return fmt.Errorf("server status did not answer: %w", err)
	}
	status, _ := document["status"].(string)
	if processLine := server.StatusProcessLine(cfg.Args); processLine != "" {
		if _, err := fmt.Fprintln(os.Stdout, processLine); err != nil {
			return err
		}
	}
	if serviceLine := server.StatusServiceLine(); serviceLine != "" {
		if _, err := fmt.Fprintln(os.Stdout, serviceLine); err != nil {
			return err
		}
	}
	if status != "healthy" {
		if status == "" {
			return errors.New("server status returned no health state")
		}
		return fmt.Errorf("server health is %s", status)
	}
	if encoded, err := json.MarshalIndent(document, "", "  "); err != nil {
		return fmt.Errorf("format server status: %w", err)
	} else if _, err := fmt.Fprintln(os.Stdout, string(encoded)); err != nil {
		return err
	}
	return nil
}

func hasServerStartupFlag(args []string) bool {
	for _, arg := range args {
		key, _, _ := strings.Cut(arg, "=")
		switch key {
		case "--status", "--daemon", "--mode", "--config", "--data", "--cache", "--log", "--backup", "--pid", "--address", "--port", "--baseurl":
			return true
		}
	}
	return false
}

// RunServer starts the server persona without registering native UI surfaces.
func RunServer(ctx context.Context, cfg config.ServerConfig) error {
	if ctx == nil {
		return errors.New("application context is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	support.Version = cfg.Version
	support.CommitID = cfg.CommitID
	support.BuildEpoch = cfg.BuildEpoch
	support.OfficialSite = cfg.OfficialSite
	support.DeriveBuildDate()
	args := append([]string(nil), cfg.Args...)
	if hasArgument(args, "--update") {
		return server.RunUpdateCommand(ctx, args)
	}
	if hasArgument(args, "--service") {
		return server.RunService(args)
	}
	return server.RunContext(ctx, args)
}

func runNativeClient(ctx context.Context, cfg config.ServerConfig, args []string, headlessRunsServer bool) error {
	preferences, err := config.LoadCLIConfig(cfg.CLIPaths, os.Getenv)
	if err != nil {
		return fmt.Errorf("load CLI preferences: %w", err)
	}
	for _, warning := range preferences.Warnings() {
		_, _ = fmt.Fprintln(os.Stderr, "warning:", warning)
	}
	systemToken, _, err := config.LoadOrCreateSystemTokenWithStatus(cfg.CLIPaths.ConfigDir, func() (string, error) {
		return auth.Generate(auth.KindSystem)
	})
	if err != nil {
		return fmt.Errorf("load system user token: %w", err)
	}
	instances := NewLocalInstances(cfg.CLIPaths.SocketDir, nil)
	mode, err := display.ResolveMode(display.DetectDisplayEnv(), display.ModeRequest{
		Preference:   preferences.String("display.mode"),
		GUISupported: isGUIRegistered(),
		TUIEnabled:   preferences.Bool("tui.enabled"),
	})
	if err != nil {
		return err
	}
	if mode == display.DisplayModeHeadless && headlessRunsServer {
		return server.RunContext(ctx, args)
	}
	surface := "cli"
	switch mode {
	case display.DisplayModeGUI:
		surface = "gui"
	case display.DisplayModeTUI:
		surface = "tui"
	}
	var broker io.Closer
	if surface != "cli" {
		broker, err = startLocalInstanceBroker(ctx, cfg.CLIPaths, instances, cfg.Args)
		if err != nil {
			return err
		}
		if err := instances.SetSystemToken(ctx, systemToken); err != nil {
			if broker != nil {
				if closeErr := broker.Close(); closeErr != nil {
					err = errors.Join(err, closeErr)
				}
			}
			return fmt.Errorf("register system user token: %w", err)
		}
	}
	if broker != nil {
		defer func() {
			if err := broker.Close(); err != nil {
				_, _ = fmt.Fprintln(os.Stderr, "warning: close local instance broker:", err)
			}
		}()
	}
	if surface != "cli" {
		relay := NewProcessRelay(instances, cfg.CLIPaths.SocketDir, cfg.Version)
		relay.Surface = surface
		defer func() {
			if err := relay.Close(); err != nil {
				_, _ = fmt.Fprintln(os.Stderr, "warning: close local instance relay:", err)
			}
		}()
	}
	request := SurfaceRequest{Args: args, Paths: cfg.CLIPaths, Preferences: preferences, Instances: instances, Version: cfg.Version}
	return runSurface(ctx, surface, request)
}

func runSurface(ctx context.Context, name string, request SurfaceRequest) error {
	surfaceRunners.RLock()
	runner := surfaceRunners.values[name]
	surfaceRunners.RUnlock()
	if runner == nil {
		return fmt.Errorf("%s surface is unavailable", name)
	}
	return runner(ctx, request)
}

func isGUIRegistered() bool {
	surfaceRunners.RLock()
	defer surfaceRunners.RUnlock()
	return surfaceRunners.values["gui"] != nil && surfaceRunners.active["gui"]
}

func startLocalInstanceBroker(ctx context.Context, paths config.CLIPaths, instances *LocalInstances, args []string) (io.Closer, error) {
	if instances == nil {
		return nil, errors.New("local instance manager is unavailable")
	}
	if _, err := instances.List(ctx); err == nil {
		return nil, nil
	}
	brokerPath := filepath.Join(paths.SocketDir, "casai_server.sock")
	registryPath := filepath.Join(paths.DataDir, "instances.json")
	broker, err := localinstances.StartUserBroker(brokerPath, registryPath, func() any {
		statusContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return server.ReadStatusDocument(statusContext, args)
	})
	if err == nil {
		return broker, nil
	}
	if _, listErr := instances.List(ctx); listErr == nil {
		return nil, nil
	}
	return nil, fmt.Errorf("start local instance broker: %w", err)
}

func hasArgument(args []string, wanted string) bool {
	for _, arg := range args {
		if arg == wanted || strings.HasPrefix(arg, wanted+"=") {
			return true
		}
	}
	return false
}

func exitsBeforeClient(args []string) bool {
	if len(args) > 0 && (args[0] == "completion" || args[0] == "help") {
		return true
	}
	for _, arg := range args {
		if arg == "--help" || arg == "-h" || arg == "--version" || arg == "-v" {
			return true
		}
	}
	return false
}

func hasClientCommand(args []string) bool {
	for index := 0; index < len(args); index++ {
		arg := args[index]
		switch {
		case arg == "--debug", arg == "--debug=true", arg == "--debug=false":
		case arg == "--format", arg == "--color", arg == "--lang":
			if index+1 >= len(args) || strings.HasPrefix(args[index+1], "-") {
				return true
			}
			index++
		case strings.HasPrefix(arg, "--format="), strings.HasPrefix(arg, "--color="), strings.HasPrefix(arg, "--lang="):
		case strings.HasPrefix(arg, "-"):
			return true
		default:
			return true
		}
	}
	return false
}
