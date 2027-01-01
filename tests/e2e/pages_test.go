//go:build e2e

package e2e

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/casapps/casai/src/server/web"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	chromedpremote "github.com/chromedp/chromedp/remote"
)

var baseURL string
var pageBaseURL string
var appProcess *exec.Cmd
var pageServer *http.Server
var instanceFixture *e2eInstanceBackend

const fixtureOperatorToken = "adm_0123456789ABCDEFGHIJKLMNOPQRSTUV"

func TestMain(m *testing.M) {
	baseURL = os.Getenv("E2E_BASE_URL")
	if baseURL == "" {
		baseURL = "http://127.0.0.1:64525"
	}
	pageBaseURL = os.Getenv("E2E_WEB_BASE_URL")
	if pageBaseURL == "" {
		pageBaseURL = "http://127.0.0.1:64526"
	}
	binary := os.Getenv("E2E_CASAI_BINARY")
	if binary == "" {
		fmt.Fprintln(os.Stderr, "E2E_CASAI_BINARY is required; run through tests/e2e.sh")
		os.Exit(1)
	}
	artifactDir := os.Getenv("E2E_ARTIFACT_DIR")
	if artifactDir == "" {
		fmt.Fprintln(os.Stderr, "E2E_ARTIFACT_DIR is required; run through tests/e2e.sh")
		os.Exit(1)
	}
	for _, directory := range []string{"config", "data", "cache", "log", "backup"} {
		if err := os.MkdirAll(filepath.Join(artifactDir, directory), 0o700); err != nil {
			fmt.Fprintln(os.Stderr, "create E2E runtime directory:", err)
			os.Exit(1)
		}
	}
	address := os.Getenv("E2E_SERVER_ADDR")
	if address == "" {
		address = "0.0.0.0:64525"
	}
	appProcess = exec.Command(binary, "--server", "user", "--config", filepath.Join(artifactDir, "config"),
		"--data", filepath.Join(artifactDir, "data"), "--cache", filepath.Join(artifactDir, "cache"),
		"--log", filepath.Join(artifactDir, "log"), "--backup", filepath.Join(artifactDir, "backup"),
		"--address", strings.Split(address, ":")[0], "--port", strings.Split(address, ":")[1])
	logFile, err := os.OpenFile(filepath.Join(artifactDir, "server.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "create E2E server log:", err)
		os.Exit(1)
	}
	appProcess.Stdout, appProcess.Stderr = logFile, logFile
	if err := appProcess.Start(); err != nil {
		_ = logFile.Close()
		fmt.Fprintln(os.Stderr, "start E2E application server:", err)
		os.Exit(1)
	}
	ready := false
	for attempt := 0; attempt < 50; attempt++ {
		response, requestErr := http.Get(baseURL + "/server/healthz")
		if requestErr == nil {
			_ = response.Body.Close()
			ready = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !ready {
		_ = appProcess.Process.Signal(syscall.SIGTERM)
		_ = appProcess.Wait()
		_ = logFile.Close()
		log, _ := os.ReadFile(filepath.Join(artifactDir, "server.log"))
		fmt.Fprintf(os.Stderr, "E2E application server did not become ready: %s\n", log)
		os.Exit(1)
	}
	pageListener, err := net.Listen("tcp", "0.0.0.0:64526")
	if err != nil {
		_ = appProcess.Process.Signal(syscall.SIGTERM)
		_ = appProcess.Wait()
		_ = logFile.Close()
		fmt.Fprintln(os.Stderr, "E2E page handler listener:", err)
		os.Exit(1)
	}
	certificate, roots, err := newE2EWebCertificate(pageBaseURL)
	if err != nil {
		_ = pageListener.Close()
		_ = appProcess.Process.Signal(syscall.SIGTERM)
		_ = appProcess.Wait()
		_ = logFile.Close()
		fmt.Fprintln(os.Stderr, "create E2E web certificate:", err)
		os.Exit(1)
	}
	if transport, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = transport.Clone()
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
		http.DefaultTransport = transport
	}
	sessionStore := &e2eSessionStore{records: make(map[string]web.SystemSessionRecord)}
	csrfSecret := []byte("casai-e2e-csrf-secret-0123456789")
	csrfSecretFor := func() ([]byte, error) { return append([]byte(nil), csrfSecret...), nil }
	sessions, err := web.NewSystemSessions(web.SystemSessionOptions{Store: sessionStore, Resolver: e2eSessionResolver{}, CSRFSecretFor: csrfSecretFor})
	if err != nil {
		_ = pageListener.Close()
		_ = appProcess.Process.Signal(syscall.SIGTERM)
		_ = appProcess.Wait()
		_ = logFile.Close()
		fmt.Fprintln(os.Stderr, "create E2E system sessions:", err)
		os.Exit(1)
	}
	instanceFixture = newE2EInstanceBackend()
	pageHandler := web.NewHandler(web.Options{
		ProjectName:           "casai",
		CSRFSecretFor:         csrfSecretFor,
		Version:               "e2e",
		BuildTime:             "2026-12-27T00:00:00Z",
		DebugEndpointsEnabled: true,
		OperatorAuthenticated: func(request *http.Request) bool {
			return request.Header.Get("Authorization") == "Bearer "+fixtureOperatorToken
		},
		ConsentShowUntilAcknowledged: true,
		HealthJSONFor:                func() any { return map[string]string{"status": "unknown"} },
		ContactEnabled:               true,
		SecurityOverviewFor: func(*http.Request, string) web.SecurityOverviewData {
			policyURL := "https://example.test/security/policy"
			return web.SecurityOverviewData{
				Contacts:  []web.SecurityContact{{Type: "email", Value: "mailto:security@example.test"}},
				Expires:   "2027-12-31T00:00:00Z",
				PolicyURL: &policyURL,
			}
		},
		ContactPageFor: func(_ *http.Request, _ string, _ string) web.ContactPageData {
			return web.ContactPageData{Enabled: true, Title: "Contact", Lead: "Contact the project"}
		},
		ContactSubmit: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/server/contact?sent=1", http.StatusSeeOther)
		}),
		ContactAPI: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusAccepted)
			} else {
				w.WriteHeader(http.StatusOK)
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		}),
		AuthLoginSubmit:  sessions.LoginHandler(),
		AuthLogoutSubmit: sessions.LogoutHandler(),
		IsAuthenticated:  sessions.IsAuthenticated,
		AuthFor: func(request *http.Request, language string) web.AuthPageData {
			page := sessions.PageData(request, language)
			if page.Authenticated {
				page.Instances, _ = instanceFixture.ListInstances(request.Context(), web.SystemSessionIdentity{
					Username: "e2e-user", UID: "10001", TokenGeneration: 1, RelayID: "e2e-relay",
				})
				page.CurrentInstance = "Fixture Build Session"
				page.CurrentInstanceID = "fixture-build"
				page.AttachURL = "/server/instances/attach"
				page.CreateURL = "/server/instances/create"
				page.CloseURL = "/server/instances/close"
			}
			return page
		},
		InstanceAction: web.NewInstanceActionHandlerWithCSRF(instanceFixture, func(request *http.Request) (web.SystemSessionIdentity, bool) {
			return sessions.Identity(request)
		}, csrfSecretFor, nil),
	})
	pageServer = &http.Server{Handler: pageHandler}
	pageTLSListener := tls.NewListener(pageListener, &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12})
	go func() { _ = pageServer.Serve(pageTLSListener) }()
	code := m.Run()
	_ = pageServer.Close()
	_ = appProcess.Process.Signal(syscall.SIGTERM)
	shutdown := make(chan error, 1)
	go func() { shutdown <- appProcess.Wait() }()
	select {
	case waitErr := <-shutdown:
		if waitErr != nil {
			fmt.Fprintln(os.Stderr, "E2E application server shutdown:", waitErr)
			if code == 0 {
				code = 1
			}
		}
	case <-time.After(10 * time.Second):
		_ = appProcess.Process.Signal(syscall.SIGTERM)
		fmt.Fprintln(os.Stderr, "E2E application server exceeded shutdown deadline")
		if code == 0 {
			code = 1
		}
	}
	_ = logFile.Close()
	os.Exit(code)
}

