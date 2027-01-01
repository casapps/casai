package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestPreferenceImportLimitsAndDirectValuesWin(t *testing.T) {
	query := url.Values{"theme": {"light"}, "lang": {"fr"}, "casai_pref_sort": {"name"}}.Encode()
	input := url.Values{"code": {preferenceCode(query)}, "theme": {"dark"}}
	values := preferenceImportValues(input)
	if values.Get("theme") != "dark" || values.Get("lang") != "fr" || values.Get("casai_pref_sort") != "name" {
		t.Fatalf("merged preferences = %v", values)
	}

	tooMany := make(url.Values)
	for index := 0; index < 40; index++ {
		tooMany.Set("casai_pref_key"+strings.Repeat("a", index%2)+string(rune('a'+index)), "x")
	}
	if got := len(preferenceImportValues(tooMany)); got != 32 {
		t.Fatalf("parameter count = %d, want 32", got)
	}
	if values := preferenceImportValues(url.Values{"code": {strings.Repeat("A", 2049)}, "theme": {"light"}}); values.Get("theme") != "light" || len(values) != 1 {
		t.Fatalf("oversized code was not discarded independently: %v", values)
	}
}

func TestPreferenceImportAcceptsURLQueryAndPaddedOrUnpaddedCode(t *testing.T) {
	query := "theme=light&lang=fr"
	encoded := preferenceCode(query)
	for _, code := range []string{query, "https://example.test/server/preferences/sync/import?" + query, encoded, encoded + "="} {
		values := preferenceImportValues(url.Values{"code": {code}})
		if values.Get("theme") != "light" || values.Get("lang") != "fr" {
			t.Errorf("code %q decoded as %v", code, values)
		}
	}
}

