package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/casapps/casai/src/common/i18n"
)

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
	options := Options{
		ContactEnabled: true, Version: "1.2.3", BuildTime: "2026-12-27T12:00:00Z",
		ContactPageFor: func(*http.Request, string, string) ContactPageData { return ContactPageData{Enabled: true} },
	}
	handler := NewHandler(options)
	routes := []string{"/", "/server/healthz", "/server/contact"}
	for _, slug := range PublicPageAPISlugs() {
		routes = append(routes, "/server/"+slug)
	}
	for _, route := range routes {
		t.Run(strings.Trim(route, "/"), func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, route, nil)
			request.Header.Set("Accept", "text/html")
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
		})
	}
}

func checkAccessibleHTML(document *html.Node) error {
	landmarks := map[string]bool{"header": false, "nav": false, "main": false, "footer": false}
	mainContent := findHTMLNode(document, func(node *html.Node) bool { return node.Type == html.ElementNode && node.Data == "main" })
	skipLink := false
	labels := make(map[string]bool)
	ids := make(map[string]bool)
	var controls []*html.Node
	var images []*html.Node
	var visit func(*html.Node, bool)
	visit = func(node *html.Node, insideLabel bool) {
		if node.Type == html.ElementNode {
			if _, ok := landmarks[node.Data]; ok {
				landmarks[node.Data] = true
			}
			if node.Data == "a" && htmlAttribute(node, "href") == "#main-content" {
				skipLink = true
			}
			if id := htmlAttribute(node, "id"); id != "" {
				ids[id] = true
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
	if mainContent == nil {
		return errors.New("main landmark is missing")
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
}

func TestPublicPageRouteExistsMatchesPublicPageRouter(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/", "/server/about", "/server/help/mcp", "/server/security/report/sec_0123456789abcdef"} {
		if !PublicPageRouteExists(path) {
			t.Errorf("PublicPageRouteExists(%q) = false, want true", path)
		}
	}
	for _, path := range []string{"", "/api/v1/server/about", "/server/not-a-page"} {
		if PublicPageRouteExists(path) {
			t.Errorf("PublicPageRouteExists(%q) = true, want false", path)
		}
	}
}

func TestHealthRouteRendersHTMLWhenExplicitlyRequested(t *testing.T) {
	t.Parallel()
	handler := NewHandler(Options{
		HealthJSONFor: func() any { return map[string]string{"status": "healthy"} },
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

func TestPreferencesRequireCSRFAndSaveTheme(t *testing.T) {
	t.Parallel()
	handler := NewHandler()
	get := httptest.NewRecorder()
	handler.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/server/preferences", nil))
	if get.Code != http.StatusOK {
		t.Fatalf("GET preferences returned %d", get.Code)
	}
	pattern := regexp.MustCompile(`name="csrf_token" value="([a-f0-9]{64})"`)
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

func TestSwaggerPageLoadsVendorAssetsAndTextBrowserListsServedOperations(t *testing.T) {
	t.Parallel()
	specification := []byte(`{"paths":{"/api/v1/items":{"get":{"operationId":"listItems","summary":"List items"},"post":{"operationId":"createItem","summary":"Create an item"}},"/api/v1/server/healthz":{"get":{"operationId":"getHealth","summary":"Health status"}}}}`)
	handler := NewHandler(Options{APIBaseURL: "/api/v1", OpenAPISpecFor: func(*http.Request) []byte { return specification }})

	browserRequest := httptest.NewRequest(http.MethodGet, "/server/docs/swagger", nil)
	browser := httptest.NewRecorder()
	handler.ServeHTTP(browser, browserRequest)
	if browser.Code != http.StatusOK {
		t.Fatalf("Swagger page returned %d", browser.Code)
	}
	for _, want := range []string{"swagger-ui-bundle.js", "swagger-ui-standalone-preset.js", "docs-swagger.js", `id="swagger-ui"`, "<noscript>"} {
		if !strings.Contains(browser.Body.String(), want) {
			t.Errorf("Swagger page omitted %q", want)
		}
	}

	textRequest := httptest.NewRequest(http.MethodGet, "/server/docs/swagger", nil)
	textRequest.Header.Set("User-Agent", "Lynx/2.9.0")
	text := httptest.NewRecorder()
	handler.ServeHTTP(text, textRequest)
	if text.Code != http.StatusOK {
		t.Fatalf("text-browser Swagger page returned %d", text.Code)
	}
	for _, want := range []string{"List items", "Create an item", "Health status", "GET", "POST"} {
		if !strings.Contains(text.Body.String(), want) {
			t.Errorf("text-browser Swagger page omitted %q", want)
		}
	}
	if strings.Contains(text.Body.String(), "docs-swagger.js") {
		t.Fatal("text-browser Swagger page loaded the interactive script")
	}
}

func TestGraphiQLPageHasInteractiveAndTextBrowserQueryFlows(t *testing.T) {
	t.Parallel()
	handler := NewHandler()
	browserRequest := httptest.NewRequest(http.MethodGet, "/server/docs/graphql", nil)
	browser := httptest.NewRecorder()
	handler.ServeHTTP(browser, browserRequest)
	if browser.Code != http.StatusOK {
		t.Fatalf("GraphiQL page returned %d", browser.Code)
	}
	for _, want := range []string{"react.production.min.js", "react-dom.production.min.js", "graphiql.min.js", "docs-graphql.js", `id="graphiql"`, "<noscript>"} {
		if !strings.Contains(browser.Body.String(), want) {
			t.Errorf("GraphiQL page omitted %q", want)
		}
	}

	textRequest := httptest.NewRequest(http.MethodGet, "/server/docs/graphql", nil)
	textRequest.Header.Set("User-Agent", "w3m/0.5.3")
	text := httptest.NewRecorder()
	handler.ServeHTTP(text, textRequest)
	if text.Code != http.StatusOK {
		t.Fatalf("text-browser GraphiQL page returned %d", text.Code)
	}
	for _, want := range []string{`method="get"`, `action="/api/v1/server/graphql"`, `name="query"`, "health"} {
		if !strings.Contains(text.Body.String(), want) {
			t.Errorf("text-browser GraphiQL page omitted %q", want)
		}
	}
	if strings.Contains(text.Body.String(), "docs-graphql.js") {
		t.Fatal("text-browser GraphiQL page loaded the interactive script")
	}
}

func TestWebStaticPackageServesNestedDocsAssets(t *testing.T) {
	t.Parallel()
	handler := NewHandler()
	request := httptest.NewRequest(http.MethodGet, "/static/css/docs.css", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.HasPrefix(response.Header().Get("Content-Type"), "text/css") || !strings.Contains(response.Body.String(), ".graphiql-container") {
		t.Fatalf("docs CSS response = %d %q", response.Code, response.Header().Get("Content-Type"))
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
	handler := NewHandler(Options{
		ProjectName:    "casai",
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

func TestPublicNavigationRoutesReportIntakeThroughSecurityOverview(t *testing.T) {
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
		if !strings.Contains(response.Body.String(), `href="/server/security"`) {
			t.Errorf("GET %s omitted the public security overview navigation link", path)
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
	token := strings.Repeat("b", 64)
	handler := NewHandler(Options{AnalyticsEnabled: true})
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
	token := strings.Repeat("a", 64)
	handler := NewHandler(Options{PrivacyFor: func(*http.Request, string) PrivacyPageData { return PrivacyPageData{Sold: true} }})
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

func stringPointer(value string) *string { return &value }
