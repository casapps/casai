package web

import (
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSEOFilesSupportValidatorsAndHEAD(t *testing.T) {
	t.Parallel()
	handler := NewHandler(Options{
		ProjectName: "CasAI & Friends",
		Description: "A <helpful> workspace",
		BuildTime:   "2026-12-27T12:00:00Z",
		BuildURL: func(_ *http.Request, path string) (string, bool) {
			return "https://casai.example.test" + path, true
		},
	})
	get := httptest.NewRecorder()
	handler.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/feed.xml", nil))
	if get.Code != http.StatusOK || get.Header().Get("Content-Type") != "application/atom+xml; charset=utf-8" {
		t.Fatalf("feed response = %d %q", get.Code, get.Header().Get("Content-Type"))
	}
	if !strings.Contains(get.Body.String(), "CasAI &amp; Friends") || !strings.Contains(get.Body.String(), "A &lt;helpful&gt; workspace") {
		t.Fatalf("feed did not XML-escape configured text: %q", get.Body.String())
	}
	var feed struct {
		XMLName xml.Name `xml:"feed"`
		Updated string   `xml:"updated"`
	}
	if err := xml.Unmarshal(get.Body.Bytes(), &feed); err != nil || feed.Updated == "" {
		t.Fatalf("feed XML invalid or missing required updated field: %v, %q", err, feed.Updated)
	}
	if get.Header().Get("ETag") == "" || get.Header().Get("Last-Modified") == "" || get.Header().Get("Cache-Control") != "public, max-age=300" {
		t.Fatalf("feed cache headers = %v", get.Header())
	}

	stale := httptest.NewRequest(http.MethodGet, "/feed.xml", nil)
	stale.Header.Set("If-None-Match", `"stale"`)
	staleResponse := httptest.NewRecorder()
	handler.ServeHTTP(staleResponse, stale)
	if staleResponse.Code != http.StatusOK {
		t.Fatalf("stale ETag response = %d, want 200", staleResponse.Code)
	}
	fresh := httptest.NewRequest(http.MethodGet, "/feed.xml", nil)
	fresh.Header.Set("If-None-Match", get.Header().Get("ETag"))
	freshResponse := httptest.NewRecorder()
	handler.ServeHTTP(freshResponse, fresh)
	if freshResponse.Code != http.StatusNotModified || freshResponse.Body.Len() != 0 {
		t.Fatalf("fresh ETag response = %d, body %q", freshResponse.Code, freshResponse.Body.String())
	}
	modified := httptest.NewRequest(http.MethodGet, "/feed.xml", nil)
	modified.Header.Set("If-Modified-Since", get.Header().Get("Last-Modified"))
	modifiedResponse := httptest.NewRecorder()
	handler.ServeHTTP(modifiedResponse, modified)
	if modifiedResponse.Code != http.StatusNotModified {
		t.Fatalf("fresh Last-Modified response = %d, want 304", modifiedResponse.Code)
	}
	oldModified := httptest.NewRequest(http.MethodGet, "/feed.xml", nil)
	oldModified.Header.Set("If-Modified-Since", "Sun, 06 Nov 1994 08:49:37 GMT")
	oldModifiedResponse := httptest.NewRecorder()
	handler.ServeHTTP(oldModifiedResponse, oldModified)
	if oldModifiedResponse.Code != http.StatusOK {
		t.Fatalf("stale Last-Modified response = %d, want 200", oldModifiedResponse.Code)
	}

	head := httptest.NewRecorder()
	handler.ServeHTTP(head, httptest.NewRequest(http.MethodHead, "/feed.xml", nil))
	if head.Code != http.StatusOK || head.Body.Len() != 0 || head.Header().Get("ETag") != get.Header().Get("ETag") {
		t.Fatalf("HEAD response = %d, body length %d, headers %v", head.Code, head.Body.Len(), head.Header())
	}
}

func TestRobotsAndSitemapSharePolicyAndSitemapSplits(t *testing.T) {
	t.Parallel()
	handler := NewHandler(Options{
		ProjectName: "CasAI",
		BuildTime:   "2026-12-27T12:00:00Z",
		RobotsFor: func() ([]string, []string) {
			return []string{"/"}, []string{"/server/security"}
		},
		SitemapMaxURLsFor: func() int { return 2 },
		BuildURL: func(_ *http.Request, path string) (string, bool) {
			return "https://casai.example.test" + path, true
		},
	})
	robots := httptest.NewRecorder()
	handler.ServeHTTP(robots, httptest.NewRequest(http.MethodGet, "/robots.txt", nil))
	if robots.Code != http.StatusOK || !strings.Contains(robots.Body.String(), "Allow: /\n") || !strings.Contains(robots.Body.String(), "Disallow: /server/security\n") || !strings.Contains(robots.Body.String(), "Sitemap: https://casai.example.test/sitemap.xml\n") {
		t.Fatalf("robots response = %d %q", robots.Code, robots.Body.String())
	}
	root := httptest.NewRecorder()
	handler.ServeHTTP(root, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
	if root.Code != http.StatusOK || !strings.Contains(root.Body.String(), "<sitemapindex") || !strings.Contains(root.Body.String(), "https://casai.example.test/sitemap-1.xml") || strings.Contains(root.Body.String(), "/server/security</loc>") {
		t.Fatalf("split sitemap index = %d %q", root.Code, root.Body.String())
	}
	child := httptest.NewRecorder()
	handler.ServeHTTP(child, httptest.NewRequest(http.MethodGet, "/sitemap-1.xml", nil))
	if child.Code != http.StatusOK || strings.Count(child.Body.String(), "<url>") != 2 {
		t.Fatalf("sitemap child response = %d %q", child.Code, child.Body.String())
	}
	allPaths := NewHandler(Options{
		BuildTime: "2026-12-27T12:00:00Z",
		BuildURL: func(_ *http.Request, path string) (string, bool) {
			return "https://casai.example.test" + path, true
		},
	})
	allPages := httptest.NewRecorder()
	allPaths.ServeHTTP(allPages, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
	if !strings.Contains(allPages.Body.String(), "https://casai.example.test/server/healthz</loc>") {
		t.Fatalf("sitemap omitted the public health page: %s", allPages.Body.String())
	}
	missing := httptest.NewRecorder()
	handler.ServeHTTP(missing, httptest.NewRequest(http.MethodGet, "/sitemap-99.xml", nil))
	if missing.Code != http.StatusNotFound {
		t.Fatalf("out-of-range child status = %d, want 404", missing.Code)
	}
	zero := httptest.NewRecorder()
	handler.ServeHTTP(zero, httptest.NewRequest(http.MethodGet, "/sitemap-0.xml", nil))
	if zero.Code != http.StatusNotFound {
		t.Fatalf("invalid child status = %d, want 404", zero.Code)
	}
	noAllow := NewHandler(Options{RobotsFor: func() ([]string, []string) { return nil, nil }})
	noAllowResponse := httptest.NewRecorder()
	noAllow.ServeHTTP(noAllowResponse, httptest.NewRequest(http.MethodGet, "/robots.txt", nil))
	if strings.Contains(noAllowResponse.Body.String(), "Allow:") {
		t.Fatalf("empty allow policy unexpectedly emitted Allow: %q", noAllowResponse.Body.String())
	}
}

func TestLLMSAndFaviconRoutes(t *testing.T) {
	t.Parallel()
	handler := NewHandler(Options{
		ProjectName: "CasAI",
		Description: "Coding assistant",
		BuildURL: func(_ *http.Request, path string) (string, bool) {
			return "https://casai.example.test" + path, true
		},
	})
	llms := httptest.NewRecorder()
	handler.ServeHTTP(llms, httptest.NewRequest(http.MethodGet, "/.well-known/llms.txt", nil))
	if llms.Code != http.StatusOK || !strings.Contains(llms.Body.String(), "https://casai.example.test/api/v1") || !strings.Contains(llms.Body.String(), "Coding assistant") {
		t.Fatalf("llms response = %d %q", llms.Code, llms.Body.String())
	}
	alias := httptest.NewRecorder()
	handler.ServeHTTP(alias, httptest.NewRequest(http.MethodGet, "/llms.txt", nil))
	if alias.Code != http.StatusOK || alias.Body.String() != llms.Body.String() {
		t.Fatalf("llms alias response differs: %d %q", alias.Code, alias.Body.String())
	}
	favicon := httptest.NewRecorder()
	handler.ServeHTTP(favicon, httptest.NewRequest(http.MethodGet, "/favicon.ico", nil))
	if favicon.Code != http.StatusOK || favicon.Header().Get("Content-Type") != "image/x-icon" || favicon.Body.Len() == 0 {
		t.Fatalf("favicon response = %d %q, %d bytes", favicon.Code, favicon.Header().Get("Content-Type"), favicon.Body.Len())
	}
}
