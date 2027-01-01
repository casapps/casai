package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/support"
)

type serverStatusDocument struct {
	Status string `json:"status"`
	Data   map[string]any
}

func serverPIDStatus(path string) string {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return "not running"
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return "not running"
	}
	process, err := os.FindProcess(pid)
	if err != nil || process.Signal(nil) != nil {
		return "not running"
	}
	return fmt.Sprintf("running (PID %d)", pid)
}

// StatusProcessLine returns the informational process line for the selected
// server scope. Process state never changes the health result.
func StatusProcessLine(args []string) string {
	overrides, err := parseStartupArgs(args)
	if err != nil {
		return ""
	}
	settings, err := resolveSettingsReadOnly(overrides, os.Getenv("LISTEN"), os.Getenv("PORT"), isAppContainer())
	if err != nil || settings.pidFile == "" {
		return ""
	}
	return "Server process: " + serverPIDStatus(settings.pidFile)
}

// StatusServiceLine returns the informational platform service-manager state.
func StatusServiceLine() string { return platformServiceStatusLine() }

// ReadStatusDocument reads the health document through the configured local
// listener for use by the local server-status broker.
func ReadStatusDocument(ctx context.Context, args []string) any {
	overrides, err := parseStartupArgs(args)
	if err != nil {
		return nil
	}
	settings, err := resolveSettingsReadOnly(overrides, os.Getenv("LISTEN"), os.Getenv("PORT"), isAppContainer())
	if err != nil {
		return nil
	}
	return statusDocumentForSettings(ctx, settings)
}

func statusDocumentForSettings(ctx context.Context, settings serverSettings) any {
	document, _, err := readServerHealthDocument(ctx, settings)
	if err != nil {
		return nil
	}
	if document.Data == nil {
		document.Data = make(map[string]any)
	}
	update, updateErr := database.ReadPersistedUpdateStatus(ctx, databaseConfigForSettings(settings, "server"), support.Version, time.Now().UTC())
	if updateErr != nil {
		update = database.PersistedUpdateStatus{Status: "unknown"}
	}
	document.Data["update"] = update
	return document.Data
}

func readServerHealthDocument(ctx context.Context, settings serverSettings) (serverStatusDocument, int, error) {
	if len(settings.ports) == 0 {
		return serverStatusDocument{}, 0, errors.New("server status is unavailable: no persisted listener port")
	}
	port := settings.ports[0]
	scheme := "http"
	if len(settings.ports) == 2 {
		port = settings.ports[1]
		scheme = "https"
	} else if port == 443 || boolValueAtPath(settings.values, "ssl.enabled", false) {
		scheme = "https"
	}
	basePath := stringValueAtPath(settings.values, "server.base_path", "/")
	basePath = "/" + strings.Trim(strings.TrimSpace(basePath), "/")
	if basePath == "/" {
		basePath = ""
	}
	hosts := []string{"127.0.0.1", "::1"}
	if ip := net.ParseIP(settings.address); ip != nil {
		hosts = append([]string{ip.String()}, hosts...)
	}
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if scheme == "https" {
		// #nosec G402: status probes only the configured local server endpoint.
		client.Transport = &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}}
	}
	var lastErr error
	for _, host := range hosts {
		endpoint := (&url.URL{Scheme: scheme, Host: net.JoinHostPort(host, strconv.Itoa(port)), Path: basePath + "/api/v1/server/healthz"}).String()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			lastErr = err
			continue
		}
		request.Header.Set("Accept", "application/json")
		response, err := client.Do(request)
		if err != nil {
			lastErr = err
			continue
		}
		data := make(map[string]any)
		decodeErr := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&data)
		_ = response.Body.Close()
		if decodeErr != nil {
			lastErr = fmt.Errorf("decode health response: %w", decodeErr)
			continue
		}
		status, _ := data["status"].(string)
		if status == "" {
			lastErr = errors.New("health response has no status")
			continue
		}
		return serverStatusDocument{Status: status, Data: data}, response.StatusCode, nil
	}
	if lastErr == nil {
		lastErr = errors.New("health endpoint did not answer")
	}
	return serverStatusDocument{}, 0, lastErr
}
