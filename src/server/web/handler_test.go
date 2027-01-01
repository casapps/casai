package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/casapps/casai/src/common/i18n"
)

func TestSafeReturnToRejectsExternalAndAmbiguousTargets(t *testing.T) {
	for _, target := range []string{"", "relative", "//evil.example", "/\\evil.example", "/server/about\\evil", "/server/about\r\nLocation: https://evil.example"} {
		if got := safeReturnTo(target); got != "/server/preferences" {
			t.Errorf("safeReturnTo(%q) = %q, want the local fallback", target, got)
		}
	}
	if got := safeReturnTo("/server/about?tab=privacy#retention"); got != "/server/about?tab=privacy#retention" {
		t.Fatalf("safeReturnTo() = %q, want the same-origin path and query", got)
	}
}

func TestPublicPagesUseSharedShellAndLocale(t *testing.T) {
	t.Parallel()
	handler := NewHandler(Options{Version: "1.2.3", BuildTime: "2026-12-27T12:00:00Z"})
	for _, test := range []struct {
		path      string
		language  string
		wantTitle string
		wantDir   string
	}{
		{path: "/server/about", language: "en", wantTitle: "About casai", wantDir: "ltr"},
		{path: "/server/help/mcp", language: "es", wantTitle: "Conectar un asistente de IA", wantDir: "ltr"},
		{path: "/server/healthz", language: "ar", wantTitle: "حالة الخدمة", wantDir: "rtl"},
		{path: "/", language: "fr", wantTitle: "Espace de travail de l’assistant de programmation", wantDir: "ltr"},
	} {
		request := httptest.NewRequest(http.MethodGet, test.path, nil)
		request.Header.Set("Accept-Language", test.language)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s returned %d", test.path, response.Code)
		}
		body := response.Body.String()
		if !strings.Contains(body, "<h1 class=\"page-title\">"+test.wantTitle+"</h1>") {
			t.Errorf("GET %s did not render translated title %q", test.path, test.wantTitle)
		}
		if !strings.Contains(body, `dir="`+test.wantDir+`"`) || !strings.Contains(body, "/static/common.css") {
			t.Errorf("GET %s omitted direction or shared stylesheets", test.path)
		}
	}
}

func TestHEADPagesDoNotIssueCSRFOrPreferenceCookiesOrContactChallenges(t *testing.T) {
	contactCalls := 0
	handler := NewHandler(Options{
		ContactEnabled:    true,
		ContactEnabledFor: func() bool { return true },
		ContactPageFor: func(*http.Request, string, string) ContactPageData {
			contactCalls++
			return ContactPageData{Enabled: true, Type: "abuse"}
		},
	})
	consent := url.QueryEscape(`{"essential":true,"preferences":true}`)
	for _, path := range []string{"/server/contact?type=abuse", "/offline", "/server/not-a-page", "/?lang=es"} {
		request := httptest.NewRequest(http.MethodHead, path, nil)
		if strings.Contains(path, "lang=") {
			request.Header.Set("Cookie", "cookie_consent="+consent)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Body.Len() != 0 || response.Header().Get("Set-Cookie") != "" {
			t.Errorf("HEAD %s body=%q Set-Cookie=%q", path, response.Body.String(), response.Header().Get("Set-Cookie"))
		}
	}
	if contactCalls != 0 {
		t.Fatalf("HEAD contact page invoked challenge-producing callback %d times", contactCalls)
	}
	get := httptest.NewRecorder()
	handler.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/server/contact?type=abuse", nil))
	if get.Code != http.StatusOK || contactCalls != 1 {
		t.Fatalf("GET contact page = %d and callback count %d", get.Code, contactCalls)
	}
}

func TestPublicPageRouteInventoryHasReadOnlyHEADParity(t *testing.T) {
	handler := NewHandler(Options{
		ContactEnabled:    true,
		ContactEnabledFor: func() bool { return true },
		ContactPageFor: func(*http.Request, string, string) ContactPageData {
			return ContactPageData{Enabled: true, Type: "abuse"}
		},
	})
	paths := []string{"/", "/server/healthz", "/server/preferences", "/server/preferences/sync", "/server/contact", "/server/auth/login", "/server/agent", "/server/about", "/server/help", "/server/help/mcp", "/server/privacy", "/server/terms", "/server/dpo", "/server/security", "/server/security/policy", "/server/security/thanks"}
	for _, slug := range PublicPageAPISlugs() {
		paths = append(paths, "/server/"+slug)
	}
	for _, path := range paths {
		get := httptest.NewRecorder()
		handler.ServeHTTP(get, httptest.NewRequest(http.MethodGet, path, nil))
		head := httptest.NewRecorder()
		handler.ServeHTTP(head, httptest.NewRequest(http.MethodHead, path, nil))
		if head.Code != get.Code || head.Body.Len() != 0 || head.Header().Get("Content-Type") != get.Header().Get("Content-Type") || head.Header().Get("Content-Language") != get.Header().Get("Content-Language") || head.Header().Get("Location") != get.Header().Get("Location") {
			t.Errorf("GET/HEAD %s mismatch: GET=%d %#v; HEAD=%d %#v body=%q", path, get.Code, get.Header(), head.Code, head.Header(), head.Body.String())
		}
		if head.Header().Get("Set-Cookie") != "" || head.Header().Get("Clear-Site-Data") != "" {
			t.Errorf("HEAD %s changed browser state: Set-Cookie=%q Clear-Site-Data=%q", path, head.Header().Get("Set-Cookie"), head.Header().Get("Clear-Site-Data"))
		}
	}
}

func TestLegacyLoginPageIsNotMounted(t *testing.T) {
	handler := NewHandler(Options{AuthFor: func(*http.Request, string) AuthPageData {
		return AuthPageData{LoginEnabled: true}
	}})
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(method, "/server/login", nil))
		if response.Code != http.StatusNotFound {
			t.Errorf("%s /server/login returned %d, want 404", method, response.Code)
		}
		if method == http.MethodHead && response.Body.Len() != 0 {
			t.Errorf("HEAD /server/login returned body %q", response.Body.String())
		}
	}
}

func TestPreferenceImportHeadDoesNotApplyCookieOrAPIChanges(t *testing.T) {
	handler := NewHandler(Options{ProjectName: "casai", DefaultLanguage: "en"})
	consent := url.QueryEscape(`{"essential":true,"preferences":true}`)
	for _, path := range []string{
		"/server/preferences/sync/import?theme=dark&lang=es",
		"/api/v1/server/preferences/sync/import?theme=dark&lang=es",
	} {
		cookie := "cookie_consent=" + consent
		headRequest := httptest.NewRequest(http.MethodHead, path, nil)
		headRequest.Header.Set("Cookie", cookie)
		head := httptest.NewRecorder()
		handler.ServeHTTP(head, headRequest)
		if head.Body.Len() != 0 || head.Header().Get("Set-Cookie") != "" {
			t.Errorf("HEAD %s emitted body %q or Set-Cookie %q", path, head.Body.String(), head.Header().Get("Set-Cookie"))
		}
		getRequest := httptest.NewRequest(http.MethodGet, path, nil)
		getRequest.Header.Set("Cookie", cookie)
		get := httptest.NewRecorder()
		handler.ServeHTTP(get, getRequest)
		if head.Code != get.Code {
			t.Errorf("HEAD %s status %d differs from GET status %d", path, head.Code, get.Code)
		}
		if path == "/api/v1/server/preferences/sync/import?theme=dark&lang=es" && get.Header().Get("Set-Cookie") == "" {
			t.Errorf("GET %s did not apply preference cookies", path)
		}
		if path == "/server/preferences/sync/import?theme=dark&lang=es" && get.Header().Get("Location") == "" {
			t.Errorf("GET %s did not return its import redirect", path)
		}
	}
}

func TestPublicFooterMatchesDefaultLinksAndLanguageAnchor(t *testing.T) {
	t.Parallel()
	handler := NewHandler(Options{
		Version:               "1.2.3",
		BuildTime:             "2026-12-27T12:00:00Z",
		ContactEnabled:        true,
		DocsURL:               "https://docs.example.test/casai",
		PlatformRepositoryURL: "https://github.com/casapps/casai",
	})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/preferences", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /server/preferences returned %d", response.Code)
	}
	body := response.Body.String()
	for _, want := range []string{
		`href="/server/about"`, `href="/server/privacy"`,
		`href="/server/terms"`, `href="/server/help"`,
		`href="https://docs.example.test/casai"`, `href="/server/preferences"`,
		`href="/server/preferences#language" lang="en">English</a>`,
		`target="_blank"`, `rel="noopener noreferrer"`, `Made with`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("public footer omitted %q", want)
		}
	}
	if !strings.Contains(body, `id="language" name="lang"`) {
		t.Fatal("language footer anchor does not target the language preference control")
	}
}

func TestPublicFooterHidesDisabledContactLink(t *testing.T) {
	t.Parallel()
	handler := NewHandler(Options{})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET / returned %d", response.Code)
	}
	if strings.Contains(response.Body.String(), `href="/server/contact"`) {
		t.Fatal("public footer linked to contact while the contact page is disabled")
	}
}

