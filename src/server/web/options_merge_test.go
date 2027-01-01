package web

import (
	"net/http"
	"testing"
)

func TestMergeOptionsPreservesSEOAndDebugCallbacks(t *testing.T) {
	buildURL := func(_ *http.Request, path string) (string, bool) { return "https://example.test" + path, true }
	robots := func() ([]string, []string) { return []string{"/"}, []string{"/private"} }
	debug := func(_ *http.Request, name string) (any, bool) { return map[string]string{"name": name}, true }
	merged := mergeOptions(Options{}, Options{
		BuildURL: buildURL, RobotsFor: robots, Description: "A public description",
		DebugEndpointFor: debug, MCPOrigins: []string{"https://example.test"},
	})
	if url, ok := merged.BuildURL(nil, "/sitemap.xml"); !ok || url != "https://example.test/sitemap.xml" {
		t.Fatalf("BuildURL = (%q, %t)", url, ok)
	}
	allow, deny := merged.RobotsFor()
	if len(allow) != 1 || allow[0] != "/" || len(deny) != 1 || deny[0] != "/private" {
		t.Fatalf("robots rules = %v, %v", allow, deny)
	}
	if merged.Description != "A public description" || len(merged.MCPOrigins) != 1 || merged.MCPOrigins[0] != "https://example.test" {
		t.Fatalf("merged description/origins = %q, %v", merged.Description, merged.MCPOrigins)
	}
	data, ok := merged.DebugEndpointFor(nil, "db")
	if !ok || data.(map[string]string)["name"] != "db" {
		t.Fatalf("debug callback = (%#v, %t)", data, ok)
	}
}