var publicPages = []string{
	"/", "/server/contact", "/server/healthz", "/server/preferences", "/server/auth/login",
}

func newE2EWebCertificate(rawURL string) (tls.Certificate, *x509.CertPool, error) {
	parsedURL, err := url.Parse(rawURL)
	if err != nil || parsedURL.Hostname() == "" {
		return tls.Certificate{}, nil, fmt.Errorf("invalid web URL %q", rawURL)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	now := time.Now().UTC()
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: parsedURL.Hostname()},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	if address := net.ParseIP(parsedURL.Hostname()); address != nil {
		template.IPAddresses = []net.IP{address}
	} else {
		template.DNSNames = []string{parsedURL.Hostname()}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	roots := x509.NewCertPool()
	roots.AddCert(parsed)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: parsed}, roots, nil
}

func init() {
	for _, slug := range web.PublicPageAPISlugs() {
		publicPages = append(publicPages, "/server/"+slug)
	}
}

func TestTier1SSRPublicPagesAndNegotiation(t *testing.T) {
	client := &http.Client{Timeout: 5 * time.Second}
	for _, route := range publicPages {
		t.Run(strings.Trim(route, "/"), func(t *testing.T) {
			request, err := http.NewRequest(http.MethodGet, pageBaseURL+route, nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Accept", "text/html")
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, readErr := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if readErr != nil {
				t.Fatal(readErr)
			}
			if response.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200", response.StatusCode)
			}
			if !strings.Contains(response.Header.Get("Content-Type"), "text/html") {
				t.Fatalf("Content-Type = %q, want HTML", response.Header.Get("Content-Type"))
			}
			for _, required := range []string{"<!doctype html>", "<title>", `<html lang="en"`, `<meta charset="utf-8">`, `name="viewport"`, "<main", "<h1"} {
				if !strings.Contains(strings.ToLower(string(body)), strings.ToLower(required)) {
					t.Errorf("SSR body is missing %q", required)
				}
			}
			if !strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "charset=utf-8") {
				t.Errorf("Content-Type = %q, want UTF-8 charset", response.Header.Get("Content-Type"))
			}
			if strings.Contains(string(body), `id="app"></div>`) {
				t.Error("initial response is an empty client-rendered shell")
			}
			textRequest, err := http.NewRequest(http.MethodGet, pageBaseURL+route, nil)
			if err != nil {
				t.Fatal(err)
			}
			textRequest.Header.Set("Accept", "text/plain")
			textResponse, err := client.Do(textRequest)
			if err != nil {
				t.Fatal(err)
			}
			_ = textResponse.Body.Close()
			if textResponse.StatusCode != http.StatusOK || !strings.Contains(textResponse.Header.Get("Content-Type"), "text/plain") {
				t.Errorf("plain text negotiation = (%d, %q)", textResponse.StatusCode, textResponse.Header.Get("Content-Type"))
			}
			if route == "/server/about" || route == "/server/help" || route == "/server/healthz" || route == "/server/contact" {
				jsonRequest, err := http.NewRequest(http.MethodGet, pageBaseURL+route, nil)
				if err != nil {
					t.Fatal(err)
				}
				jsonRequest.Header.Set("Accept", "application/json")
				jsonResponse, err := client.Do(jsonRequest)
				if err != nil {
					t.Fatal(err)
				}
				if jsonResponse.StatusCode != http.StatusOK {
					t.Errorf("JSON negotiation = %d", jsonResponse.StatusCode)
				}
				var result map[string]any
				decodeErr := json.NewDecoder(jsonResponse.Body).Decode(&result)
				_ = jsonResponse.Body.Close()
				if route == "/server/healthz" {
					if decodeErr != nil || result["status"] != "unknown" {
						t.Errorf("health JSON negotiation returned invalid body: %v", decodeErr)
					}
				} else if decodeErr != nil || result["ok"] != true {
					t.Errorf("JSON negotiation returned invalid body: %v", decodeErr)
				}
			}
		})
	}

	redirectClient := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := redirectClient.Get(pageBaseURL + "/server")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusMovedPermanently || response.Header.Get("Location") != "/server/about" {
		t.Errorf("/server redirect = (%d, %q), want 301 /server/about", response.StatusCode, response.Header.Get("Location"))
	}

	response, err = client.Get(pageBaseURL + "/does-not-exist")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNotFound || len(body) == 0 {
		t.Errorf("unknown route response = (%d, %d bytes), want rendered 404", response.StatusCode, len(body))
	}

	apiRequest, err := http.NewRequest(http.MethodGet, pageBaseURL+"/api/v1/server/about", nil)
	if err != nil {
		t.Fatal(err)
	}
	apiRequest.Header.Set("Accept", "application/json")
	response, err = client.Do(apiRequest)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	decodeErr := json.NewDecoder(response.Body).Decode(&payload)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || decodeErr != nil || payload["ok"] != true {
		t.Errorf("API JSON response status=%d payload=%v decodeErr=%v", response.StatusCode, payload, decodeErr)
	}
	response, err = client.Get(pageBaseURL + "/api/v1/server/about.txt")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || !strings.Contains(response.Header.Get("Content-Type"), "text/plain") {
		t.Errorf("API .txt response = %d, Content-Type %q", response.StatusCode, response.Header.Get("Content-Type"))
	}
}