func TestInstanceActionErrorsUseFrontendNegotiation(t *testing.T) {
	t.Parallel()
	handler := NewHandler(Options{
		IsAuthenticated: func(*http.Request) bool { return true },
		AuthFor: func(*http.Request, string) AuthPageData {
			return AuthPageData{Authenticated: true, Instances: []InstanceData{{ID: "Build", Title: "Build", Surface: "TUI", StartedAt: time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)}}}
		},
		InstanceAction: http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			http.Error(writer, "private broker detail", http.StatusServiceUnavailable)
		}),
	})
	for _, test := range []struct {
		name        string
		path        string
		accept      string
		contentType string
		want        string
		unwanted    string
	}{
		{name: "html page", path: "/server/instances", accept: "text/html", contentType: "text/html", want: "Running instances", unwanted: "private broker detail"},
		{name: "json rejected without paired API", path: "/server/instances", accept: "application/json", contentType: "application/json", want: `"error": "NOT_ACCEPTABLE"`, unwanted: "private broker detail"},
		{name: "text representation", path: "/server/instances", accept: "text/plain", contentType: "text/plain", want: "Running instances", unwanted: "private broker detail"},
		{name: "stream failure", path: "/server/instances/stream?instance=Build", accept: "text/html", contentType: "text/html", want: "<main", unwanted: "private broker detail"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			request.Header.Set("Accept", test.accept)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			wantStatus := http.StatusOK
			switch test.name {
			case "json rejected without paired API":
				wantStatus = http.StatusNotAcceptable
			case "stream failure":
				wantStatus = http.StatusServiceUnavailable
			}
			if response.Code != wantStatus {
				t.Fatalf("GET %s returned %d, want %d", test.path, response.Code, wantStatus)
			}
			if !strings.Contains(response.Header().Get("Content-Type"), test.contentType) {
				t.Errorf("content type = %q, want %q", response.Header().Get("Content-Type"), test.contentType)
			}
			if !strings.Contains(response.Body.String(), test.want) || strings.Contains(response.Body.String(), test.unwanted) {
				t.Errorf("unexpected negotiated error body: %q", response.Body.String())
			}
		})
	}
}

func TestAboutPageDisplaysEmbeddedOpenSourceLicenses(t *testing.T) {
	t.Parallel()
	handler := NewHandler(Options{Version: "1.2.3", BuildCommit: "abc1234", BuildTime: "2026-12-27T12:00:00Z"})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/about", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /server/about returned %d", response.Code)
	}
	for _, want := range []string{"View licenses and attributions", "Version: 1.2.3", "Commit: abc1234", "Built:", "# 1. Source Code", "MIT License", "# 2. Built Binaries", "GNU GENERAL PUBLIC LICENSE", "# 3. Attributions"} {
		if !strings.Contains(response.Body.String(), want) {
			t.Errorf("about page omitted embedded license content %q", want)
		}
	}
}

func TestAboutPageUsesConfiguredBrandingTitle(t *testing.T) {
	t.Parallel()
	handler := NewHandler(Options{ProjectName: "Project Falcon"})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/about", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /server/about returned %d", response.Code)
	}
	if !strings.Contains(response.Body.String(), "About Project Falcon") || strings.Contains(response.Body.String(), "About casai") {
		t.Fatalf("about page title did not use configured branding: %q", response.Body.String())
	}
}

func TestAboutPageNegotiatedRepresentationsIncludeEmbeddedLicenses(t *testing.T) {
	t.Parallel()
	handler := NewHandler(Options{Version: "1.2.3", BuildCommit: "abc1234", BuildTime: "2026-12-27T12:00:00Z"})
	for _, test := range []struct {
		name   string
		path   string
		accept string
		wants  []string
	}{
		{name: "text", path: "/api/v1/server/about.txt", wants: []string{"Version: 1.2.3", "Commit: abc1234", "# 1. Source Code"}},
		{name: "json", path: "/server/about", accept: "application/json", wants: []string{`"licenses": "# 1. Source Code`, `"version": "1.2.3"`, `"commit": "abc1234"`, `"build_date": "Last update:`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			if test.accept != "" {
				request.Header.Set("Accept", test.accept)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s returned %d: %s", test.path, response.Code, response.Body.String())
			}
			for _, want := range test.wants {
				if !strings.Contains(response.Body.String(), want) {
					body := response.Body.String()
					if len(body) > 500 {
						body = body[:500]
					}
					t.Errorf("about %s response omitted %q: %s", test.name, want, body)
				}
			}
		})
	}
}

func TestAccessibility(t *testing.T) {
	identity := func(*http.Request) (AgentIdentity, bool) {
		return AgentIdentity{Username: "alice", UID: "1001", TokenGeneration: 1, RelayID: "relay-one"}, true
	}
	options := Options{
		ContactEnabled: true, Version: "1.2.3", BuildTime: "2026-12-27T12:00:00Z",
		ContactPageFor:  func(*http.Request, string, string) ContactPageData { return ContactPageData{Enabled: true} },
		IsAuthenticated: func(*http.Request) bool { return true },
		AuthFor: func(request *http.Request, _ string) AuthPageData {
			return AuthPageData{Authenticated: request.URL.Path == "/server/instances", LoginEnabled: true}
		},
		AgentIdentityFor: identity,
		AgentService: NewAgentService(nil, identity, func(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{"sockets":[]}`), nil
		}),
		SecurityReportStatusFor: func(*http.Request, bool) (SecurityReportStatusData, bool) {
			return SecurityReportStatusData{TrackingID: "sec_0123456789abcdef", Status: "triaged", Severity: "high"}, true
		},
	}
	handler := NewHandler(options)
	routes := []string{
		"/", "/offline", "/server/healthz", "/server/contact", "/server/preferences",
		"/server/preferences/sync", "/server/auth/login", "/server/instances", "/server/agent",
		"/server/security/report/sec_0123456789abcdef",
	}
	for _, slug := range PublicPageAPISlugs() {
		routes = append(routes, "/server/"+slug)
	}
	for _, route := range routes {
		for _, language := range i18n.Languages() {
			for _, theme := range []string{"dark", "light", "auto"} {
				name := strings.Trim(route, "/") + "/" + language.Code + "/" + theme
				t.Run(name, func(t *testing.T) {
					request := httptest.NewRequest(http.MethodGet, route+"?lang="+language.Code, nil)
					request.Header.Set("Accept", "text/html")
					request.AddCookie(&http.Cookie{Name: "theme", Value: theme})
					if route == "/server/agent" {
						request.AddCookie(&http.Cookie{Name: agentSessionCookieName, Value: "accessibility-session"})
					}
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					if response.Code != http.StatusOK {
						t.Fatalf("GET %s returned %d", route, response.Code)
					}
					document, err := html.Parse(strings.NewReader(response.Body.String()))
					if err != nil {
						t.Fatal(err)
					}
					if err := checkAccessibleHTML(document); err != nil {
						t.Fatal(err)
					}
					root := findHTMLNode(document, func(node *html.Node) bool { return node.Type == html.ElementNode && node.Data == "html" })
					if root == nil || htmlAttribute(root, "lang") != language.Code || htmlAttribute(root, "dir") != language.Direction || !strings.Contains(" "+htmlAttribute(root, "class")+" ", " theme-"+theme+" ") {
						t.Fatalf("GET %s did not render language/direction/theme %s/%s/%s", route, language.Code, language.Direction, theme)
					}
				})
			}
		}
	}
}

func TestResponsiveCSSUsesNamedMobileFirstBreakpoints(t *testing.T) {
	files := []string{"../static/common.css", "../static/components.css", "../static/public.css"}
	allowed := map[string]bool{
		"(min-width: 640px)": true, "(min-width: 768px)": true,
		"(min-width: 1024px)": true, "(min-width: 1280px)": true,
		"(prefers-color-scheme: light)": true, "(prefers-reduced-motion: reduce)": true,
		"(display-mode: standalone)": true,
	}
	for _, name := range files {
		content, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for _, query := range regexp.MustCompile(`@media\s*(\([^)]*\))`).FindAllStringSubmatch(string(content), -1) {
			if !allowed[query[1]] {
				t.Errorf("%s uses unnamed or desktop-first media query %s", name, query[1])
			}
		}
	}
	publicCSS, err := os.ReadFile("../static/public.css")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(publicCSS), ".preference-copy-row > * { width: 100%; }") {
		t.Fatal("preference copy controls do not use full-width mobile base styles")
	}
	commonCSS, err := os.ReadFile("../static/common.css")
	if err != nil {
		t.Fatal(err)
	}
	componentsCSS, err := os.ReadFile("../static/components.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []struct {
		name    string
		content string
		pattern string
	}{
		{"common.css", string(commonCSS), ":focus-visible {"},
		{"common.css", string(commonCSS), "--size-md: 2.75rem;"},
		{"components.css", string(componentsCSS), ".btn {"},
		{"components.css", string(componentsCSS), ".btn { display: inline-flex; align-items: center; justify-content: center; gap: var(--space-2); min-height: var(--size-md);"},
		{"components.css", string(componentsCSS), ".input { width: 100%; min-height: var(--size-md);"},
	} {
		if !strings.Contains(required.content, required.pattern) {
			t.Errorf("%s is missing keyboard focus or minimum touch-target rule %q", required.name, required.pattern)
		}
	}
}

func TestTextBrowserPagesRemainAccessibleAndContainNoScripts(t *testing.T) {
	identity := func(*http.Request) (AgentIdentity, bool) {
		return AgentIdentity{Username: "alice", UID: "1001", TokenGeneration: 1, RelayID: "relay-one"}, true
	}
	handler := NewHandler(Options{ContactEnabled: true, ContactPageFor: func(*http.Request, string, string) ContactPageData {
		return ContactPageData{Enabled: true, Type: "abuse"}
	}, SecurityReportStatusFor: func(*http.Request, bool) (SecurityReportStatusData, bool) {
		return SecurityReportStatusData{TrackingID: "sec_0123456789abcdef", Status: "triaged", Severity: "high"}, true
	}, IsAuthenticated: func(*http.Request) bool { return true }, AuthFor: func(request *http.Request, _ string) AuthPageData {
		return AuthPageData{Authenticated: request.URL.Path == "/server/instances", LoginEnabled: true, CreateURL: "/server/instances/create"}
	}, AgentIdentityFor: identity, AgentService: NewAgentService(nil, identity, func(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"sockets":[]}`), nil
	})})
	routes := []string{"/", "/offline", "/server/healthz", "/server/about", "/server/help", "/server/help/mcp", "/server/privacy", "/server/terms", "/server/dpo", "/server/security", "/server/security/policy", "/server/security/thanks", "/server/security/report/sec_0123456789abcdef", "/server/contact?type=abuse", "/server/preferences", "/server/preferences/sync", "/server/auth/login", "/server/instances", "/server/agent"}
	for _, route := range routes {
		request := httptest.NewRequest(http.MethodGet, route, nil)
		request.Header.Set("User-Agent", "Lynx/2.9.0")
		if route == "/server/agent" {
			request.AddCookie(&http.Cookie{Name: agentSessionCookieName, Value: "text-browser-session"})
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("text-browser GET %s returned %d: %s", route, response.Code, response.Body.String())
		}
		if strings.Contains(response.Body.String(), "<script") {
			t.Errorf("text-browser GET %s included JavaScript", route)
		}
		document, err := html.Parse(strings.NewReader(response.Body.String()))
		if err != nil {
			t.Fatal(err)
		}
		if err := checkAccessibleHTML(document); err != nil {
			t.Errorf("text-browser GET %s: %v", route, err)
		}
	}
	for _, test := range []struct {
		path string
		want string
	}{{"/server/preferences", `action="/server/preferences" method="post"`}, {"/server/contact?type=abuse", `action="/server/contact" method="post"`}, {"/server/instances", `action="/server/instances/create" method="post"`}} {
		request := httptest.NewRequest(http.MethodGet, test.path, nil)
		request.Header.Set("User-Agent", "Lynx/2.9.0")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if !strings.Contains(response.Body.String(), test.want) {
			t.Errorf("text-browser GET %s omitted server-rendered interaction %q", test.path, test.want)
		}
	}
}

