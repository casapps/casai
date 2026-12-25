package server

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/casapps/casai/src/config"
	"github.com/spf13/pflag"
	"gopkg.in/yaml.v3"
)

type startupOverrides struct {
	configDir  string
	address    string
	port       string
	addressSet bool
	portSet    bool
}

// StartupOptions contains explicit command-line overrides for the server.
type StartupOptions struct {
	ConfigDir  string
	Address    string
	Port       string
	AddressSet bool
	PortSet    bool
}

type serverSettings struct {
	address string
	ports   []int
	persist bool
}

// Run starts the foreground server using PART 5 listener precedence and
// persisted first-run port selection.
func Run(args []string) error {
	for _, arg := range args {
		if arg == "--help" || arg == "-h" {
			if _, err := fmt.Fprintln(os.Stdout, "Usage: casai server [--config DIR] [--address ADDR] [--port PORT]"); err != nil {
				return err
			}
			if _, err := fmt.Fprintln(os.Stdout, "PORT accepts one port or an HTTP,HTTPS pair."); err != nil {
				return err
			}
			return nil
		}
	}
	overrides, err := parseStartupArgs(args)
	if err != nil {
		return err
	}
	return runWithOverrides(overrides)
}

// RunWithOptions starts the server with the supplied command-line settings.
func RunWithOptions(options StartupOptions) error {
	return runWithOverrides(startupOverrides{
		configDir:  options.ConfigDir,
		address:    options.Address,
		port:       options.Port,
		addressSet: options.AddressSet,
		portSet:    options.PortSet,
	})
}

// ConfigRequestsServer reports the PART 4 top-level runtime mode from merged
// server.yml/server.d configuration, separate from server.mode's application
// posture. The path comes from the flag, CONFIG_DIR, or platform default.
func ConfigRequestsServer(configDir string) (bool, error) {
	mode, err := ConfigRuntimeMode(configDir)
	if err != nil {
		return false, err
	}
	return mode == "server", nil
}

func runWithOverrides(overrides startupOverrides) error {
	if overrides.configDir == "" {
		overrides.configDir = os.Getenv("CONFIG_DIR")
	}
	if overrides.configDir != "" {
		safePath, err := config.SafeDirPath(overrides.configDir)
		if err != nil {
			return fmt.Errorf("invalid configuration directory: %w", err)
		}
		overrides.configDir = safePath
	}
	if overrides.configDir == "" {
		directories, err := config.DefaultDirectories("casapps", "casai")
		if err != nil {
			return fmt.Errorf("resolving configuration directory: %w", err)
		}
		overrides.configDir = directories.Config
	}
	if err := config.SeedInitOnlyEnvironment(overrides.configDir, os.Getenv, func(message string) {
		fmt.Fprintf(os.Stderr, "warning: %s\n", message)
	}); err != nil {
		return fmt.Errorf("seeding first-run configuration: %w", err)
	}
	settings, err := resolveSettings(overrides, os.Getenv("LISTEN"), os.Getenv("PORT"), isAppContainer())
	if err != nil {
		return err
	}
	var listeners []net.Listener
	if len(settings.ports) == 0 {
		listener, port, err := openRandomListener(settings.address)
		if err != nil {
			return err
		}
		listeners = []net.Listener{listener}
		settings.ports = []int{port}
	} else {
		listeners, err = openListeners(settings.address, settings.ports)
		if err != nil {
			return err
		}
	}
	defer closeListeners(listeners)
	if settings.persist {
		if err := saveSelectedPort(overrides.configDir, settings.ports[0]); err != nil {
			return fmt.Errorf("saving selected server port: %w", err)
		}
	}
	tlsSettings, err := readTLSSettings(overrides.configDir)
	if err != nil {
		return err
	}
	tlsConfig := tlsSettings.configForListeners(settings.ports)

	for _, listener := range listeners {
		fmt.Fprintf(os.Stderr, "casai server listening on %s\n", listener.Addr())
	}
	return serveListenersUntilSignal(listeners, settings.ports, tlsConfig, tlsSettings)
}

func saveSelectedPort(configDir string, port int) error {
	return config.WriteConfigValue(filepath.Join(configDir, "server.yml"), "server.port", port, "casai server configuration")
}