func TestPreferenceSaveIgnoresCodeWhileSyncImportDecodesIt(t *testing.T) {
	code := preferenceCode("theme=light&lang=fr")
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", nil)
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"essential":true,"preferences":true}`)})
	handler := NewHandler(Options{ProjectName: "casai"}).(*Handler)
	saveResponse := httptest.NewRecorder()
	save := handler.applyPreferenceInput(saveResponse, request, url.Values{"code": {code}}, true, false)
	if len(save.Applied) != 0 || len(saveResponse.Header().Values("Set-Cookie")) != 0 || containsString(save.Ignored, "code") {
		t.Fatalf("save decoded or reported code: result=%+v cookies=%q", save, saveResponse.Header().Values("Set-Cookie"))
	}
	request.URL.Path = "/server/preferences/sync"
	importResponse := httptest.NewRecorder()
	imported := handler.applyPreferenceInput(importResponse, request, url.Values{"code": {code}}, false, true)
	if !containsString(imported.Applied, "theme") || !containsString(imported.Applied, "lang") {
		t.Fatalf("sync import did not apply code: %+v", imported)
	}
}

func TestPreferenceRedirectRejectsExternalAndMalformedTargets(t *testing.T) {
	for _, target := range []string{"//evil.example", `/\evil.example`, "https://evil.example/", "/safe\r\nLocation: https://evil.example"} {
		if validPreferenceRedirect(target) {
			t.Errorf("unsafe redirect %q was accepted", target)
		}
	}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences/sync?redirect=https://evil.example", nil)
	request.Header.Set("Referer", "https://evil.example/steal")
	if got := NewHandler().(*Handler).preferenceRedirect(request, "/server/preferences/sync"); got != "/server/preferences/sync" {
		t.Fatalf("unsafe redirect resolved to %q", got)
	}
}

func TestPreferenceSnapshotDefaultsAndCookieAttributes(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	snapshot := preferenceSnapshotFor(request, "en", "casai")
	if snapshot.Theme != "dark" || snapshot.Lang != "en" || len(snapshot.Prefs) != 0 {
		t.Fatalf("default preference snapshot = %+v", snapshot)
	}

	handler := NewHandler(Options{CSRFSecureFor: func(*http.Request) bool { return true }}).(*Handler)
	response := httptest.NewRecorder()
	handler.setPreferenceCookie(response, request, "theme", "light")
	cookies := response.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "theme" || cookies[0].Value != "light" || cookies[0].Path != "/" || cookies[0].MaxAge != preferenceCookieMaxAge || cookies[0].SameSite != http.SameSiteLaxMode || !cookies[0].HttpOnly || !cookies[0].Secure {
		t.Fatalf("preference cookie attributes = %+v", cookies)
	}
}

func TestPreferenceImportHEADDoesNotWriteCookies(t *testing.T) {
	handler := NewHandler().(*Handler)
	request := httptest.NewRequest(http.MethodHead, "/server/preferences/sync/import?theme=light", nil)
	response := httptest.NewRecorder()
	handler.servePreferenceImport(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Set-Cookie") != "" || response.Body.Len() != 0 {
		t.Fatalf("HEAD import response status=%d cookies=%q body=%q", response.Code, response.Header().Get("Set-Cookie"), response.Body.String())
	}
}

func TestPreferenceResetDeletesAppCookiesAndKeepsCredentials(t *testing.T) {
	handler := NewHandler(Options{ProjectName: "casai"}).(*Handler)
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", nil)
	for _, name := range []string{"theme", "casai_pref_sort", "flash", "dismissed_announcements", csrfTokenCookieName, agentSessionCookieName, "owner_token"} {
		request.AddCookie(&http.Cookie{Name: name, Value: "value"})
	}
	response := httptest.NewRecorder()
	handler.resetPreferenceCookies(response, request)
	if response.Header().Get("Clear-Site-Data") != `"storage"` {
		t.Fatalf("Clear-Site-Data = %q", response.Header().Get("Clear-Site-Data"))
	}
	deleted := make(map[string]bool)
	for _, cookie := range response.Result().Cookies() {
		deleted[cookie.Name] = cookie.MaxAge < 0
	}
	for _, name := range []string{"theme", "casai_pref_sort", "flash", "dismissed_announcements"} {
		if !deleted[name] {
			t.Errorf("cookie %q was not deleted", name)
		}
	}
	for _, name := range []string{csrfTokenCookieName, agentSessionCookieName, "owner_token"} {
		if deleted[name] {
			t.Errorf("credential cookie %q was deleted", name)
		}
	}
}

func TestSignedInPreferencesUsePerUserRelayAndIgnoreGuestConsentGate(t *testing.T) {
	var savedRelay string
	var saved map[string]string
	handler := NewHandler(Options{
		ProjectName: "casai",
		AgentIdentityFor: func(request *http.Request) (AgentIdentity, bool) {
			cookie, err := request.Cookie("test-user")
			return AgentIdentity{RelayID: cookie.Value}, err == nil
		},
		UserPreferencesFor: func(request *http.Request) (map[string]string, bool) {
			cookie, err := request.Cookie("test-user")
			return map[string]string{"theme": map[string]string{"alice": "light", "bob": "dark"}[cookie.Value], "lang": "auto"}, err == nil
		},
		SaveUserPreferencesFor: func(request *http.Request, values map[string]string) error {
			cookie, err := request.Cookie("test-user")
			if err != nil {
				t.Fatal("signed-in identity was unavailable")
			}
			savedRelay = cookie.Value
			saved = values
			return nil
		},
	}).(*Handler)

	for _, user := range []string{"alice", "bob"} {
		request := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
		request.AddCookie(&http.Cookie{Name: "test-user", Value: user})
		if got := handler.preferenceSnapshot(request).Theme; got != map[string]string{"alice": "light", "bob": "dark"}[user] {
			t.Errorf("user %q theme = %q", user, got)
		}
	}

	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader("theme=light&lang=fr"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if err := request.ParseForm(); err != nil {
		t.Fatal(err)
	}
	request.AddCookie(&http.Cookie{Name: "test-user", Value: "alice"})
	response := httptest.NewRecorder()
	result := handler.applyPreferenceInput(response, request, request.Form, false, false)
	if savedRelay != "alice" || saved["theme"] != "light" || saved["lang"] != "fr" || result.ConsentRequired || len(response.Header().Values("Set-Cookie")) != 0 {
		t.Fatalf("relay=%q saved=%v result=%+v cookies=%q", savedRelay, saved, result, response.Header().Values("Set-Cookie"))
	}
}

func TestPreferenceRelayFailureDoesNotWriteCookies(t *testing.T) {
	handler := NewHandler(Options{
		AgentIdentityFor:       func(*http.Request) (AgentIdentity, bool) { return AgentIdentity{RelayID: "relay"}, true },
		SaveUserPreferencesFor: func(*http.Request, map[string]string) error { return errAgentSessionUnavailable },
	}).(*Handler)
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", nil)
	result := handler.applyPreferenceInput(httptest.NewRecorder(), request, url.Values{"theme": {"light"}}, false, false)
	if len(result.Applied) != 0 || !result.PersistenceFailed || !containsString(result.Ignored, "theme") {
		t.Fatalf("relay failure result = %+v", result)
	}
}

func TestSignedInPreferenceReadFailureDoesNotFallBackToGuestCookies(t *testing.T) {
	handler := NewHandler(Options{
		DefaultLanguage:    "en",
		AgentIdentityFor:   func(*http.Request) (AgentIdentity, bool) { return AgentIdentity{RelayID: "relay"}, true },
		UserPreferencesFor: func(*http.Request) (map[string]string, bool) { return nil, false },
	}).(*Handler)
	request := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	request.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
	snapshot := handler.preferenceSnapshot(request)
	if snapshot.Theme != "dark" || !snapshot.ReadFailed {
		t.Fatalf("signed-in relay failure fell back to guest state: %+v", snapshot)
	}
}

func TestPreferencesHTMLPagesExposeInlineSyncAndSingleSettingsForm(t *testing.T) {
	handler := NewHandler(Options{DefaultLanguage: "en", CSRFSecretFor: csrfTestSecretFor})
	settings := httptest.NewRecorder()
	settingsRequest := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	handler.ServeHTTP(settings, settingsRequest)
	if settings.Code != http.StatusOK {
		t.Fatalf("settings status = %d", settings.Code)
	}
	body := settings.Body.String()
	if strings.Count(body, `action="/server/preferences" method="post"`) != 1 || !strings.Contains(body, `name="consent_form" value="1"`) || !strings.Contains(body, `name="consent_preferences"`) || !strings.Contains(body, `name="action" value="reset"`) || !strings.Contains(body, `popovertarget="preference-reset"`) {
		t.Fatalf("settings page is missing the single combined form/reset contract")
	}
	if !strings.Contains(body, `href="/server/preferences/sync"`) || !strings.Contains(body, `class="btn btn-secondary" href="/"`) {
		t.Fatalf("settings page is missing More preferences or Cancel")
	}
	if strings.Count(body, `type="submit"`) != 2 || strings.Contains(body, `action="/server/consent"`) || strings.Contains(body, `name="category"`) {
		t.Fatalf("settings page has extra forms or submit controls")
	}

	syncPage := httptest.NewRecorder()
	handler.ServeHTTP(syncPage, httptest.NewRequest(http.MethodGet, "/server/preferences/sync", nil))
	if syncPage.Code != http.StatusOK {
		t.Fatalf("sync status = %d", syncPage.Code)
	}
	for _, expected := range []string{`id="preference-export-url"`, `id="preference-export-code"`, `name="code"`, `data-copy-target="preference-export-url"`, `data-copy-target="preference-export-code"`, `action="/server/preferences/sync" method="post"`} {
		if !strings.Contains(syncPage.Body.String(), expected) {
			t.Errorf("sync page missing %q", expected)
		}
	}
	pageBody := syncPage.Body.String()
	formMarker := strings.Index(pageBody, `action="/server/preferences/sync" method="post"`)
	if formMarker < 0 {
		t.Fatal("sync page has no import form")
	}
	formStart := strings.LastIndex(pageBody[:formMarker], "<form")
	if formStart < 0 {
		t.Fatal("sync page import control is outside a form")
	}
	formEnd := strings.Index(pageBody[formStart:], "</form>")
	if formEnd < 0 || strings.Count(pageBody[formStart:formStart+formEnd], `type="submit"`) != 1 {
		t.Fatalf("sync page must have only its Import submit button")
	}
}

func TestPreferencesAPIRemainsCookieOnlyAndDoesNotReadUserRelay(t *testing.T) {
	userReads := 0
	handler := NewHandler(Options{
		ProjectName:      "casai",
		AgentIdentityFor: func(*http.Request) (AgentIdentity, bool) { return AgentIdentity{RelayID: "user-relay"}, true },
		UserPreferencesFor: func(*http.Request) (map[string]string, bool) {
			userReads++
			return map[string]string{"theme": "light", "lang": "fr"}, true
		},
	})
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/preferences", nil)
	request.AddCookie(&http.Cookie{Name: "theme", Value: "dark"})
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || userReads != 0 {
		t.Fatalf("API status=%d user relay reads=%d", response.Code, userReads)
	}
	var envelope struct {
		Data preferenceSnapshot `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Data.Theme != "dark" {
		t.Fatalf("API read signed-in state rather than guest cookies: %+v", envelope.Data)
	}
}