func checkAccessibleHTML(document *html.Node) error {
	landmarks := map[string]bool{"header": false, "nav": false, "main": false, "footer": false}
	mainContent := findHTMLNode(document, func(node *html.Node) bool { return node.Type == html.ElementNode && node.Data == "main" })
	mainCount := 0
	skipLink := false
	skipNavigation := false
	labels := make(map[string]bool)
	ids := make(map[string]bool)
	var ariaReferences []string
	var controls []*html.Node
	var images []*html.Node
	var visit func(*html.Node, bool)
	visit = func(node *html.Node, insideLabel bool) {
		if node.Type == html.ElementNode {
			if node.Data == "main" {
				mainCount++
			}
			if _, ok := landmarks[node.Data]; ok {
				landmarks[node.Data] = true
			}
			if node.Data == "a" && htmlAttribute(node, "href") == "#main-content" {
				skipLink = true
			}
			if node.Data == "a" && htmlAttribute(node, "href") == "#navigation" {
				skipNavigation = true
			}
			if id := htmlAttribute(node, "id"); id != "" {
				ids[id] = true
			}
			for _, attribute := range []string{"aria-labelledby", "aria-describedby"} {
				if reference := htmlAttribute(node, attribute); reference != "" {
					ariaReferences = append(ariaReferences, reference)
				}
			}
			if node.Data == "label" {
				if target := htmlAttribute(node, "for"); target != "" {
					labels[target] = true
				}
			}
			if node.Data == "input" || node.Data == "textarea" || node.Data == "select" {
				if node.Data != "input" || !strings.EqualFold(htmlAttribute(node, "type"), "hidden") {
					controls = append(controls, node)
				}
			}
			if node.Data == "img" {
				images = append(images, node)
			}
			insideLabel = insideLabel || node.Data == "label"
			if insideLabel && (node.Data == "input" || node.Data == "textarea" || node.Data == "select") {
				labels["wrapped:"+htmlAttribute(node, "id")] = true
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			visit(child, insideLabel)
		}
	}
	visit(document, false)
	if !skipLink {
		return errors.New("skip link to #main-content is missing")
	}
	if !skipNavigation {
		return errors.New("skip link to #navigation is missing")
	}
	body := findHTMLNode(document, func(node *html.Node) bool { return node.Type == html.ElementNode && node.Data == "body" })
	if body == nil {
		return errors.New("document body is missing")
	}
	var firstElement *html.Node
	for child := body.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.ElementNode {
			firstElement = child
			break
		}
	}
	if firstElement == nil || firstElement.Data != "a" || htmlAttribute(firstElement, "href") != "#main-content" {
		return errors.New("skip to main content is not the first body control")
	}
	for landmark, exists := range landmarks {
		if !exists {
			return fmt.Errorf("%s landmark is missing", landmark)
		}
	}
	for _, image := range images {
		if _, exists := htmlAttributeValue(image, "alt"); !exists {
			return errors.New("image is missing its alt attribute")
		}
	}
	for _, control := range controls {
		id := htmlAttribute(control, "id")
		if id != "" && labels[id] || labels["wrapped:"+id] || htmlAttribute(control, "aria-label") != "" || htmlAttribute(control, "aria-labelledby") != "" {
			continue
		}
		return fmt.Errorf("%s control %q has no associated label", control.Data, htmlAttribute(control, "name"))
	}
	for _, references := range ariaReferences {
		for _, reference := range strings.Fields(references) {
			if !ids[reference] {
				return fmt.Errorf("ARIA reference %q has no matching element ID", reference)
			}
		}
	}
	if mainContent == nil || mainCount != 1 {
		return fmt.Errorf("document has %d main landmarks; want exactly one", mainCount)
	}
	var headings []int
	var collectHeadings func(*html.Node)
	collectHeadings = func(node *html.Node) {
		if node.Type == html.ElementNode && len(node.Data) == 2 && node.Data[0] == 'h' && node.Data[1] >= '1' && node.Data[1] <= '6' {
			headings = append(headings, int(node.Data[1]-'0'))
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			collectHeadings(child)
		}
	}
	collectHeadings(mainContent)
	if len(headings) == 0 || headings[0] != 1 {
		return errors.New("main content must start with an h1 heading")
	}
	for index := 1; index < len(headings); index++ {
		if headings[index] > headings[index-1]+1 {
			return fmt.Errorf("heading level skips from h%d to h%d", headings[index-1], headings[index])
		}
	}
	return nil
}

func findHTMLNode(root *html.Node, match func(*html.Node) bool) *html.Node {
	if match(root) {
		return root
	}
	for child := root.FirstChild; child != nil; child = child.NextSibling {
		if found := findHTMLNode(child, match); found != nil {
			return found
		}
	}
	return nil
}

func htmlAttribute(node *html.Node, name string) string {
	value, _ := htmlAttributeValue(node, name)
	return value
}

func htmlAttributeValue(node *html.Node, name string) (string, bool) {
	for _, attribute := range node.Attr {
		if attribute.Key == name {
			return attribute.Val, true
		}
	}
	return "", false
}

func TestAttachedInstancePageDoesNotUseTimedMetaRefresh(t *testing.T) {
	t.Parallel()
	handler := NewHandler(Options{AuthFor: func(*http.Request, string) AuthPageData {
		return AuthPageData{Authenticated: true, CurrentInstanceID: "instance_01", CurrentInstance: "Coding", RefreshURL: "/?instance=instance_01"}
	}})
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET / returned %d", response.Code)
	}
	body := response.Body.String()
	if strings.Contains(strings.ToLower(body), `<meta http-equiv="refresh"`) {
		t.Fatal("attached instance page used a timed meta refresh")
	}
	if !strings.Contains(body, `data-js-instance-terminal`) || !strings.Contains(body, `href="/?instance=instance_01"`) {
		t.Fatal("attached instance page omitted its terminal or manual refresh link")
	}
	if !strings.Contains(body, `data-js-terminal-form hidden`) || !strings.Contains(body, `data-js-terminal-status hidden`) {
		t.Fatal("attached instance page exposed controls that require JavaScript")
	}
}

func TestAgentPageRequiresAuthenticationBeforeServiceAvailability(t *testing.T) {
	t.Parallel()
	handler := NewHandler(Options{IsAuthenticated: func(*http.Request) bool { return false }})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/agent", nil))
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/server/auth/login?return_to=%2Fserver%2Fagent" {
		t.Fatalf("unauthenticated agent page response = %d, location %q", response.Code, response.Header().Get("Location"))
	}
}

func TestPublicPageRouteExistsMatchesPublicPageRouter(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/", "/server/about", "/server/help/mcp", "/server/security/report/sec_0123456789abcdef"} {
		if !PublicPageRouteExists(path) {
			t.Errorf("PublicPageRouteExists(%q) = false, want true", path)
		}
	}
	for _, path := range []string{"", "/api/v1/server/about", "/server/not-a-page", "/server/announcements/dismiss", "/server/auth/logout", "/server/privacy/consent"} {
		if PublicPageRouteExists(path) {
			t.Errorf("PublicPageRouteExists(%q) = true, want false", path)
		}
	}
	if methods := PublicRouteMethods("/server/privacy/consent", Options{}); len(methods) != 0 {
		t.Errorf("legacy consent alias methods = %v, want no registered methods", methods)
	}
}

func TestHealthRouteRendersHTMLWhenExplicitlyRequested(t *testing.T) {
	t.Parallel()
	handler := NewHandler(Options{
		HealthJSONFor: func() any { return map[string]string{"status": "healthy"} },
		Health: HealthPageData{
			Status: "healthy", Mode: "production", GoVersion: "go-test-runtime", BuildDate: "2024-01-10T00:00:00Z",
			Timestamp: time.Date(2024, time.January, 15, 10, 30, 0, 0, time.UTC),
		},
	})
	request := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	request.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /server/healthz returned %d", response.Code)
	}
	if contentType := response.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "text/html") {
		t.Fatalf("GET /server/healthz Content-Type = %q, want text/html", contentType)
	}
	if !strings.Contains(response.Body.String(), `<h1 class="page-title">Service status</h1>`) {
		t.Fatal("GET /server/healthz did not render the health page")
	}
	for _, want := range []string{
		`<a href="/server/healthz">Refresh</a>`,
		`<dt>Build date</dt><dd><time datetime=`,
		`<dt>Version</dt><dd><code>devel</code></dd>`,
		`<dt>Go version</dt><dd><code>go-test-runtime</code></dd>`,
		`<dt>Build commit</dt><dd class="hash"><code>N/A</code></dd>`,
		`<dt>Mode</dt><dd><span class="badge badge-production">production</span></dd>`,
		`<span id="countdown">30</span>`,
		`data-label-pause="Pause"`,
		`data-label-resume="Resume"`,
		`aria-pressed="false"`,
	} {
		if !strings.Contains(response.Body.String(), want) {
			t.Errorf("GET /server/healthz response does not contain %q", want)
		}
	}
}