func parseStartupArgs(args []string) (startupOverrides, error) {
	overrides := startupOverrides{}
	filtered := make([]string, 0, len(args))
	for index := 0; index < len(args); index++ {
		arg := args[index]
		switch arg {
		case "server", "serve", "--serve", "--server", "--server=true", "--headless", "--no-console", "--debug":
			continue
		case "--ui", "--color", "--mode":
			if index+1 < len(args) {
				index++
			}
			continue
		default:
			if strings.HasPrefix(arg, "--ui=") || strings.HasPrefix(arg, "--color=") || strings.HasPrefix(arg, "--mode=") || strings.HasPrefix(arg, "--debug=") {
				continue
			}
			filtered = append(filtered, arg)
		}
	}
	flags := pflag.NewFlagSet("casai server", pflag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.SetInterspersed(true)
	flags.StringVar(&overrides.configDir, "config", "", "Configuration directory")
	flags.StringVar(&overrides.address, "address", "", "Listen address")
	flags.StringVar(&overrides.port, "port", "", "Listen port or HTTP,HTTPS port pair")
	if err := flags.Parse(filtered); err != nil {
		return startupOverrides{}, fmt.Errorf("invalid server arguments: %w", err)
	}
	if flags.NArg() > 0 {
		return startupOverrides{}, fmt.Errorf("unexpected server argument %q", flags.Arg(0))
	}
	overrides.addressSet = hasFlag(filtered, "address")
	overrides.portSet = hasFlag(filtered, "port")
	return overrides, nil
}

func hasFlag(args []string, name string) bool {
	for _, arg := range args {
		if arg == "--"+name || strings.HasPrefix(arg, "--"+name+"=") {
			return true
		}
	}
	return false
}

func resolveSettings(overrides startupOverrides, listenEnv, portEnv string, appContainer bool) (serverSettings, error) {
	configuredAddress, configuredPorts, configuredPortSet, err := readConfigSettings(overrides.configDir)
	if err != nil {
		return serverSettings{}, err
	}
	if configuredAddress == "" {
		configuredAddress = "[::]"
	}
	if _, err := normalizeAddress(configuredAddress); err != nil {
		fmt.Fprintf(os.Stderr, "warning: ignoring invalid server.address in configuration: %v\n", err)
		configuredAddress = "[::]"
	}
	address := configuredAddress
	if listenEnv != "" {
		if normalized, err := normalizeAddress(listenEnv); err == nil {
			address = normalized
		} else {
			fmt.Fprintf(os.Stderr, "warning: ignoring invalid LISTEN value: %v\n", err)
		}
	}
	if overrides.addressSet {
		normalized, err := normalizeAddress(overrides.address)
		if err != nil {
			return serverSettings{}, fmt.Errorf("invalid --address: %w", err)
		}
		address = normalized
	}

	ports := configuredPorts
	persist := !configuredPortSet || len(configuredPorts) == 0
	if !configuredPortSet {
		if appContainer {
			ports = []int{80}
		} else {
			ports = nil
		}
	}
	if portEnv != "" {
		if parsed, err := parsePorts(portEnv); err == nil {
			ports = parsed
			persist = false
		} else {
			fmt.Fprintf(os.Stderr, "warning: ignoring invalid PORT value: %v\n", err)
		}
	}
	if overrides.portSet {
		parsed, err := parsePorts(overrides.port)
		if err != nil {
			return serverSettings{}, fmt.Errorf("invalid --port: %w", err)
		}
		ports = parsed
		persist = false
	}
	return serverSettings{address: address, ports: ports, persist: persist}, nil
}

func readConfigSettings(configDir string) (string, []int, bool, error) {
	address := ""
	var ports []int
	portSet := false
	files, err := serverConfigFiles(configDir)
	if err != nil {
		return "", nil, false, err
	}
	for _, file := range files {
		if err := config.EnforceConfigPermissions(file, false, startupPermissionWarning); err != nil {
			return "", nil, false, err
		}
		contents, err := os.ReadFile(file)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", nil, false, fmt.Errorf("reading server configuration %q: %w", file, err)
		}
		var layer struct {
			Server struct {
				Address any `yaml:"address"`
				Port    any `yaml:"port"`
			} `yaml:"server"`
		}
		if err := yaml.Unmarshal(contents, &layer); err != nil {
			fmt.Fprintf(os.Stderr, "warning: ignoring malformed configuration file %q: %v\n", file, err)
			continue
		}
		if layer.Server.Address != nil {
			addressValue, ok := layer.Server.Address.(string)
			if !ok {
				fmt.Fprintf(os.Stderr, "warning: ignoring non-string server.address in %q\n", file)
			} else if normalized, err := normalizeAddress(addressValue); err != nil {
				fmt.Fprintf(os.Stderr, "warning: ignoring invalid server.address in %q: %v\n", file, err)
			} else {
				address = normalized
			}
		}
		if layer.Server.Port != nil {
			parsed, err := parsePortValue(layer.Server.Port)
			if err != nil {
				fmt.Fprintf(os.Stderr, "warning: ignoring invalid server.port in %q: %v\n", file, err)
				continue
			}
			ports = parsed
			portSet = true
		}
	}
	return address, ports, portSet, nil
}

func serverConfigFiles(configDir string) ([]string, error) {
	files := []string{filepath.Join(configDir, "server.yml")}
	dropInDir := filepath.Join(configDir, "server.d")
	if err := config.EnforceConfigPermissions(dropInDir, true, startupPermissionWarning); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dropInDir)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("reading server configuration drop-ins: %w", err)
	}
	sort.Slice(entries, func(left, right int) bool {
		return entries[left].Name() < entries[right].Name()
	})
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}
		if filepath.Ext(name) == ".yml" || filepath.Ext(name) == ".yaml" {
			files = append(files, filepath.Join(dropInDir, name))
		}
	}
	return files, nil
}