func TestTier1IDEAHomepageFeatureContent(t *testing.T) {
	request, err := http.NewRequest(http.MethodGet, pageBaseURL+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept", "text/html")
	response, err := (&http.Client{Timeout: 5 * time.Second}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	markup := string(body)
	for _, expected := range []string{
		"<title>Coding assistant workspace · casai</title>",
		"Ask the configured model to understand and work with a repository.",
		"Start a coding session",
		"casai ask",
		"Write a concise greeting",
	} {
		if response.StatusCode != http.StatusOK || readErr != nil || !strings.Contains(markup, expected) {
			t.Errorf("homepage missed IDEA content %q (status=%d readErr=%v)", expected, response.StatusCode, readErr)
		}
	}
}

func TestTier1EveryImplementedWebAPIAndAsset(t *testing.T) {
	client := &http.Client{Timeout: 5 * time.Second}
	apiPages := []string{"about", "help", "help/mcp", "privacy", "terms", "contact", "dpo", "healthz"}
	for _, slug := range apiPages {
		t.Run("api/"+strings.ReplaceAll(slug, "/", "_"), func(t *testing.T) {
			request, err := http.NewRequest(http.MethodGet, pageBaseURL+"/api/v1/server/"+slug, nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Accept", "application/json")
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != http.StatusOK {
				t.Fatalf("GET API page = %d, want 200", response.StatusCode)
			}
			var payload map[string]any
			if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
				t.Fatalf("decode API response: %v", err)
			}
			if slug != "healthz" && payload["ok"] != true {
				t.Errorf("API response ok = %v, want true", payload["ok"])
			}
			if slug == "healthz" && payload["status"] != "unknown" {
				t.Errorf("health response status = %v, want unknown fixture", payload["status"])
			}
		})
	}

	for _, path := range []string{"/manifest.json", "/manifest.webmanifest", "/sw.js", "/offline",
		"/static/common.css", "/static/components.css", "/static/public.css", "/static/js/app.js",
		"/static/js/sw.js", "/static/icons/icon-192.svg", "/static/icons/icon-512.svg"} {
		t.Run(strings.TrimPrefix(strings.ReplaceAll(path, "/", "_"), "_"), func(t *testing.T) {
			response, err := client.Get(pageBaseURL + path)
			if err != nil {
				t.Fatal(err)
			}
			body, readErr := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if readErr != nil {
				t.Fatal(readErr)
			}
			if response.StatusCode != http.StatusOK || len(body) == 0 {
				t.Fatalf("GET %s = (%d, %d bytes), want non-empty 200", path, response.StatusCode, len(body))
			}
		})
	}

	for _, test := range []struct {
		path string
		want int
	}{
		{path: "/server/instances/attach", want: http.StatusUnauthorized},
		{path: "/server/instances/create", want: http.StatusUnauthorized},
		{path: "/server/instances/close", want: http.StatusUnauthorized},
		{path: "/api/v1/server/contact", want: http.StatusAccepted},
	} {
		response, err := client.Post(pageBaseURL+test.path, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != test.want {
			t.Errorf("POST %s = %d, want %d", test.path, response.StatusCode, test.want)
		}
	}

	for _, path := range []string{"/server/about", "/api/v1/server/about", "/manifest.json", "/sw.js", "/static/common.css"} {
		request, err := http.NewRequest(http.MethodHead, pageBaseURL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if readErr != nil || response.StatusCode != http.StatusOK || len(body) != 0 {
			t.Errorf("HEAD %s = (%d, %d body bytes, %v), want 200 and empty body", path, response.StatusCode, len(body), readErr)
		}
	}
}

func TestTier1WebErrorAndMutationContracts(t *testing.T) {
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	for _, path := range []string{"/api/v1/server/home", "/api/v1/server/missing"} {
		request, err := http.NewRequest(http.MethodGet, pageBaseURL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Accept", "application/json")
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		var payload map[string]any
		decodeErr := json.Unmarshal(body, &payload)
		if response.StatusCode != http.StatusNotFound || readErr != nil || decodeErr != nil || payload["error"] != "NOT_FOUND" {
			t.Errorf("GET %s = (%d, %v, %v), want canonical JSON 404", path, response.StatusCode, payload, decodeErr)
		}
	}
	request, err := http.NewRequest(http.MethodGet, pageBaseURL+"/api/v1/server/preferences", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept", "application/json")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var preferences map[string]any
	decodeErr := json.NewDecoder(response.Body).Decode(&preferences)
	_ = response.Body.Close()
	data, dataOK := preferences["data"].(map[string]any)
	if response.StatusCode != http.StatusOK || decodeErr != nil || preferences["ok"] != true || !dataOK || data["theme"] == nil || data["lang"] == nil {
		t.Errorf("GET /api/v1/server/preferences = (%d, %v, %v), want canonical preference JSON", response.StatusCode, preferences, decodeErr)
	}
	request, err = http.NewRequest(http.MethodGet, pageBaseURL+"/server/missing", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept", "text/html")
	response, err = client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNotFound || readErr != nil || !strings.Contains(strings.ToLower(string(body)), "<main") || strings.Contains(strings.ToLower(string(body)), "goroutine ") || strings.Contains(strings.ToLower(string(body)), "panic:") {
		t.Errorf("GET /server/missing did not render a branded, stack-free error page")
	}
	traversal, err := client.Get(pageBaseURL + "/static/../../AI.md")
	if err != nil {
		t.Fatal(err)
	}
	traversalBody, readErr := io.ReadAll(traversal.Body)
	_ = traversal.Body.Close()
	if traversal.StatusCode != http.StatusNotFound || readErr != nil || strings.Contains(string(traversalBody), "# {PROJECT_NAME} GO HYBRID Specification") {
		t.Error("static traversal request returned project source")
	}
	request, err = http.NewRequest(http.MethodPost, pageBaseURL+"/api/v1/server/about", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err = client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	decodeErr = json.NewDecoder(response.Body).Decode(&payload)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusMethodNotAllowed || decodeErr != nil || payload["error"] != "METHOD_NOT_ALLOWED" {
		t.Errorf("POST read-only API = (%d, %v, %v), want 405 METHOD_NOT_ALLOWED", response.StatusCode, payload, decodeErr)
	}
	for _, path := range []string{"/server/preferences", "/server/consent"} {
		request, err := http.NewRequest(http.MethodPost, pageBaseURL+path, strings.NewReader("theme=light&choice=accept"))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusForbidden {
			t.Errorf("POST %s without CSRF = %d, want 403", path, response.StatusCode)
		}
	}
	request, err = http.NewRequest(http.MethodPost, pageBaseURL+"/server/privacy/consent", strings.NewReader("choice=accept"))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err = client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST legacy /server/privacy/consent = %d, want 405", response.StatusCode)
	}
}

func TestTier1Debug500PageRequiresOperatorAndRendersSafeSSR(t *testing.T) {
	client := &http.Client{Timeout: 5 * time.Second}
	request, err := http.NewRequest(http.MethodGet, pageBaseURL+"/debug/error500", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"essential":true}`)})
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	unauthorized, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil || response.StatusCode != http.StatusUnauthorized || strings.Contains(string(unauthorized), "Internal server error") || strings.Contains(string(unauthorized), "/debug/error500") {
		t.Fatalf("unauthenticated debug route exposed its result: status=%d readErr=%v", response.StatusCode, readErr)
	}

	request, err = http.NewRequest(http.MethodGet, pageBaseURL+"/debug/error500", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept", "text/html")
	request.Header.Set("Authorization", "Bearer "+fixtureOperatorToken)
	request.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
	response, err = client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	markup := string(body)
	for _, required := range []string{
		"<title>Internal server error · casai</title>",
		`<html lang="en"`,
		`<meta charset="utf-8">`,
		`name="viewport"`,
		"<main",
		`class="theme-light"`,
		"The server could not complete the request.",
	} {
		if response.StatusCode != http.StatusInternalServerError || readErr != nil || !strings.Contains(markup, required) {
			t.Errorf("authenticated debug 500 missed %q (status=%d readErr=%v)", required, response.StatusCode, readErr)
		}
	}
	if !strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "charset=utf-8") {
		t.Errorf("debug 500 Content-Type = %q, want UTF-8 charset", response.Header.Get("Content-Type"))
	}
	if strings.Contains(strings.ToLower(markup), "goroutine ") || strings.Contains(strings.ToLower(markup), "panic:") || strings.Contains(markup, "src/server/") {
		t.Error("debug 500 page exposed a stack trace or source path")
	}
}

func TestTier3Debug500PageRendersInBrowserWithoutScriptErrors(t *testing.T) {
	ctx, cancel := browserContext(t)
	defer cancel()
	var scriptErrors []string
	var scriptErrorMu sync.Mutex
	if err := chromedp.Listen(ctx, func(event any) {
		scriptErrorMu.Lock()
		defer scriptErrorMu.Unlock()
		if console, ok := event.(*runtime.EventConsoleAPICalled); ok && console.Type == runtime.ConsoleAPICalledTypeError {
			scriptErrors = append(scriptErrors, "console error")
		}
		if _, ok := event.(*runtime.EventExceptionThrown); ok {
			scriptErrors = append(scriptErrors, "uncaught exception")
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Do(ctx,
		chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
			_, err := cdp.Call(ctx, target, network.SetExtraHTTPHeaders, network.SetExtraHTTPHeadersParams{
				Headers: network.Headers{"Authorization": "Bearer " + fixtureOperatorToken},
			})
			return err
		}),
		chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
			_, err := cdp.Call(ctx, target, network.SetCookie, network.SetCookieParams{Name: "theme", Value: "dark", URL: pageBaseURL})
			return err
		}),
		chromedp.Navigate(pageBaseURL+"/debug/error500"),
		chromedp.WaitVisible("main h1"),
	); err != nil {
		captureFailure(t, ctx)
		t.Fatal(err)
	}
	className, err := chromedp.Run(ctx, chromedp.AttributeValue("html", "class"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(className.Value, "theme-dark") {
		t.Errorf("browser 500 page ignored its dark theme: class=%q", className.Value)
	}
	background, err := chromedp.Run(ctx, chromedp.Evaluate[string](`getComputedStyle(document.body).backgroundColor`))
	if err != nil || background == "" {
		t.Errorf("browser 500 page has no computed themed background: %q (%v)", background, err)
	}
	scriptErrorMu.Lock()
	defer scriptErrorMu.Unlock()
	if len(scriptErrors) != 0 {
		t.Errorf("browser reported JavaScript errors on the 500 page: %v", scriptErrors)
	}
}

func TestTier3InlineSystemTokenValidation(t *testing.T) {
	ctx, cancel := browserContext(t)
	defer cancel()
	if err := chromedp.Do(ctx,
		chromedp.Navigate(pageBaseURL+"/server/auth/login"),
		chromedp.WaitVisible("#system-token"),
	); err != nil {
		captureFailure(t, ctx)
		t.Fatal(err)
	}
	validity, err := chromedp.Run(ctx, chromedp.Evaluate[bool](`document.querySelector('#system-token').checkValidity()`))
	if err != nil {
		t.Fatal(err)
	}
	if validity {
		t.Error("empty system token passed native inline form validation")
	}
	required, err := chromedp.Run(ctx, chromedp.AttributeValue("#system-token", "required"))
	if err != nil || !required.Exists {
		t.Errorf("system token input is not marked required: exists=%t err=%v", required.Exists, err)
	}
}

func TestApplicationServerHealthAndPageIntegration(t *testing.T) {
	client := &http.Client{Timeout: 5 * time.Second}
	healthRequest, err := http.NewRequest(http.MethodGet, baseURL+"/api/v1/server/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	healthRequest.Header.Set("Accept", "application/json")
	response, err := client.Do(healthRequest)
	if err != nil {
		t.Fatal(err)
	}
	var health map[string]any
	decodeErr := json.NewDecoder(response.Body).Decode(&health)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || decodeErr != nil {
		t.Errorf("application health API status=%d decodeErr=%v", response.StatusCode, decodeErr)
	}
	for _, route := range publicPages {
		if route == "/server/auth/login" {
			continue
		}
		request, err := http.NewRequest(http.MethodGet, baseURL+route, nil)
		if err != nil {
			t.Errorf("application server GET %s: %v", route, err)
			continue
		}
		request.Header.Set("Accept", "text/html")
		response, err := client.Do(request)
		if err != nil {
			t.Errorf("application server GET %s: %v", route, err)
			continue
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Errorf("application server GET %s = %d, want 200", route, response.StatusCode)
		}
	}
}

func TestTier1SystemTokenLoginAndFixtureInstanceSwitch(t *testing.T) {
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	loginRequest, err := http.NewRequest(http.MethodGet, pageBaseURL+"/server/auth/login", nil)
	if err != nil {
		t.Fatal(err)
	}
	loginRequest.Header.Set("Accept", "text/html")
	loginResponse, err := client.Do(loginRequest)
	if err != nil {
		t.Fatal(err)
	}
	loginHTML, err := io.ReadAll(loginResponse.Body)
	_ = loginResponse.Body.Close()
	if err != nil || loginResponse.StatusCode != http.StatusOK {
		t.Fatalf("GET login = (%d, %v)", loginResponse.StatusCode, err)
	}
	csrf := hiddenFormValue(string(loginHTML), "csrf_token")
	if csrf == "" {
		t.Fatal("server-rendered login form has no CSRF token")
	}
	csrfCookie := ""
	for _, cookie := range loginResponse.Cookies() {
		if cookie.Name == "csrf_token" {
			csrfCookie = cookie.Value
		}
	}
	if csrfCookie == "" || csrfCookie != csrf {
		t.Fatalf("login CSRF input and cookie disagree: input present=%t cookie present=%t", csrf != "", csrfCookie != "")
	}

	login := url.Values{"csrf_token": {csrf}, "token": {fixtureSystemToken}}
	request, err := http.NewRequest(http.MethodPost, pageBaseURL+"/server/auth/login", strings.NewReader(login.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(&http.Cookie{Name: "csrf_token", Value: csrfCookie})
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/" {
		t.Fatalf("valid sys_ login = (%d, %q), want 303 /", response.StatusCode, response.Header.Get("Location"))
	}
	var sessionCookie *http.Cookie
	for _, cookie := range response.Cookies() {
		if cookie.Name == "casai_user_session" {
			sessionCookie = cookie
		}
	}
	if sessionCookie == nil || !sessionCookie.HttpOnly || !sessionCookie.Secure || sessionCookie.Value == fixtureSystemToken {
		t.Fatal("valid sys_ login did not establish an opaque secure HttpOnly session")
	}

	request, err = http.NewRequest(http.MethodGet, pageBaseURL+"/server/instances", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept", "text/html")
	request.AddCookie(sessionCookie)
	response, err = client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	instanceHTML, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || err != nil || !strings.Contains(string(instanceHTML), "Fixture Build Session") {
		t.Fatalf("authenticated fixture page = (%d, %v)", response.StatusCode, err)
	}

	request, err = http.NewRequest(http.MethodGet, pageBaseURL+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept", "text/html")
	request.AddCookie(sessionCookie)
	response, err = client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	rootHTML, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(rootHTML), "Fixture Build Session") {
		t.Fatalf("authenticated root did not render fixture instance: status=%d err=%v", response.StatusCode, err)
	}
	csrf = hiddenFormValue(string(rootHTML), "csrf_token")
	request, err = http.NewRequest(http.MethodPost, pageBaseURL+"/server/instances/attach", strings.NewReader(url.Values{
		"csrf_token": {csrf}, "instance": {"fixture-build"},
	}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(sessionCookie)
	request.AddCookie(&http.Cookie{Name: "csrf_token", Value: csrf})
	response, err = client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/?instance=fixture-build" || instanceFixture.attached != "fixture-build" {
		t.Fatalf("fixture switch = (%d, %q, %q)", response.StatusCode, response.Header.Get("Location"), instanceFixture.attached)
	}

	invalid := url.Values{"csrf_token": {csrf}, "token": {"sys_ffffffffffffffffffffffffffffffff"}}
	request, err = http.NewRequest(http.MethodPost, pageBaseURL+"/server/auth/login", strings.NewReader(invalid.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: "csrf_token", Value: csrf})
	response, err = client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil || response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/server/auth/login?error=invalid" || strings.Contains(strings.ToLower(string(body)), "e2e-user") {
		t.Fatalf("invalid sys_ login leaked identity or returned non-generic result: status=%d location=%q err=%v", response.StatusCode, response.Header.Get("Location"), readErr)
	}
}

func TestTier1RecursiveInternalLinkCrawlFromRoot(t *testing.T) {
	ctx, cancel := browserContext(t)
	defer cancel()
	baseAddress, err := url.Parse(pageBaseURL)
	if err != nil || baseAddress.Host == "" {
		t.Fatalf("invalid E2E page URL %q: %v", pageBaseURL, err)
	}
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	queue := []string{"/"}
	visited := make(map[string]struct{})
	for len(queue) > 0 {
		route := queue[0]
		queue = queue[1:]
		if _, seen := visited[route]; seen {
			continue
		}
		visited[route] = struct{}{}
		requestURL := pageBaseURL + route
		response, err := client.Get(requestURL)
		if err != nil {
			t.Errorf("GET internal route %s: %v", route, err)
			continue
		}
		body, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if readErr != nil {
			t.Errorf("read internal route %s: %v", route, readErr)
			continue
		}
		if response.StatusCode >= http.StatusBadRequest {
			t.Errorf("internal route %s returned %d", route, response.StatusCode)
			continue
		}
		if !strings.Contains(response.Header.Get("Content-Type"), "text/html") {
			continue
		}
		if err := chromedp.Do(ctx, chromedp.Navigate(requestURL), chromedp.WaitReady("body")); err != nil {
			captureFailure(t, ctx)
			t.Errorf("browser navigate internal route %s: %v", route, err)
			continue
		}
		links, err := chromedp.Run(ctx, chromedp.Evaluate[[]string](`Array.from(document.querySelectorAll('a[href]')).map((link) => link.href)`))
		if err != nil {
			t.Errorf("collect links from %s: %v", route, err)
			continue
		}
		for _, raw := range links {
			link, err := url.Parse(raw)
			if err != nil || link.Host != baseAddress.Host || (link.Scheme != "http" && link.Scheme != "https") {
				continue
			}
			child := link.EscapedPath()
			if child == "" {
				child = "/"
			}
			if link.RawQuery != "" {
				child += "?" + link.RawQuery
			}
			if _, seen := visited[child]; !seen {
				queue = append(queue, child)
			}
		}
		_ = body
	}
	if _, found := visited["/"]; !found {
		t.Error("recursive crawl did not start at /")
	}
}

func TestTier2InvalidSystemTokenRendersGenericServerError(t *testing.T) {
	client := &http.Client{Timeout: 5 * time.Second}
	request, err := http.NewRequest(http.MethodGet, pageBaseURL+"/server/auth/login", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept", "text/html")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	markup, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("GET login form = (%d, %v)", response.StatusCode, err)
	}
	csrf := hiddenFormValue(string(markup), "csrf_token")
	if csrf == "" {
		t.Fatal("login form has no server-rendered CSRF token")
	}
	request, err = http.NewRequest(http.MethodPost, pageBaseURL+"/server/auth/login", strings.NewReader(url.Values{
		"csrf_token": {csrf}, "token": {"sys_ffffffffffffffffffffffffffffffff"},
	}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: "csrf_token", Value: csrf})
	response, err = client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || !strings.Contains(response.Request.URL.String(), "/server/auth/login?error=invalid") {
		_ = response.Body.Close()
		t.Fatalf("invalid token final response = (%d, %q)", response.StatusCode, response.Request.URL.String())
	}
	page, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err == nil {
		markup := strings.ToLower(string(page))
		if !strings.Contains(markup, "enter a system-user token to continue") || strings.Contains(markup, "e2e-user") || strings.Contains(markup, fixtureSystemToken) || strings.Contains(markup, "unknown user") || strings.Contains(markup, "user not found") {
			t.Errorf("invalid token did not render a generic login failure page")
		}
	}
}

func TestTier3KeyboardCanUseSkipLinks(t *testing.T) {
	ctx, cancel := browserContext(t)
	defer cancel()
	if err := chromedp.Do(ctx, chromedp.Navigate(pageBaseURL+"/"), chromedp.WaitVisible("body"), chromedp.KeyEvent("\t")); err != nil {
		captureFailure(t, ctx)
		t.Fatalf("focus the first skip link with Tab: %v", err)
	}
	activeHref, err := chromedp.Run(ctx, chromedp.Evaluate[string](`document.activeElement.getAttribute('href')`))
	if err != nil || activeHref != "#main-content" {
		t.Fatalf("first Tab focused %q, want #main-content (error: %v)", activeHref, err)
	}
	if err := chromedp.Do(ctx, chromedp.KeyEvent("\t")); err != nil {
		captureFailure(t, ctx)
		t.Fatalf("focus the second skip link with Tab: %v", err)
	}
	activeHref, err = chromedp.Run(ctx, chromedp.Evaluate[string](`document.activeElement.getAttribute('href')`))
	if err != nil || activeHref != "#navigation" {
		t.Fatalf("second Tab focused %q, want #navigation (error: %v)", activeHref, err)
	}
	if err := chromedp.Do(ctx, chromedp.KeyEvent("\t", chromedp.KeyModifiers(chromedp.ModifierShift))); err != nil {
		captureFailure(t, ctx)
		t.Fatalf("focus the previous skip link with Shift+Tab: %v", err)
	}
	activeHref, err = chromedp.Run(ctx, chromedp.Evaluate[string](`document.activeElement.getAttribute('href')`))
	if err != nil || activeHref != "#main-content" {
		t.Fatalf("Shift+Tab focused %q, want #main-content (error: %v)", activeHref, err)
	}
	if err := chromedp.Do(ctx, chromedp.KeyEvent("\t")); err != nil {
		captureFailure(t, ctx)
		t.Fatalf("return to the navigation skip link with Tab: %v", err)
	}
	if err := chromedp.Do(ctx, chromedp.KeyEvent("\r")); err != nil {
		captureFailure(t, ctx)
		t.Fatalf("activate the navigation skip link with Enter: %v", err)
	}
	hash, err := chromedp.Run(ctx, chromedp.Evaluate[string](`window.location.hash`))
	if err != nil || hash != "#navigation" {
		t.Fatalf("Enter activated navigation skip link to %q, want #navigation (error: %v)", hash, err)
	}
}

func TestTier3AutoThemeAnd375PixelNavigation(t *testing.T) {
	ctx, cancel := browserContext(t)
	defer cancel()
	var backgrounds []string
	for _, preference := range []string{"light", "dark"} {
		if err := chromedp.Do(ctx,
			chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
				_, err := cdp.Call(ctx, target, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
					Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: preference}},
				})
				return err
			}),
			chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
				_, err := cdp.Call(ctx, target, network.SetCookie, network.SetCookieParams{Name: "theme", Value: "auto", URL: pageBaseURL})
				return err
			}),
			chromedp.EmulateViewport(375, 812),
			chromedp.Navigate(pageBaseURL+"/"),
			chromedp.WaitVisible("main h1"),
		); err != nil {
			captureFailure(t, ctx)
			t.Fatalf("render auto theme with %s system preference: %v", preference, err)
		}
		className, err := chromedp.Run(ctx, chromedp.AttributeValue("html", "class"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(className.Value, "theme-dark") || strings.Contains(className.Value, "theme-light") {
			t.Errorf("auto theme forced a palette class: %q", className.Value)
		}
		background, err := chromedp.Run(ctx, chromedp.Evaluate[string](`getComputedStyle(document.body).backgroundColor`))
		if err != nil {
			t.Fatal(err)
		}
		backgrounds = append(backgrounds, background)
		dimensions, err := chromedp.Run(ctx, chromedp.Evaluate[struct {
			Viewport int `json:"viewport"`
			Content  int `json:"content"`
		}](`({viewport: window.innerWidth, content: document.documentElement.scrollWidth})`))
		if err != nil {
			t.Fatal(err)
		}
		if dimensions.Content > dimensions.Viewport || dimensions.Viewport != 375 {
			t.Errorf("root overflows at 375px: content=%d viewport=%d", dimensions.Content, dimensions.Viewport)
		}
		if err := chromedp.Do(ctx, chromedp.Click("label.nav-toggle"), chromedp.WaitVisible("#nav-panel a.nav-link")); err != nil {
			captureFailure(t, ctx)
			t.Errorf("navigation is unusable at 375px with %s system preference: %v", preference, err)
		}
	}
	if len(backgrounds) != 2 || backgrounds[0] == backgrounds[1] {
		t.Errorf("auto theme ignored system color preference: backgrounds=%v", backgrounds)
	}
}

func hiddenFormValue(markup, name string) string {
	needle := `name="` + name + `" value="`
	start := strings.Index(markup, needle)
	if start < 0 {
		return ""
	}
	start += len(needle)
	end := strings.IndexByte(markup[start:], '"')
	if end < 0 {
		return ""
	}
	return markup[start : start+end]
}

func TestTier2NoJavaScriptNativeFormsAndCSRF(t *testing.T) {
	ctx, cancel := browserContext(t)
	defer cancel()
	if err := chromedp.Do(ctx,
		chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
			_, err := cdp.Call(ctx, target, emulation.SetScriptExecutionDisabled, emulation.SetScriptExecutionDisabledParams{Value: true})
			return err
		}),
		chromedp.Navigate(pageBaseURL+"/"),
		chromedp.WaitVisible("main h1"),
		chromedp.Click("#cookie-consent button[name=choice][value=accept]"),
		chromedp.WaitVisible("form.theme-toggle-form button[type=submit]"),
		chromedp.Click("form.theme-toggle-form button[type=submit]"),
		chromedp.WaitVisible("html.theme-light"),
	); err != nil {
		captureFailure(t, ctx)
		t.Fatal(err)
	}
	htmlClass, err := chromedp.Run(ctx, chromedp.AttributeValue("html", "class"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(htmlClass.Value, "theme-light") {
		themeCookie := ""
		consentCookie := ""
		targetTheme := ""
		_, cookieErr := chromedp.Run(ctx, chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
			cookies, err := cdp.Call(ctx, target, network.GetCookies, network.GetCookiesParams{URLs: []string{pageBaseURL}})
			if err != nil {
				return err
			}
			for _, cookie := range cookies.Cookies {
				if cookie.Name == "theme" {
					themeCookie = cookie.Value
				}
				if cookie.Name == "cookie_consent" {
					consentCookie = cookie.Value
				}
			}
			return nil
		}))
		targetTheme, _ = chromedp.Run(ctx, chromedp.Evaluate[string](`document.querySelector('form.theme-toggle-form input[name="theme"]')?.value || ""`))
		currentURL, _ := chromedp.Run(ctx, chromedp.Evaluate[string](`location.href`))
		mainText, _ := chromedp.Run(ctx, chromedp.Text("main"))
		if cookieErr != nil {
			t.Fatalf("no-JS preferences form did not apply light theme; html class=%q; reading cookies: %v", htmlClass.Value, cookieErr)
		}
		t.Fatalf("no-JS preferences form did not apply light theme; html class=%q; theme cookie=%q; consent cookie=%q; next theme=%q; url=%q; main=%q", htmlClass.Value, themeCookie, consentCookie, targetTheme, currentURL, mainText)
	}

	request, err := http.NewRequest(http.MethodPost, pageBaseURL+"/server/preferences", strings.NewReader("theme=light&lang=auto"))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Errorf("POST without CSRF = %d, want 403", response.StatusCode)
	}
}

func TestTier3FullBrowserAssetsI18nAndResponsiveLayout(t *testing.T) {
	ctx, cancel := browserContext(t)
	defer cancel()
	var browserErrors []string
	var failedRequests []string
	requestURLs := make(map[network.RequestID]string)
	var eventMu sync.Mutex
	if err := chromedp.Listen(ctx, func(event any) {
		eventMu.Lock()
		defer eventMu.Unlock()
		if requested, ok := event.(*network.EventRequestWillBeSent); ok {
			requestURLs[requested.RequestID] = requested.Request.URL
		}
		if console, ok := event.(*runtime.EventConsoleAPICalled); ok && console.Type == runtime.ConsoleAPICalledTypeError {
			browserErrors = append(browserErrors, "console error")
		}
		if _, ok := event.(*runtime.EventExceptionThrown); ok {
			browserErrors = append(browserErrors, "uncaught JavaScript exception")
		}
		if failed, ok := event.(*network.EventLoadingFailed); ok {
			failedRequests = append(failedRequests, failed.ErrorText+" "+requestURLs[failed.RequestID])
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Do(ctx,
		chromedp.Navigate(pageBaseURL+"/server/auth/login"),
		chromedp.WaitVisible("#system-token"),
		chromedp.SetValue("#system-token", fixtureSystemToken),
		chromedp.Click("form[action='/server/auth/login'] button[type=submit]"),
		chromedp.WaitVisible(".profile-menu"),
	); err != nil {
		captureFailure(t, ctx)
		t.Fatalf("browser system-token login: %v", err)
	}
	observedAssets := make(map[string]struct{})
	for _, route := range append(append([]string{}, publicPages...), "/offline") {
		if err := chromedp.Do(ctx, chromedp.Navigate(pageBaseURL+route), chromedp.WaitVisible("main h1")); err != nil {
			captureFailure(t, ctx)
			t.Errorf("navigate %s: %v", route, err)
			continue
		}
		resources, err := chromedp.Run(ctx, chromedp.Evaluate[[]string](`performance.getEntriesByType('resource').map((entry) => entry.name)`))
		if err != nil {
			t.Errorf("collect rendered resources from %s: %v", route, err)
			continue
		}
		for _, resource := range resources {
			parsed, err := url.Parse(resource)
			if err == nil && parsed.Host == baseAddressHost(pageBaseURL) && parsed.Path != "" {
				path := parsed.EscapedPath()
				if parsed.RawQuery != "" {
					path += "?" + parsed.RawQuery
				}
				observedAssets[path] = struct{}{}
			}
		}
	}
	apiPaths := append([]string{"contact", "healthz"}, web.PublicPageAPISlugs()...)
	for _, slug := range apiPaths {
		if err := chromedp.Do(ctx,
			chromedp.Navigate(pageBaseURL+"/server/about"),
		); err != nil {
			t.Errorf("browser API request %s: %v", slug, err)
			continue
		}
		apiURL := pageBaseURL + "/api/v1/server/" + slug
		status, err := chromedp.Run(ctx, chromedp.Evaluate[int](`(async (path) => (await fetch(path + "?query=%7B%20health%20%7B%20status%20%7D%20%7D")).status)(`+fmt.Sprintf("%q", apiURL)+`)`, chromedp.EvalAwaitPromise))
		if err != nil {
			t.Errorf("browser API request %s: %v", slug, err)
		} else if status != http.StatusOK {
			t.Errorf("browser API request %s returned %d, want 200", slug, status)
		}
	}
	if err := chromedp.Do(ctx,
		chromedp.Navigate(pageBaseURL+"/"),
		chromedp.WaitVisible(".profile-menu"),
	); err != nil {
		captureFailure(t, ctx)
		t.Fatalf("return to authenticated instance page: %v", err)
	}
	if _, err := chromedp.Run(ctx, chromedp.Evaluate[bool](`new Promise((resolve) => {
			if (document.readyState === "complete") resolve(true);
			else window.addEventListener("load", () => resolve(true), {once: true});
		})`, chromedp.EvalAwaitPromise)); err != nil {
		captureFailure(t, ctx)
		t.Fatalf("wait for authenticated instance page scripts: %v", err)
	}
	for _, path := range []string{"/server/instances/attach", "/server/instances/create", "/server/instances/close"} {
		requestURL, err := json.Marshal(path)
		if err != nil {
			t.Fatal(err)
		}
		status, err := chromedp.Run(ctx, chromedp.Evaluate[struct {
			Status       int  `json:"status"`
			Redirected   bool `json:"redirected"`
			HasToken     bool `json:"hasToken"`
			HasCookie    bool `json:"hasCookie"`
			TokenMatches bool `json:"tokenMatches"`
		}](`(async (path) => {
			const form = document.querySelector('form[action="' + path + '"]');
			if (!form) return {status: 0, redirected: false, hasToken: false, hasCookie: false, tokenMatches: false};
			form.dispatchEvent(new Event("submit", {bubbles: true, cancelable: true}));
			const token = form.querySelector('input[name="csrf_token"]')?.value || "";
			const cookie = document.cookie.split("; ").find((value) => value.startsWith("csrf_token="))?.slice("csrf_token=".length) || "";
			const fields = new URLSearchParams(new FormData(form));
			if (path.endsWith("attach") || path.endsWith("close")) fields.set("instance", "fixture-build");
			const response = await fetch(path, {method: "POST", body: fields, credentials: "same-origin"});
			return {status: response.status, redirected: response.redirected, hasToken: token.length > 0, hasCookie: cookie.length > 0, tokenMatches: token === cookie};
		})(`+string(requestURL)+`)`, chromedp.EvalAwaitPromise))
		if err != nil {
			t.Errorf("browser POST %s: %v", path, err)
		} else if status.Status != http.StatusOK || !status.Redirected {
			t.Errorf("browser POST %s returned (%d, redirected=%t, token=%t, cookie=%t, match=%t), want followed 303", path, status.Status, status.Redirected, status.HasToken, status.HasCookie, status.TokenMatches)
		}
	}
	contactStatus, err := chromedp.Run(ctx, chromedp.Evaluate[int](`(async () => (await fetch("/api/v1/server/contact", {method: "POST", body: "{}"})).status)()`, chromedp.EvalAwaitPromise))
	if err != nil || contactStatus != http.StatusAccepted {
		t.Errorf("browser POST /api/v1/server/contact returned (%d, %v), want 202", contactStatus, err)
	}
	visitedLinks := make(map[string]struct{})
	baseAddress, parseErr := url.Parse(pageBaseURL)
	if parseErr != nil {
		t.Fatalf("parse E2E base URL: %v", parseErr)
	}
	for _, route := range publicPages {
		if err := chromedp.Do(ctx,
			chromedp.Navigate(pageBaseURL+route),
		); err != nil {
			t.Errorf("collect internal links from %s: %v", route, err)
			continue
		}
		links, err := chromedp.Run(ctx, chromedp.Evaluate[[]string](`Array.from(document.querySelectorAll('a[href]')).map((link) => link.href)`))
		if err != nil {
			t.Errorf("collect internal links from %s: %v", route, err)
			continue
		}
		for _, rawLink := range links {
			parsed, err := url.Parse(rawLink)
			if err != nil || parsed.Host != baseAddress.Host {
				continue
			}
			link := parsed.Path
			if link == "" {
				link = "/"
			}
			if _, exists := visitedLinks[link]; exists {
				continue
			}
			visitedLinks[link] = struct{}{}
			response, err := (&http.Client{Timeout: 5 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}).Get(pageBaseURL + link)
			if err != nil {
				t.Errorf("follow internal link %s: %v", link, err)
				continue
			}
			_ = response.Body.Close()
			if response.StatusCode >= http.StatusBadRequest {
				t.Errorf("internal link %s returned %d", link, response.StatusCode)
			}
		}
	}
	if err := chromedp.Do(ctx, chromedp.Navigate(pageBaseURL+"/server/about"), chromedp.WaitVisible("main h1")); err != nil {
		captureFailure(t, ctx)
		t.Fatal(err)
	}
	englishHeading, err := chromedp.Run(ctx, chromedp.Text("main h1"))
	if err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Do(ctx, chromedp.Navigate(pageBaseURL+"/server/about?lang=es"), chromedp.WaitVisible("main h1")); err != nil {
		captureFailure(t, ctx)
		t.Fatal(err)
	}
	spanishHeading, err := chromedp.Run(ctx, chromedp.Text("main h1"))
	if err != nil {
		t.Fatal(err)
	}
	documentLanguage, err := chromedp.Run(ctx, chromedp.AttributeValue("html", "lang"))
	if err != nil {
		t.Fatal(err)
	}
	if documentLanguage.Value != "es" {
		t.Errorf("language = %q, want es", documentLanguage.Value)
	}
	if englishHeading == spanishHeading || spanishHeading == "" {
		t.Errorf("language switch did not change page text: English %q, Spanish %q", englishHeading, spanishHeading)
	}
	type headerLayout struct {
		Language     string  `json:"language"`
		Direction    string  `json:"direction"`
		HeaderDir    string  `json:"headerDir"`
		Viewport     float64 `json:"viewport"`
		ContentWidth float64 `json:"contentWidth"`
		BrandLeft    float64 `json:"brandLeft"`
		ActionsLeft  float64 `json:"actionsLeft"`
	}
	measureHeader := func(language string, width int) (headerLayout, error) {
		if err := chromedp.Do(ctx,
			chromedp.EmulateViewport(int64(width), 812),
			chromedp.Navigate(pageBaseURL+"/server/about?lang="+language),
			chromedp.WaitVisible("main h1"),
		); err != nil {
			return headerLayout{}, err
		}
		return chromedp.Run(ctx, chromedp.Evaluate[headerLayout](`(() => {
            const brand = document.querySelector('.site-brand').getBoundingClientRect();
            const actions = document.querySelector('.site-header-actions').getBoundingClientRect();
            return {
                language: document.documentElement.lang,
                direction: document.documentElement.dir,
                headerDir: getComputedStyle(document.querySelector('.site-header')).direction,
                viewport: window.innerWidth,
                contentWidth: document.documentElement.scrollWidth,
                brandLeft: brand.left,
                actionsLeft: actions.left,
            };
        })()`))
	}
	for _, width := range []int{320, 768, 1280} {
		ltrLayout, err := measureHeader("en", width)
		if err != nil {
			captureFailure(t, ctx)
			t.Errorf("measure LTR header at %dpx: %v", width, err)
			continue
		}
		if ltrLayout.Language != "en" || ltrLayout.Direction != "ltr" || ltrLayout.HeaderDir != "ltr" {
			t.Errorf("LTR document/header at %dpx = %q/%q/%q", width, ltrLayout.Language, ltrLayout.Direction, ltrLayout.HeaderDir)
		}
		if ltrLayout.ContentWidth > ltrLayout.Viewport || ltrLayout.BrandLeft >= ltrLayout.ActionsLeft {
			t.Errorf("LTR header did not fit and align at %dpx: %+v", width, ltrLayout)
		}
		rtlLayout, err := measureHeader("ar", width)
		if err != nil {
			captureFailure(t, ctx)
			t.Errorf("measure RTL header at %dpx: %v", width, err)
			continue
		}
		if rtlLayout.Language != "ar" || rtlLayout.Direction != "rtl" || rtlLayout.HeaderDir != "rtl" {
			t.Errorf("RTL document/header at %dpx = %q/%q/%q", width, rtlLayout.Language, rtlLayout.Direction, rtlLayout.HeaderDir)
		}
		if rtlLayout.ContentWidth > rtlLayout.Viewport || rtlLayout.BrandLeft <= rtlLayout.ActionsLeft {
			t.Errorf("RTL header did not mirror and fit at %dpx: %+v", width, rtlLayout)
		}
	}
	themeBackgrounds := make(map[string]string)
	for _, theme := range []string{"dark", "light", "auto"} {
		if err := chromedp.Do(ctx,
			chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
				_, err := cdp.Call(ctx, target, network.SetCookie, network.SetCookieParams{Name: "theme", Value: theme, URL: pageBaseURL})
				return err
			}),
			chromedp.Navigate(pageBaseURL+"/server/about"),
			chromedp.WaitVisible("main h1"),
		); err != nil {
			captureFailure(t, ctx)
			t.Errorf("render %s theme: %v", theme, err)
			continue
		}
		className, err := chromedp.Run(ctx, chromedp.AttributeValue("html", "class"))
		if err != nil {
			t.Errorf("read %s theme styles: %v", theme, err)
			continue
		}
		background, err := chromedp.Run(ctx, chromedp.Evaluate[string](`getComputedStyle(document.body).backgroundColor`))
		if err != nil {
			t.Errorf("read %s theme styles: %v", theme, err)
			continue
		}
		themeBackgrounds[theme] = background
		if theme == "dark" && !strings.Contains(className.Value, "theme-dark") {
			t.Errorf("dark theme class = %q", className.Value)
		}
		if theme == "light" && !strings.Contains(className.Value, "theme-light") {
			t.Errorf("light theme class = %q", className.Value)
		}
		if theme == "auto" && (strings.Contains(className.Value, "theme-light") || strings.Contains(className.Value, "theme-dark")) {
			t.Errorf("auto theme unexpectedly forces a palette class: %q", className.Value)
		}
	}
	if themeBackgrounds["dark"] == "" || themeBackgrounds["light"] == "" || themeBackgrounds["dark"] == themeBackgrounds["light"] {
		t.Errorf("dark/light computed backgrounds did not differ: %v", themeBackgrounds)
	}
	type viewportDimensions struct {
		Viewport int      `json:"viewport"`
		Content  int      `json:"content"`
		Overflow []string `json:"overflow"`
	}
	for _, theme := range []string{"dark", "light"} {
		for _, route := range append(append([]string{}, publicPages...), "/offline") {
			for _, width := range []int{320, 639, 640, 767, 768, 1023, 1024, 1279, 1280, 1920} {
				if err := chromedp.Do(ctx,
					chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
						_, err := cdp.Call(ctx, target, network.SetCookie, network.SetCookieParams{Name: "theme", Value: theme, URL: pageBaseURL})
						return err
					}),
					chromedp.EmulateViewport(int64(width), 812),
					chromedp.Navigate(pageBaseURL+route),
					chromedp.WaitVisible("main h1"),
				); err != nil {
					captureFailure(t, ctx)
					t.Errorf("render %s at %dpx in %s theme: %v", route, width, theme, err)
					continue
				}
				dimensions, err := chromedp.Run(ctx, chromedp.Evaluate[viewportDimensions](`({viewport: window.innerWidth, content: document.documentElement.scrollWidth, overflow: Array.from(document.querySelectorAll('body *')).map((element) => ({element, right: element.getBoundingClientRect().right})).filter(({right}) => right > window.innerWidth + 1).slice(0, 8).map(({element, right}) => element.tagName.toLowerCase() + (element.id ? '#' + element.id : '') + (element.className && typeof element.className === 'string' ? '.' + element.className.trim().replace(/\s+/g, '.') : '') + ':' + Math.round(right))})`))
				if err != nil {
					t.Errorf("measure %s at %dpx in %s theme: %v", route, width, theme, err)
					continue
				}
				if dimensions.Content > dimensions.Viewport {
					t.Errorf("%s overflows at %dpx in %s theme: content width %d; elements=%v", route, width, theme, dimensions.Content, dimensions.Overflow)
				}
			}
		}
	}
	eventMu.Lock()
	defer eventMu.Unlock()
	if len(browserErrors) != 0 {
		t.Errorf("browser reported JavaScript errors: %v", browserErrors)
	}
	if len(failedRequests) != 0 {
		t.Errorf("browser reported failed requests: %v", failedRequests)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	for asset := range observedAssets {
		response, err := client.Get(pageBaseURL + asset)
		if err != nil {
			t.Errorf("GET %s: %v", asset, err)
			continue
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", asset, response.StatusCode)
		}
	}
}

func baseAddressHost(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return parsed.Host
}

func browserContext(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	endpoint := os.Getenv("CHROME_WS_URL")
	if endpoint == "" {
		t.Fatal("CHROME_WS_URL is required; run through tests/e2e.sh")
	}
	allocator, cancelAllocator := chromedpremote.NewAllocator(context.Background(), endpoint)
	ctx, cancelBrowser := chromedp.NewContext(allocator)
	ctx, cancelTimeout := context.WithTimeout(ctx, 5*time.Minute)
	if err := chromedp.Do(ctx,
		chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
			_, err := cdp.Call(ctx, target, network.ClearBrowserCookies, cdp.Empty{})
			return err
		}),
	); err != nil {
		cancelTimeout()
		cancelBrowser()
		cancelAllocator()
		t.Fatal(err)
	}
	return ctx, func() {
		cancelTimeout()
		cancelBrowser()
		cancelAllocator()
	}
}

func captureFailure(t *testing.T, ctx context.Context) {
	t.Helper()
	root := os.Getenv("E2E_ARTIFACT_DIR")
	if root == "" {
		return
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Errorf("create E2E artifact directory: %v", err)
		return
	}
	name := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	screenshot, err := chromedp.Run(ctx, chromedp.CaptureScreenshot())
	if err == nil {
		if err := os.WriteFile(filepath.Join(root, name+".png"), screenshot, 0o600); err != nil {
			t.Errorf("write E2E screenshot: %v", err)
		}
	}
	markup, err := chromedp.Run(ctx, chromedp.OuterHTML("html"))
	if err == nil {
		if err := os.WriteFile(filepath.Join(root, name+".html"), []byte(markup), 0o600); err != nil {
			t.Errorf("write E2E page HTML: %v", err)
		}
	}
}

func TestPageRouteURLParsing(t *testing.T) {
	parsed, err := url.Parse(pageBaseURL)
	if err != nil || parsed.Host == "" {
		t.Fatalf("invalid E2E base URL %q: %v", baseURL, err)
	}
}