func TestHomepageMatchesIDEAQuickStartSection(t *testing.T) {
	t.Parallel()
	handler := NewHandler()
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Accept-Language", "en")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET / returned %d", response.Code)
	}
	body := response.Body.String()
	for _, want := range []string{
		`<main id="main-content" class="site-main page-home">`,
		`<header class="page-header page-header--hero text-center stack">`,
		`<h1 class="page-title">Coding assistant workspace</h1>`,
		`Ask the configured model to understand and work with a repository.`,
		`id="homepage-section-quick-start" aria-labelledby="homepage-section-title-quick-start"`,
		`id="homepage-section-title-quick-start">Start a coding session</h2>`,
		`id="homepage-item-quick-start-ask"`,
		`<span class="code-lang">bash</span>`,
		`<code lang="bash">casai ask &#34;Write a concise greeting&#34;</code>`,
		`data-js-copy`,
		`data-js-copy-feedback`,
		`aria-live="polite"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("homepage omitted %q", want)
		}
	}
	if got := strings.Count(body, `class="code-block"`); got != 1 {
		t.Errorf("homepage rendered %d command blocks, want 1", got)
	}
	if got := strings.Count(body, ` data-js-copy `); got != 1 {
		t.Errorf("homepage rendered %d command copy controls, want 1", got)
	}
	if strings.Contains(body, "home.item.") || strings.Contains(body, "details-heading") {
		t.Error("homepage rendered content outside IDEA.md's quick-start section")
	}
}

func TestHelpPageHasProjectGuidanceAndAPIReferencesInEveryLocale(t *testing.T) {
	t.Parallel()
	handler := NewHandler()
	for _, language := range i18n.Languages() {
		request := httptest.NewRequest(http.MethodGet, "/server/help", nil)
		request.Header.Set("Accept-Language", language.Code)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /server/help for %s returned %d", language.Code, response.Code)
		}
		locale, err := i18n.Load(language.Code)
		if err != nil {
			t.Fatalf("load locale %s: %v", language.Code, err)
		}
		body := response.Body.String()
		for _, key := range []string{
			"help.start.title", "help.features.title", "help.faq.title",
			"help.troubleshooting.title",
		} {
			if want := locale.Text(key); !strings.Contains(body, want) {
				t.Errorf("help page for %s omitted translated %s text %q", language.Code, key, want)
			}
		}
		for _, want := range []string{
			"casai ask", "casai --server user", "/server/help/mcp",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("help page for %s omitted project guidance or route %q", language.Code, want)
			}
		}
		if strings.Contains(body, "api.example.com") || strings.Contains(body, "Feature 1") {
			t.Errorf("help page for %s contains generic placeholder content", language.Code)
		}
	}
}

func TestPreferencesRequireCSRFAndSaveTheme(t *testing.T) {
	t.Parallel()
	handler := NewHandler()
	get := httptest.NewRecorder()
	handler.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/server/preferences", nil))
	if get.Code != http.StatusOK {
		t.Fatalf("GET preferences returned %d", get.Code)
	}
	pattern := regexp.MustCompile(`name="csrf_token" value="([A-Za-z0-9_-]{43})"`)
	match := pattern.FindStringSubmatch(get.Body.String())
	if len(match) != 2 {
		t.Fatal("preferences page did not render a CSRF token")
	}
	var csrf *http.Cookie
	for _, cookie := range get.Result().Cookies() {
		if cookie.Name == "csrf_token" {
			csrf = cookie
		}
	}
	if csrf == nil {
		t.Fatal("preferences page did not set a CSRF cookie")
	}
	post := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader("csrf_token="+match[1]+"&theme=light&lang=auto"))
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	post.AddCookie(csrf)
	post.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"essential":true,"preferences":true}`)})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, post)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("POST preferences returned %d", response.Code)
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "theme" && cookie.Value == "light" {
			return
		}
	}
	t.Fatal("preferences response did not save the selected theme")
}

func TestPagesFailClosedWhenCSRFSecretIsUnavailable(t *testing.T) {
	handler := NewHandler(Options{CSRFSecretFor: func() ([]byte, error) {
		return nil, ErrCSRFSecret
	}})
	for _, path := range []string{"/server/about", "/server/unknown", "/offline"} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(method, path, nil))
			if response.Code != http.StatusServiceUnavailable {
				t.Errorf("%s %s returned %d, want 503", method, path, response.Code)
			}
			if strings.Contains(response.Body.String(), `name="csrf_token" value=""`) {
				t.Errorf("%s %s rendered a form with an empty CSRF token", method, path)
			}
			if method == http.MethodHead && (response.Body.Len() != 0 || response.Header().Get("Set-Cookie") != "") {
				t.Errorf("HEAD %s emitted body %q or Set-Cookie %q", path, response.Body.String(), response.Header().Get("Set-Cookie"))
			}
		}
	}
}

func TestInstanceActionCSRFErrorsUseFrontendNegotiation(t *testing.T) {
	for _, test := range []struct {
		name        string
		accept      string
		contentType string
	}{
		{name: "html", accept: "text/html", contentType: "text/html; charset=utf-8"},
		{name: "json", accept: "application/json", contentType: "application/json; charset=utf-8"},
		{name: "text", accept: "text/plain", contentType: "text/plain; charset=utf-8"},
	} {
		t.Run(test.name, func(t *testing.T) {
			called := false
			logged := 0
			handler := NewHandler(Options{
				CSRFSecretFor:   csrfTestSecretFor,
				IsAuthenticated: func(*http.Request) bool { return true },
				InstanceAction: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
					called = true
				}),
				ReportLog: func(event string, _ ...any) {
					if event == "security.csrf_failure" {
						logged++
					}
				},
			})
			request := httptest.NewRequest(http.MethodPost, "/server/instances/create", strings.NewReader("instance=work"))
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			request.Header.Set("Accept", test.accept)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403", response.Code)
			}
			if got := response.Header().Get("Content-Type"); got != test.contentType {
				t.Fatalf("Content-Type = %q, want %q", got, test.contentType)
			}
			if called {
				t.Fatal("instance action ran without a valid CSRF token")
			}
			if logged != 1 {
				t.Fatalf("security log events = %d, want 1", logged)
			}
			if test.name == "json" {
				var body struct {
					Error string `json:"error"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
					t.Fatalf("decode JSON error: %v", err)
				}
				if body.Error != "CSRF_FAILED" {
					t.Fatalf("JSON error = %q, want CSRF_FAILED", body.Error)
				}
			} else if !strings.Contains(response.Body.String(), "CSRF token validation failed") {
				t.Fatalf("body omitted CSRF failure message: %q", response.Body.String())
			}
		})
	}
}

func TestFrontendFormCSRFFailuresUseCanonicalErrorContract(t *testing.T) {
	paths := []string{
		"/server/preferences",
		"/server/consent",
		"/server/ccpa",
		"/server/contact",
		"/server/auth/login",
		"/server/auth/logout",
		"/server/instances/create",
	}
	logged := 0
	handler := NewHandler(Options{
		CSRFSecretFor:    csrfTestSecretFor,
		PrivacyFor:       func(*http.Request, string) PrivacyPageData { return PrivacyPageData{Sold: true} },
		AuthLoginSubmit:  http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("login action ran without a valid CSRF token") }),
		AuthLogoutSubmit: http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("logout action ran without a valid CSRF token") }),
		IsAuthenticated:  func(*http.Request) bool { return true },
		InstanceAction:   http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("instance action ran without a valid CSRF token") }),
		ReportLog: func(event string, _ ...any) {
			if event == "security.csrf_failure" {
				logged++
			}
		},
	})
	for _, path := range paths {
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader("csrf_token=invalid"))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Accept", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusForbidden {
			t.Errorf("POST %s status = %d, want 403", path, response.Code)
		}
		var body struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Errorf("POST %s error body is not JSON: %v", path, err)
			continue
		}
		if body.Error != "CSRF_FAILED" || body.Message != "CSRF token validation failed" {
			t.Errorf("POST %s error body = %#v, want canonical CSRF failure", path, body)
		}
	}
	if logged != len(paths) {
		t.Fatalf("security log events = %d, want %d", logged, len(paths))
	}
}

func TestAboutAPIUsesJSONRepresentation(t *testing.T) {
	t.Parallel()
	handler := NewHandler()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/about", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET about API returned %d", response.Code)
	}
	var body struct {
		OK   bool `json:"ok"`
		Data struct {
			Title   string `json:"title"`
			Content string `json:"content"`
			Format  string `json:"format"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.OK || body.Data.Title == "" || body.Data.Content == "" || body.Data.Format != "markdown" {
		t.Fatalf("unexpected about API body: %#v", body)
	}
}

func TestPublicPageAPIResponseCacheStoresAndReusesStableGET(t *testing.T) {
	cache := &testAPICache{entries: make(map[string][]byte)}
	handler := NewHandler(Options{APICache: cache})
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/about?b=2&a=1", nil)
	request.Header.Set("Accept-Language", "en")
	first := httptest.NewRecorder()
	handler.ServeHTTP(first, request)
	second := httptest.NewRecorder()
	reorderedQuery := httptest.NewRequest(http.MethodGet, "/api/v1/server/about?a=1&b=2", nil)
	reorderedQuery.Header.Set("Accept-Language", "en")
	handler.ServeHTTP(second, reorderedQuery)
	if first.Code != http.StatusOK || second.Code != http.StatusOK || first.Body.String() != second.Body.String() {
		t.Fatalf("cached about responses differ: first=%d second=%d", first.Code, second.Code)
	}
	if first.Header().Get("Cache-Control") != "public, max-age=30" || len(cache.entries) != 1 || cache.gets != 2 {
		t.Fatalf("cache policy=%q entries=%d gets=%d", first.Header().Get("Cache-Control"), len(cache.entries), cache.gets)
	}
}

func TestPublicPageAPIResponseCacheSkipsVisitorState(t *testing.T) {
	cache := &testAPICache{entries: make(map[string][]byte)}
	handler := NewHandler(Options{APICache: cache})
	requests := []*http.Request{
		httptest.NewRequest(http.MethodGet, "/api/v1/server/about", nil),
		httptest.NewRequest(http.MethodGet, "/api/v1/server/about", nil),
	}
	requests[0].AddCookie(&http.Cookie{Name: "session", Value: "opaque"})
	requests[1].Header.Set("Authorization", "Bearer opaque")
	for _, request := range requests {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK || response.Header().Get("Cache-Control") == "public, max-age=30" {
			t.Fatalf("credentialed response status=%d cache-control=%q", response.Code, response.Header().Get("Cache-Control"))
		}
	}
	if len(cache.entries) != 0 || cache.gets != 0 {
		t.Fatalf("visitor-specific responses reached the cache: entries=%d gets=%d", len(cache.entries), cache.gets)
	}
}

func TestPublicPageAPIResponseCacheSeparatesNegotiatedFormats(t *testing.T) {
	cache := &testAPICache{entries: make(map[string][]byte)}
	handler := NewHandler(Options{APICache: cache})
	textResponse := httptest.NewRecorder()
	handler.ServeHTTP(textResponse, httptest.NewRequest(http.MethodGet, "/api/v1/server/about.txt", nil))
	jsonResponse := httptest.NewRecorder()
	handler.ServeHTTP(jsonResponse, httptest.NewRequest(http.MethodGet, "/api/v1/server/about", nil))
	if !strings.HasPrefix(textResponse.Header().Get("Content-Type"), "text/plain") || !strings.HasPrefix(jsonResponse.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("formats collided in cache: text=%q json=%q", textResponse.Header().Get("Content-Type"), jsonResponse.Header().Get("Content-Type"))
	}
	if len(cache.entries) != 2 {
		t.Fatalf("cache entries=%d, want separate text and JSON entries", len(cache.entries))
	}
}

type testAPICache struct {
	entries map[string][]byte
	gets    int
}

func (cache *testAPICache) Get(_ context.Context, key string) ([]byte, error) {
	cache.gets++
	value, ok := cache.entries[key]
	if !ok {
		return nil, errors.New("cache miss")
	}
	return append([]byte(nil), value...), nil
}

func (cache *testAPICache) Set(_ context.Context, key string, value []byte, _ time.Duration) error {
	cache.entries[key] = append([]byte(nil), value...)
	return nil
}

func TestUnknownPageUsesSharedTranslatedErrorShell(t *testing.T) {
	t.Parallel()
	handler := NewHandler()
	request := httptest.NewRequest(http.MethodGet, "/server/missing", nil)
	request.Header.Set("Accept-Language", "es")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("GET unknown page returned %d", response.Code)
	}
	if !strings.Contains(response.Body.String(), "<html lang=\"es\"") || !strings.Contains(response.Body.String(), "Página no encontrada") {
		t.Fatal("unknown page did not use the translated public shell")
	}
}

func TestDebugError500RequiresDebugAndOperatorAuthentication(t *testing.T) {
	t.Parallel()
	request := httptest.NewRequest(http.MethodGet, "/debug/error500", nil)
	disabled := httptest.NewRecorder()
	NewHandler().ServeHTTP(disabled, request)
	if disabled.Code != http.StatusNotFound {
		t.Fatalf("debug-disabled route returned %d, want 404", disabled.Code)
	}

	allowOperator := false
	handler := NewHandler(Options{
		DebugEndpointsEnabled: true,
		OperatorAuthenticated: func(*http.Request) bool { return allowOperator },
	})
	unauthorized := httptest.NewRecorder()
	handler.ServeHTTP(unauthorized, request)
	if unauthorized.Code != http.StatusUnauthorized || !strings.Contains(unauthorized.Body.String(), "Operator authentication is required.") {
		t.Fatalf("unauthorized debug route = %d %q", unauthorized.Code, unauthorized.Body.String())
	}

	allowOperator = true
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("authenticated debug route returned %d, want 500", response.Code)
	}
	body := response.Body.String()
	for _, expected := range []string{"<title>Internal server error · casai</title>", "The server could not complete the request."} {
		if !strings.Contains(body, expected) {
			t.Errorf("debug 500 page omitted %q", expected)
		}
	}
	if strings.Contains(strings.ToLower(body), "stack trace") || strings.Contains(body, "goroutine ") {
		t.Fatal("debug 500 page exposed a stack trace")
	}
}