func TestPreferenceWebSaveUsesNoBody303AndReportsRelayFailureSafely(t *testing.T) {
	handler := NewHandler(Options{
		DefaultLanguage: "en",
		CSRFSecretFor:   csrfTestSecretFor,
		AgentIdentityFor: func(*http.Request) (AgentIdentity, bool) {
			return AgentIdentity{RelayID: "alice-relay"}, true
		},
		SaveUserPreferencesFor: func(*http.Request, map[string]string) error {
			return errAgentSessionUnavailable
		},
	})
	form := url.Values{"csrf_token": {csrfTestToken}, "theme": {"light"}}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(&http.Cookie{Name: csrfTokenCookieName, Value: csrfTestToken})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther || response.Body.Len() != 0 || response.Header().Get("Cache-Control") != "no-store" || !strings.Contains(response.Header().Get("Location"), "preference_error=1") {
		t.Fatalf("save response status=%d body=%q cache=%q location=%q", response.Code, response.Body.String(), response.Header().Get("Cache-Control"), response.Header().Get("Location"))
	}
	if strings.Contains(response.Header().Get("Location"), "unavailable") {
		t.Fatalf("relay error leaked into redirect: %q", response.Header().Get("Location"))
	}
}

func TestPreferenceWebSaveWithoutCSRFIsForbidden(t *testing.T) {
	handler := NewHandler(Options{CSRFSecretFor: csrfTestSecretFor})
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader("theme=light"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("missing-CSRF preference POST status = %d", response.Code)
	}
}

func TestSignedInPreferenceResetRestoresCLIThemeAndLanguageDefaults(t *testing.T) {
	var saved map[string]string
	handler := NewHandler(Options{
		CSRFSecretFor:    csrfTestSecretFor,
		AgentIdentityFor: func(*http.Request) (AgentIdentity, bool) { return AgentIdentity{RelayID: "alice"}, true },
		SaveUserPreferencesFor: func(_ *http.Request, values map[string]string) error {
			saved = values
			return nil
		},
	})
	form := url.Values{"csrf_token": {csrfTestToken}, "action": {"reset"}}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(&http.Cookie{Name: csrfTokenCookieName, Value: csrfTestToken})
	request.AddCookie(&http.Cookie{Name: "casai_user_session", Value: "session"})
	request.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther || response.Body.Len() != 0 || saved["theme"] != "dark" || saved["lang"] != "auto" {
		t.Fatalf("reset status=%d body=%q saved=%v", response.Code, response.Body.String(), saved)
	}
}
