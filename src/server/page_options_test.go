package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/casapps/casai/src/server/web"
)

func TestPageOptionsExposeConfiguredSecurityPolicy(t *testing.T) {
	settings := serverSettings{values: map[string]any{
		"web": map[string]any{"security_txt": map[string]any{"policy": "Coordinated disclosure policy."}},
	}}
	options := pageOptionsFor(settings)
	if options.SecurityPolicyFor == nil {
		t.Fatal("security policy callback is not configured")
	}
	if got := options.SecurityPolicyFor(nil, "en"); got != "Coordinated disclosure policy." {
		t.Fatalf("configured policy = %q", got)
	}
}

func TestPageOptionsUseConfiguredBrandingTitle(t *testing.T) {
	settings := serverSettings{values: map[string]any{"branding": map[string]any{"title": "Project Falcon"}}}
	options := pageOptionsFor(settings)
	if options.ProjectName != "Project Falcon" {
		t.Fatalf("page options project name = %q, want configured title", options.ProjectName)
	}
}

func TestPageOptionsBuildRequiredSecurityTXTFromConfiguredOrigin(t *testing.T) {
	t.Setenv("DOMAIN", "security.example.com")
	settings := serverSettings{
		ports: []int{443},
		values: map[string]any{
			"web": map[string]any{"security_txt": map[string]any{
				"report_url": "https://github.com/casapps/casai/security/advisories/new",
			}},
			"contact": map[string]any{"security": map[string]any{"email": "security@{fqdn}"}},
			"i18n":    map[string]any{"available_languages": []any{"en", "es"}},
		},
	}
	setURLResolver(settings)
	options := pageOptionsFor(settings)
	if options.SecurityOverviewFor == nil {
		t.Fatal("security overview callback is not configured")
	}
	handler := web.NewHandler(options)
	request := httptest.NewRequest(http.MethodGet, "https://security.example.com/.well-known/security.txt", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Policy: https://security.example.com/server/security/policy") || !strings.Contains(response.Body.String(), "mailto:security@security.example.com") {
		t.Fatalf("security.txt response = %d %q", response.Code, response.Body.String())
	}
}