func TestDebugEndpointsRequireDebugAndOperator(t *testing.T) {
	t.Parallel()
	paths := []string{"/debug/vars", "/debug/config", "/debug/routes", "/debug/cache", "/debug/db", "/debug/scheduler", "/debug/goroutines", "/debug/components", "/debug/memory", "/debug/tasks"}
	for _, path := range paths {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		response := httptest.NewRecorder()
		NewHandler().ServeHTTP(response, request)
		if response.Code != http.StatusNotFound {
			t.Errorf("debug-disabled GET %s returned %d, want 404", path, response.Code)
		}
	}

	allowed := false
	handler := NewHandler(Options{
		DebugEndpointsEnabled: true,
		OperatorAuthenticated: func(*http.Request) bool { return allowed },
		DebugEndpointFor: func(_ *http.Request, name string) (any, bool) {
			return map[string]string{"name": name}, true
		},
	})
	for _, path := range paths {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusUnauthorized {
			t.Errorf("unauthenticated GET %s returned %d, want 401", path, response.Code)
		}
	}

	allowed = true
	for _, path := range paths {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Errorf("authenticated GET %s returned %d: %s", path, response.Code, response.Body.String())
		}
		if path == "/debug/components" {
			for _, expected := range []string{"data-theme=\"light\"", "data-theme=\"dark\"", "dir=\"ltr\"", "dir=\"rtl\"", "Button", "focus-visible"} {
				if !strings.Contains(response.Body.String(), expected) {
					t.Errorf("component gallery omitted %q", expected)
				}
			}
		}
	}

	head := httptest.NewRecorder()
	handler.ServeHTTP(head, httptest.NewRequest(http.MethodHead, "/debug/memory", nil))
	if head.Code != http.StatusOK || head.Body.Len() != 0 {
		t.Fatalf("debug HEAD response = %d with body %q", head.Code, head.Body.String())
	}
	methods := PublicRouteMethods("/debug/memory", Options{DebugEndpointsEnabled: true})
	if !reflect.DeepEqual(methods, []string{http.MethodGet, http.MethodHead}) {
		t.Fatalf("debug route methods = %#v", methods)
	}
}

func TestDebugDataWithoutRuntimeSourceFailsClosed(t *testing.T) {
	t.Parallel()
	handler := NewHandler(Options{DebugEndpointsEnabled: true, OperatorAuthenticated: func(*http.Request) bool { return true }})
	for _, path := range []string{"/debug/config", "/debug/cache", "/debug/db", "/debug/scheduler", "/debug/tasks"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusServiceUnavailable {
			t.Errorf("unavailable debug GET %s returned %d, want 503", path, response.Code)
		}
	}
}

func TestWebStaticPackageServesNestedDocsAssets(t *testing.T) {
	t.Parallel()
	handler := NewHandler(Options{Version: "1.2.3", AssetStamp: "1.2.3-a1b2c3d"})
	request := httptest.NewRequest(http.MethodGet, "/static/common.css?v=1.2.3-a1b2c3d", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.HasPrefix(response.Header().Get("Content-Type"), "text/css") || !strings.Contains(response.Body.String(), "--color") {
		t.Fatalf("docs CSS response = %d %q", response.Code, response.Header().Get("Content-Type"))
	}
	if response.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("stamped static cache policy = %q", response.Header().Get("Cache-Control"))
	}
	if response.Header().Get("ETag") != `"1.2.3-a1b2c3d"` {
		t.Fatalf("static ETag = %q", response.Header().Get("ETag"))
	}

	staleRequest := httptest.NewRequest(http.MethodGet, "/static/common.css?v=old", nil)
	stale := httptest.NewRecorder()
	handler.ServeHTTP(stale, staleRequest)
	if stale.Code != http.StatusOK || stale.Header().Get("Cache-Control") != "no-cache" || stale.Header().Get("ETag") != `"1.2.3-a1b2c3d"` {
		t.Fatalf("unstamped static response = %d %q %q", stale.Code, stale.Header().Get("Cache-Control"), stale.Header().Get("ETag"))
	}
}

func TestPublicTemplateRoutesEveryLocalAssetThroughBuildStampHelper(t *testing.T) {
	t.Parallel()
	handler := NewHandler(Options{Version: "1.2.3", AssetStamp: "1.2.3-a1b2c3d"})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/about", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("about page returned %d", response.Code)
	}
	body := response.Body.String()
	for _, want := range []string{
		`/static/common.css?v=1.2.3-a1b2c3d`,
		`/static/components.css?v=1.2.3-a1b2c3d`,
		`/static/public.css?v=1.2.3-a1b2c3d`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("public page omitted stamped asset %q", want)
		}
	}
	if strings.Contains(body, `src="/static/js/app.js"`) || strings.Contains(body, `href="/static/common.css"`) {
		t.Fatal("public template emitted a bare local static asset reference")
	}
}