func startupPermissionWarning(message string) {
	fmt.Fprintln(os.Stderr, "warning:", message)
}

func parsePortValue(value any) ([]int, error) {
	switch typed := value.(type) {
	case int:
		return parsePorts(strconv.Itoa(typed))
	case int64:
		return parsePorts(strconv.FormatInt(typed, 10))
	case uint64:
		return parsePorts(strconv.FormatUint(typed, 10))
	case string:
		if strings.TrimSpace(typed) == "" || strings.TrimSpace(typed) == "{random}" {
			return nil, nil
		}
		return parsePorts(typed)
	default:
		return nil, errors.New("port must be an integer or port pair")
	}
}

func parsePorts(value string) ([]int, error) {
	parts := strings.Split(value, ",")
	if len(parts) < 1 || len(parts) > 2 {
		return nil, errors.New("expected one port or an HTTP,HTTPS pair")
	}
	ports := make([]int, 0, len(parts))
	for _, part := range parts {
		port, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || port < 1 || port > 65535 {
			return nil, fmt.Errorf("port %q is outside 1-65535", part)
		}
		ports = append(ports, port)
	}
	return ports, nil
}

func normalizeAddress(address string) (string, error) {
	address = strings.TrimSpace(address)
	address = strings.TrimPrefix(address, "[")
	address = strings.TrimSuffix(address, "]")
	if address == "" || strings.ContainsAny(address, "\x00\r\n") {
		return "", errors.New("address is empty or contains control characters")
	}
	if address != "::" && net.ParseIP(address) == nil {
		return "", errors.New("address must be an IP address")
	}
	return address, nil
}

func openListeners(address string, ports []int) ([]net.Listener, error) {
	if len(ports) == 0 {
		return nil, errors.New("no server listener port supplied")
	}
	listeners := make([]net.Listener, 0, len(ports))
	for _, port := range ports {
		listener, err := net.Listen("tcp", net.JoinHostPort(address, strconv.Itoa(port)))
		if err != nil {
			closeListeners(listeners)
			return nil, listenerBindError(address, port, err)
		}
		listeners = append(listeners, listener)
	}
	return listeners, nil
}

func listenerBindError(address string, port int, err error) error {
	if port < 1024 && (errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM)) {
		return fmt.Errorf("listening on %s:%d requires elevated privileges; choose an explicit port >=1024 or run with the required service privileges: %w", address, port, err)
	}
	return fmt.Errorf("listening on %s:%d: %w", address, port, err)
}

func openRandomListener(address string) (net.Listener, int, error) {
	span := big.NewInt(1000)
	for attempt := 0; attempt < 1000; attempt++ {
		random, err := rand.Int(rand.Reader, span)
		if err != nil {
			return nil, 0, fmt.Errorf("selecting random server port: %w", err)
		}
		port := 64000 + int(random.Int64())
		listener, err := net.Listen("tcp", net.JoinHostPort(address, strconv.Itoa(port)))
		if err == nil {
			return listener, port, nil
		}
	}
	return nil, 0, errors.New("no unused port found in 64000-64999")
}

func closeListeners(listeners []net.Listener) {
	for _, listener := range listeners {
		_ = listener.Close()
	}
}

func serveListenersUntilSignal(listeners []net.Listener, ports []int, tlsConfig *tls.Config, tlsSettings tlsSettings) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, len(listeners))
	servers := make([]*http.Server, 0, len(listeners))
	for index, listener := range listeners {
		handler := http.Handler(NewHandler())
		useTLS := tlsConfig != nil && (len(listeners) == 1 || index == len(listeners)-1)
		if len(listeners) == 2 && index == 0 && tlsConfig != nil {
			handler = dualPortRedirectHandler(NewHandler(), tlsSettings.fqdn, tlsSettings.ownHosts, ports[1])
		}
		if useTLS {
			handler = hstsHandler(handler, tlsSettings)
		}
		server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
		servers = append(servers, server)
		if useTLS {
			server.TLSConfig = tlsConfig
		}
		serveListener := listener
		if useTLS {
			serveListener = tls.NewListener(listener, tlsConfig)
		}
		go func(listener net.Listener) {
			err := server.Serve(listener)
			if !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}(serveListener)
	}
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var shutdownErr error
		for _, server := range servers {
			if err := server.Shutdown(shutdownCtx); err != nil && shutdownErr == nil {
				shutdownErr = err
			}
		}
		return shutdownErr
	case err := <-errCh:
		return err
	}
}

func isAppContainer() bool {
	if os.Getenv("container") != "" || os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		return true
	}
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	return false
}