func TestVersionPurgeOnlyRunsForTopLevelSuccessfulHTMLNavigation(t *testing.T) {
	t.Parallel()
	handler := NewHandler(Options{ProjectName: "casai", Version: "1.2.3", AssetStamp: "1.2.3-a1b2c3d"})
	tests := []struct {
		name          string
		method        string
		path          string
		cookie        string
		fetchDest     string
		fetchMode     string
		wantCookie    bool
		wantClearSite bool
	}{
		{name: "first navigation", method: http.MethodGet, path: "/server/about", wantCookie: true},
		{name: "matching stamp", method: http.MethodGet, path: "/server/about", cookie: "casai_build=1.2.3-a1b2c3d", wantCookie: true},
		{name: "stale stamp", method: http.MethodGet, path: "/server/about", cookie: "casai_build=old", wantCookie: true, wantClearSite: true},
		{name: "framed document", method: http.MethodGet, path: "/server/about", cookie: "casai_build=old", fetchDest: "iframe", fetchMode: "navigate"},
		{name: "prefetch", method: http.MethodGet, path: "/server/about", cookie: "casai_build=old", fetchDest: "document", fetchMode: "prefetch"},
		{name: "fetch request", method: http.MethodGet, path: "/server/about", cookie: "casai_build=old", fetchMode: "cors"},
		{name: "head request", method: http.MethodHead, path: "/server/about", cookie: "casai_build=old"},
		{name: "error page", method: http.MethodGet, path: "/server/no-such-page", cookie: "casai_build=old"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, nil)
			if test.cookie != "" {
				request.Header.Set("Cookie", test.cookie)
			}
			if test.fetchDest != "" {
				request.Header.Set("Sec-Fetch-Dest", test.fetchDest)
			}
			if test.fetchMode != "" {
				request.Header.Set("Sec-Fetch-Mode", test.fetchMode)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("ETag") != `"1.2.3-a1b2c3d"` {
				t.Errorf("HTML cache headers = %q / %q", response.Header().Get("Cache-Control"), response.Header().Get("ETag"))
			}
			if got := strings.Contains(response.Header().Get("Clear-Site-Data"), `"cache", "storage"`); got != test.wantClearSite {
				t.Errorf("Clear-Site-Data present = %t, want %t", got, test.wantClearSite)
			}
			foundCookie := false
			for _, cookie := range response.Result().Cookies() {
				if cookie.Name != "casai_build" {
					continue
				}
				foundCookie = cookie.Value == "1.2.3-a1b2c3d" && cookie.Path == "/" && cookie.MaxAge == 31536000 && cookie.Secure && cookie.SameSite == http.SameSiteLaxMode && !cookie.HttpOnly
			}
			if foundCookie != test.wantCookie {
				t.Errorf("build cookie present with required attributes = %t, want %t", foundCookie, test.wantCookie)
			}
		})
	}
}

func TestManifestOfflineAndServiceWorkerRoutes(t *testing.T) {
	handler := NewHandler(Options{ProjectName: "casai", Version: "v1", AssetStamp: "asset-42", ThemeColor: "#123456"})
	manifest := httptest.NewRecorder()
	handler.ServeHTTP(manifest, httptest.NewRequest(http.MethodGet, "/manifest.webmanifest", nil))
	var decoded map[string]any
	if manifest.Code != http.StatusOK || json.Unmarshal(manifest.Body.Bytes(), &decoded) != nil || decoded["theme_color"] != "#123456" {
		t.Fatalf("manifest response = %d %q", manifest.Code, manifest.Body.String())
	}
	offline := httptest.NewRecorder()
	handler.ServeHTTP(offline, httptest.NewRequest(http.MethodGet, "/offline?return_to=%2Fserver%2Fabout", nil))
	if offline.Code != http.StatusOK || offline.Header().Get("Cache-Control") != "no-store" || !strings.Contains(offline.Body.String(), "server/about") {
		t.Fatalf("offline response = %d %q", offline.Code, offline.Body.String())
	}
	worker := httptest.NewRecorder()
	handler.ServeHTTP(worker, httptest.NewRequest(http.MethodGet, "/sw.js", nil))
	if worker.Code != http.StatusOK || worker.Header().Get("Service-Worker-Allowed") != "/" || !strings.Contains(worker.Body.String(), "asset-42") {
		t.Fatalf("service worker response = %d %q", worker.Code, worker.Body.String())
	}
	for _, path := range []string{"/manifest.json", "/offline", "/sw.js"} {
		head := httptest.NewRecorder()
		handler.ServeHTTP(head, httptest.NewRequest(http.MethodHead, path, nil))
		if head.Code != http.StatusOK || head.Body.Len() != 0 {
			t.Errorf("HEAD %s = %d, body length %d", path, head.Code, head.Body.Len())
		}
		post := httptest.NewRecorder()
		handler.ServeHTTP(post, httptest.NewRequest(http.MethodPost, path, nil))
		if post.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s = %d, want 405", path, post.Code)
		}
	}
}

func TestSecurityPagesRenderTranslatedLiveDataAndAPIMirrors(t *testing.T) {
	t.Parallel()
	policyURL := "https://casai.example.test/server/security/policy"
	thanksURL := "https://casai.example.test/server/security/thanks"
	reportURL := "https://casai.example.test/server/contact"
	pgpURL := "https://casai.example.test/.well-known/pgp-key.asc"
	zone := time.FixedZone("CET", 2*60*60)
	handler := NewHandler(Options{
		ProjectName:    "casai",
		TimeZone:       zone,
		ContactEnabled: true,
		SecurityOverviewFor: func(*http.Request, string) SecurityOverviewData {
			return SecurityOverviewData{
				Contacts: []SecurityContact{{Type: "github", Value: "https://github.com/casapps/casai/security/advisories/new"}, {Type: "contact_form", Value: "https://casai.example.test/server/contact?security_id=0123456789abcdef"}, {Type: "email", Value: "mailto:security@example.test"}},
				Expires:  "2027-12-27T00:00:00Z", PGP: SecurityPGP{Available: true, URL: &pgpURL, Fingerprint: stringPointer("0123456789ABCDEF0123456789ABCDEF01234567")},
				PolicyURL: &policyURL, ThanksURL: &thanksURL, ReportURL: &reportURL,
			}
		},
		SecurityPolicyFor: func(*http.Request, string) string { return "# Instance policy\n\nReport privately." },
		SecurityThanksFor: func(*http.Request, string) []SecurityThanksEntry {
			return []SecurityThanksEntry{{Credit: "Researcher Two", Date: "2026-12-27", Severity: "medium"}, {Credit: "Researcher One", Date: "2026-11-01", Severity: "high"}}
		},
	})

	for _, language := range i18n.Languages() {
		locale, err := i18n.Load(language.Code)
		if err != nil {
			t.Fatal(err)
		}
		for _, slug := range []string{"security", "security/policy", "security/thanks"} {
			request := httptest.NewRequest(http.MethodGet, "/server/"+slug, nil)
			request.Header.Set("Accept-Language", language.Code)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), locale.Text("page."+strings.ReplaceAll(slug, "/", ".")+".title")) {
				t.Errorf("GET /server/%s in %s returned %d or lacked its translated title", slug, language.Code, response.Code)
			}
			if strings.Contains(response.Body.String(), "page.security") {
				t.Errorf("GET /server/%s in %s exposed an untranslated message key", slug, language.Code)
			}
			if slug == "security" {
				expiry, parseErr := time.Parse(time.RFC3339, "2027-12-27T00:00:00Z")
				if parseErr != nil {
					t.Fatal(parseErr)
				}
				wantDate := i18n.FormatTimeInZone(expiry, language.Code, zone)
				if !strings.Contains(response.Body.String(), `datetime="2027-12-27T00:00:00Z">`+wantDate+"</time>") {
					t.Errorf("security expiry was not formatted for locale %s and the server timezone", language.Code)
				}
			}
			if slug == "security/thanks" {
				date, parseErr := time.ParseInLocation(time.DateOnly, "2026-12-27", zone)
				if parseErr != nil {
					t.Fatal(parseErr)
				}
				wantDate := i18n.FormatDateInZone(date, language.Code, zone)
				if !strings.Contains(response.Body.String(), `datetime="2026-12-27">`+wantDate+"</time>") {
					t.Errorf("security thanks date was not formatted for locale %s", language.Code)
				}
			}
		}
	}

	overview := httptest.NewRecorder()
	handler.ServeHTTP(overview, httptest.NewRequest(http.MethodGet, "/server/security", nil))
	for _, want := range []string{"https://github.com/casapps/casai/security/advisories/new", "mailto:security@example.test", "2027-12-27T00:00:00Z", pgpURL, policyURL, thanksURL, reportURL} {
		if !strings.Contains(overview.Body.String(), want) {
			t.Errorf("security overview omitted %q", want)
		}
	}
	if strings.Index(overview.Body.String(), "github.com/casapps/casai/security/advisories/new") > strings.Index(overview.Body.String(), "security_id=") || strings.Index(overview.Body.String(), "security_id=") > strings.Index(overview.Body.String(), "mailto:security@example.test") {
		t.Fatal("security contacts are not in RFC 9116 preference order")
	}

	for _, test := range []struct {
		path string
		want string
	}{
		{path: "/api/v1/server/security", want: `"contacts"`},
		{path: "/api/v1/server/security/policy", want: `"policy": "# Instance policy`},
		{path: "/api/v1/server/security/thanks", want: `"credit": "Researcher Two"`},
	} {
		request := httptest.NewRequest(http.MethodGet, test.path, nil)
		request.Header.Set("Accept", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), test.want) {
			t.Errorf("GET %s returned %d and body %s", test.path, response.Code, response.Body.String())
		}
	}
}

func TestSecurityTXTUsesTheOverviewContactsAndSupportsHead(t *testing.T) {
	t.Parallel()
	policyURL := "https://casai.example.test/server/security/policy"
	pgpURL := "https://casai.example.test/.well-known/pgp-key.asc"
	handler := NewHandler(Options{
		DefaultLanguage: "en",
		ContactEnabled:  true,
		SecurityOverviewFor: func(*http.Request, string) SecurityOverviewData {
			return SecurityOverviewData{
				Contacts: []SecurityContact{{Type: "github", Value: "https://github.com/casapps/casai/security/advisories/new"}, {Type: "contact_form", Value: "https://casai.example.test/server/contact?security_id=0123456789abcdef"}, {Type: "email", Value: "mailto:security@example.test"}},
				Expires:  "2027-12-27T00:00:00Z", PGP: SecurityPGP{Available: true, URL: &pgpURL, Fingerprint: stringPointer("0123456789ABCDEF0123456789ABCDEF01234567")}, PolicyURL: &policyURL,
			}
		},
	})
	get := httptest.NewRecorder()
	handler.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/.well-known/security.txt", nil))
	if get.Code != http.StatusOK || get.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("security.txt response = %d %q", get.Code, get.Header().Get("Content-Type"))
	}
	for _, want := range []string{"Contact: https://github.com/casapps/casai/security/advisories/new", "Contact: https://casai.example.test/server/contact?security_id=0123456789abcdef", "Contact: mailto:security@example.test", "Policy: " + policyURL, "Expires: 2027-12-27T00:00:00Z", "Preferred-Languages: en, es, fr, ar, de, it", "Encryption: " + pgpURL} {
		if !strings.Contains(get.Body.String(), want) {
			t.Errorf("security.txt omitted %q", want)
		}
	}
	head := httptest.NewRecorder()
	handler.ServeHTTP(head, httptest.NewRequest(http.MethodHead, "/.well-known/security.txt", nil))
	if head.Code != http.StatusOK || head.Body.Len() != 0 {
		t.Fatalf("HEAD security.txt response = %d with %d body bytes", head.Code, head.Body.Len())
	}
}

func TestPublicPagesDoNotLinkDirectlyToSecurityReportIntake(t *testing.T) {
	t.Parallel()
	handler := NewHandler(Options{ContactEnabled: true, ContactPageFor: func(*http.Request, string, string) ContactPageData { return ContactPageData{Enabled: true} }})
	for _, path := range []string{"/server/about", "/server/help", "/server/privacy", "/server/terms", "/server/contact"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s returned %d", path, response.Code)
		}
		if strings.Contains(response.Body.String(), `href="/server/contact"`) {
			t.Errorf("GET %s exposed a navigation link directly to report intake", path)
		}
	}
}

func TestSecuritySurfacesOmitContactFormWhenDisabled(t *testing.T) {
	t.Parallel()
	policyURL := "https://casai.example.test/server/security/policy"
	reportURL := "https://casai.example.test/server/contact"
	handler := NewHandler(Options{SecurityOverviewFor: func(*http.Request, string) SecurityOverviewData {
		return SecurityOverviewData{
			Contacts: []SecurityContact{{Type: "github", Value: "https://github.com/casapps/casai/security/advisories/new"}, {Type: "contact_form", Value: "https://casai.example.test/server/contact?security_id=0123456789abcdef"}, {Type: "email", Value: "mailto:security@example.test"}},
			Expires:  "2027-12-27T00:00:00Z", PolicyURL: &policyURL, ReportURL: &reportURL,
		}
	}})

	securityText := httptest.NewRecorder()
	handler.ServeHTTP(securityText, httptest.NewRequest(http.MethodGet, "/.well-known/security.txt", nil))
	if securityText.Code != http.StatusOK || strings.Contains(securityText.Body.String(), "/server/contact") {
		t.Fatalf("disabled contact form appeared in security.txt: %d %s", securityText.Code, securityText.Body.String())
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/security", nil)
	request.Header.Set("Accept", "application/json")
	securityAPI := httptest.NewRecorder()
	handler.ServeHTTP(securityAPI, request)
	if securityAPI.Code != http.StatusOK || strings.Contains(securityAPI.Body.String(), "contact_form") || strings.Contains(securityAPI.Body.String(), "report_url") {
		t.Fatalf("disabled contact form appeared in security API: %d %s", securityAPI.Code, securityAPI.Body.String())
	}
}

func TestSecurityAPIIncludesNullReportURLWhenContactIsEnabledButOriginIsUnavailable(t *testing.T) {
	t.Parallel()
	handler := NewHandler(Options{ContactEnabled: true, SecurityOverviewFor: func(*http.Request, string) SecurityOverviewData {
		return SecurityOverviewData{Expires: "2027-12-27T00:00:00Z", Contacts: []SecurityContact{{Type: "email", Value: "mailto:security@example.test"}}}
	}})
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/security", nil)
	request.Header.Set("Accept", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	var body struct {
		Data struct {
			ReportURL *string `json:"report_url"`
		} `json:"data"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &body) != nil || body.Data.ReportURL != nil {
		t.Fatalf("security response = %d %s", response.Code, response.Body.String())
	}
}

func TestSecurityOverviewRejectsUnsafeContactAndKeyURLs(t *testing.T) {
	contactURLWithCredentials := "https://" + "user:pass" + "@example.test/server/contact?security_id=abc"
	data := normalizeSecurityOverview(SecurityOverviewData{
		Contacts:  []SecurityContact{{Type: "github", Value: "javascript:alert(1)"}, {Type: "contact_form", Value: contactURLWithCredentials}, {Type: "email", Value: "https://example.test/security"}},
		PGP:       SecurityPGP{Available: true, URL: stringPointer("javascript:alert(1)"), Fingerprint: stringPointer("not-a-fingerprint")},
		PolicyURL: stringPointer("javascript:alert(1)"), ThanksURL: stringPointer("https://example.test/server/security/thanks"),
	})
	if len(data.Contacts) != 0 {
		t.Errorf("unsafe security contacts survived normalization: %#v", data.Contacts)
	}
	if data.PGP.Available || data.PGP.URL != nil || data.PGP.Fingerprint != nil {
		t.Errorf("invalid PGP data survived normalization: %#v", data.PGP)
	}
	if data.PolicyURL != nil || data.ThanksURL == nil {
		t.Errorf("security page URLs were not filtered independently: policy=%v thanks=%v", data.PolicyURL, data.ThanksURL)
	}
}

func TestSecurityReportStatusHeadDoesNotConsumeDailyToken(t *testing.T) {
	t.Parallel()
	var consumeFlags []bool
	handler := NewHandler(Options{SecurityReportStatusFor: func(_ *http.Request, consume bool) (SecurityReportStatusData, bool) {
		consumeFlags = append(consumeFlags, consume)
		return SecurityReportStatusData{TrackingID: "sec_0123456789abcdef", Status: "triaged", Severity: "high", ResearcherComment: "A safe update", DisclosureDate: "2027-02-03", CVEID: "CVE-2027-1234"}, true
	}})
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		request := httptest.NewRequest(method, "/server/security/report/sec_0123456789abcdef?token=private-status-token", nil)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("%s status page returned %d: %s", method, response.Code, response.Body.String())
		}
		if response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("Referrer-Policy") != "no-referrer" || response.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
			t.Errorf("%s status page missing privacy headers: %#v", method, response.Header())
		}
		if method == http.MethodHead && response.Body.Len() != 0 {
			t.Errorf("HEAD status page returned a body: %q", response.Body.String())
		}
		if method == http.MethodGet {
			for _, want := range []string{"A safe update", "CVE-2027-1234", `<meta name="robots" content="noindex,nofollow">`} {
				if !strings.Contains(response.Body.String(), want) {
					t.Errorf("GET status page omitted %q", want)
				}
			}
			if strings.Contains(response.Body.String(), "private-status-token") {
				t.Fatal("status token was echoed in the page")
			}
		}
	}
	if len(consumeFlags) != 2 || !consumeFlags[0] || consumeFlags[1] {
		t.Fatalf("status callback consume flags = %#v, want GET true then HEAD false", consumeFlags)
	}
}

func TestPrivacyPageRendersConfiguredSectionsAndConditionalCCPA(t *testing.T) {
	t.Parallel()
	for _, sold := range []bool{false, true} {
		handler := NewHandler(Options{DefaultLanguage: "en", PrivacyFor: func(*http.Request, string) PrivacyPageData {
			return PrivacyPageData{
				Sold: sold, StoredOnServer: true, PreferencesCookiesEnabled: true,
				AnalyticsCookiesEnabled: false, AnalyticsEnabled: true, TrackingTypeName: "Local analytics",
				Collection: "Submitted prompts and context.", Usage: "Used to generate responses.",
				Security: "Provider payloads are not logged.", Retention: "Only for the active session.",
				Sharing:      []PrivacyShare{{Condition: "model provider", When: "When configured", Data: "Prompt and context"}},
				ThirdParties: []PrivacyThirdParty{{Name: "Model provider", Purpose: "Generate responses", DataSent: "Prompt and context", PolicyURL: "https://provider.example/privacy"}},
			}
		}})
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/privacy", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET privacy (sold=%t) returned %d", sold, response.Code)
		}
		body := response.Body.String()
		for _, want := range []string{"privacy-summary", "privacy-cookies", "privacy-collection", "privacy-usage", "privacy-security", "privacy-storage", "privacy-retention", "privacy-third-parties", "privacy-rights", "privacy-contact", "cookie-preferences", `name="consent_preferences"`, `name="consent_analytics"`, "Submitted prompts and context.", "Used to generate responses.", "Provider payloads are not logged.", "Only for the active session.", "Model provider"} {
			if !strings.Contains(body, want) {
				t.Errorf("privacy page (sold=%t) omitted %q", sold, want)
			}
		}
		if sold {
			if !strings.Contains(body, `action="/server/ccpa"`) || !strings.Contains(body, `id="ccpa-opt-out"`) || strings.Contains(body, `id="ccpa-notice"`) {
				t.Errorf("sold privacy page does not render only the opt-out control")
			}
		} else if strings.Contains(body, `action="/server/ccpa"`) || !strings.Contains(body, `id="ccpa-notice"`) {
			t.Errorf("not-sold privacy page does not render only the no-sale notice")
		}
	}
}

func TestPrivacyInlineCookiePreferencesSaveWithoutJavaScript(t *testing.T) {
	t.Parallel()
	token := csrfTestToken
	handler := NewHandler(Options{AnalyticsEnabled: true, CSRFSecretFor: csrfTestSecretFor})
	request := httptest.NewRequest(http.MethodPost, "/server/consent", strings.NewReader("choice=save&consent_preferences=on&return_to=%2Fserver%2Fprivacy%23cookie-preferences&csrf_token="+token))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(&http.Cookie{Name: "csrf_token", Value: token})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/server/privacy#cookie-preferences" {
		t.Fatalf("saving inline cookie preferences returned %d with redirect %q", response.Code, response.Header().Get("Location"))
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name != "cookie_consent" {
			continue
		}
		var state consentState
		value, err := url.PathUnescape(cookie.Value)
		if err != nil {
			t.Fatalf("unescape saved consent: %v", err)
		}
		if err := json.Unmarshal([]byte(value), &state); err != nil {
			t.Fatalf("decode saved consent: %v", err)
		}
		if !state.Essential || !state.Preferences || state.Analytics {
			t.Fatalf("saved consent = %#v, want essential and preferences only", state)
		}
		return
	}
	t.Fatal("inline cookie preferences did not set the consent cookie")
}

func TestConsentWithdrawalClearsSiteAndExpiresPreferenceCookies(t *testing.T) {
	t.Parallel()
	token := csrfTestToken
	previousValue := url.PathEscape(`{"essential":true,"preferences":true,"analytics":true}`)
	post := func(handler http.Handler, choice, fields string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/server/consent", strings.NewReader("choice="+choice+"&"+fields+"&csrf_token="+token))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.AddCookie(&http.Cookie{Name: "csrf_token", Value: token})
		request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: previousValue})
		request.AddCookie(&http.Cookie{Name: "dismissed_announcements", Value: "maintenance-1"})
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}

	response := post(NewHandler(Options{AnalyticsEnabled: true, CSRFSecretFor: csrfTestSecretFor}), "decline", "")
	if response.Code != http.StatusSeeOther || response.Header().Get("Clear-Site-Data") != `"cache", "storage"` {
		t.Fatalf("decline response = %d, Clear-Site-Data %q", response.Code, response.Header().Get("Clear-Site-Data"))
	}
	expired := map[string]bool{}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "theme" || cookie.Name == "lang" || cookie.Name == "dismissed_announcements" {
			expired[cookie.Name] = cookie.MaxAge < 0 && cookie.Path == "/"
		}
	}
	if !expired["theme"] || !expired["lang"] || !expired["dismissed_announcements"] {
		t.Fatalf("decline did not expire preference cookies: %#v", expired)
	}

	disabled := NewHandler(Options{AnalyticsEnabled: true, CSRFSecretFor: csrfTestSecretFor, ClearSiteDataOnConsentWithdrawal: func() bool { return false }})
	response = post(disabled, "save", "consent_analytics=on")
	if response.Code != http.StatusSeeOther || response.Header().Get("Clear-Site-Data") != "" {
		t.Fatalf("disabled purge switch response = %d, Clear-Site-Data %q", response.Code, response.Header().Get("Clear-Site-Data"))
	}
	expiredTheme := false
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "theme" && cookie.MaxAge < 0 {
			expiredTheme = true
		}
	}
	if !expiredTheme {
		t.Fatal("disabled Clear-Site-Data switch prevented preference-cookie expiry")
	}
}

func TestPrivacyAPIIncludesDynamicDataAndConditionalCCPA(t *testing.T) {
	t.Parallel()
	for _, sold := range []bool{false, true} {
		handler := NewHandler(Options{DefaultLanguage: "en", PrivacyFor: func(*http.Request, string) PrivacyPageData {
			return PrivacyPageData{Sold: sold, StoredOnServer: true, PreferencesCookiesEnabled: true, AnalyticsCookiesEnabled: true, AnalyticsEnabled: true, TrackingType: "local", TrackingTypeName: "Local model", Usage: "Usage copy", Retention: "Session only"}
		}})
		request := httptest.NewRequest(http.MethodGet, "/api/v1/server/privacy", nil)
		request.Header.Set("Accept", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET privacy API (sold=%t) returned %d", sold, response.Code)
		}
		var envelope struct {
			Data map[string]json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("decode privacy API (sold=%t): %v", sold, err)
		}
		if _, ok := envelope.Data["cookies"]; !ok || envelope.Data["extension"] == nil {
			t.Errorf("privacy API (sold=%t) omitted required data: %s", sold, response.Body.String())
		}
		_, hasCCPA := envelope.Data["ccpa"]
		if hasCCPA != sold {
			t.Errorf("privacy API CCPA presence = %t for sold=%t", hasCCPA, sold)
		}
	}
}

func TestCCPAOptOutRequiresCSRFAndDowngradesConsent(t *testing.T) {
	t.Parallel()
	token := csrfTestToken
	handler := NewHandler(Options{PrivacyFor: func(*http.Request, string) PrivacyPageData { return PrivacyPageData{Sold: true} }, CSRFSecretFor: csrfTestSecretFor})
	post := func(choice, csrf string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/server/ccpa", strings.NewReader("choice="+choice+"&csrf_token="+csrf))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.AddCookie(&http.Cookie{Name: "csrf_token", Value: token})
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	if response := post("opt-out", "bad"); response.Code != http.StatusForbidden {
		t.Fatalf("CCPA request without valid CSRF returned %d", response.Code)
	}
	response := post("opt-out", token)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("CCPA opt-out returned %d", response.Code)
	}
	var optedOut, downgraded bool
	for _, cookie := range response.Result().Cookies() {
		switch cookie.Name {
		case "ccpa_opt_out":
			optedOut = cookie.Value == "true"
		case "cookie_consent":
			value, err := url.QueryUnescape(cookie.Value)
			downgraded = err == nil && strings.Contains(value, `"essential":true`) && !strings.Contains(value, `"analytics":true`)
		}
	}
	if !optedOut || !downgraded {
		t.Fatalf("CCPA opt-out cookies: opted_out=%t downgraded=%t", optedOut, downgraded)
	}
	response = post("opt-in", token)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("CCPA opt-in returned %d", response.Code)
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "ccpa_opt_out" && cookie.MaxAge >= 0 {
			t.Fatal("CCPA opt-in did not expire the opt-out cookie")
		}
	}
}

func TestPrivacyPageParsesCCPAOptOutWithSharedBooleanVocabulary(t *testing.T) {
	for _, test := range []struct {
		value string
		want  bool
	}{
		{value: "yes", want: true},
		{value: "true", want: true},
		{value: "no", want: false},
		{value: "invalid", want: false},
	} {
		request := httptest.NewRequest(http.MethodGet, "/server/privacy", nil)
		request.AddCookie(&http.Cookie{Name: "ccpa_opt_out", Value: test.value})
		data := NewHandler().(*Handler).privacyPageData(request, "en", i18n.Locale{})
		if data.CCPAOptedOut != test.want {
			t.Errorf("CCPA opt-out cookie %q parsed as %t, want %t", test.value, data.CCPAOptedOut, test.want)
		}
	}
}

func TestPageRouteMethodAllowListsMatchRouteContract(t *testing.T) {
	handler := NewHandler(Options{AgentIdentityFor: func(*http.Request) (AgentIdentity, bool) {
		return AgentIdentity{}, true
	}})
	for _, test := range []struct {
		method string
		path   string
		allow  string
	}{
		{method: http.MethodGet, path: "/server/agent/message", allow: http.MethodPost},
		{method: http.MethodHead, path: "/server/agent/approve", allow: http.MethodPost},
		{method: http.MethodGet, path: "/server/auth/logout", allow: http.MethodPost},
		{method: http.MethodGet, path: "/server/announcements/dismiss", allow: http.MethodPost},
		{method: http.MethodHead, path: "/server/announcements/dismiss", allow: http.MethodPost},
		{method: http.MethodPut, path: "/server/contact", allow: "GET, HEAD, POST"},
	} {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(test.method, test.path, nil))
			if response.Code != http.StatusMethodNotAllowed {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusMethodNotAllowed)
			}
			if got := response.Header().Get("Allow"); got != test.allow {
				t.Fatalf("Allow = %q, want %q", got, test.allow)
			}
		})
	}
}

func TestHealthTextUsesHumanFrontendAndMachineAPIRepresentations(t *testing.T) {
	t.Parallel()
	handler := NewHandler().(*Handler)
	locale, err := i18n.Load("en")
	if err != nil {
		t.Fatal(err)
	}
	health := HealthPageData{
		Project: "CasAI", Tagline: "Coding assistant", Description: "A server description.", Status: "healthy",
		Version: "1.0.0", BuildCommit: "abc1234", BuildDate: "2024-01-10T10:00:00Z", GoVersion: "go-test-runtime",
		Uptime: 53 * time.Hour, Mode: "production", Timestamp: time.Date(2026, time.January, 15, 10, 30, 0, 0, time.UTC),
		RequestsTotal: 1234567,
		Features:      []HealthFeature{{Key: "geoip", Value: "active"}},
		Checks:        []HealthCheck{{Key: "database", Label: "Database", Status: "ok"}},
		Statistics:    []HealthStatistic{{Key: "requests_total", Value: "1,234,567"}},
	}

	frontendRequest := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	frontend := httptest.NewRecorder()
	handler.writeHealthText(frontend, frontendRequest, health, locale)
	frontendBody := frontend.Body.String()
	for _, want := range []string{"CasAI - Coding assistant", "A server description.", "Status:", "Version:", "Features", "GeoIP:  active", "Checks", "Database:  ok", "Statistics", "1,234,567"} {
		if !strings.Contains(frontendBody, want) {
			t.Errorf("frontend health text omitted %q: %q", want, frontendBody)
		}
	}
	if strings.Contains(frontendBody, "project.name:") || strings.Contains(frontendBody, "check.database:") {
		t.Fatalf("frontend health text used machine keys: %q", frontendBody)
	}

	apiRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
	apiResponse := httptest.NewRecorder()
	handler.writeHealthText(apiResponse, apiRequest, health, locale)
	apiBody := apiResponse.Body.String()
	for _, want := range []string{"project.name: CasAI", "status: healthy", "build.date: 2024-01-10T10:00:00Z", "features.geoip: active", "checks.database: ok", "stats.requests_total: 1234567"} {
		if !strings.Contains(apiBody, want) {
			t.Errorf("API health text omitted %q: %q", want, apiBody)
		}
	}
}

func stringPointer(value string) *string { return &value }
