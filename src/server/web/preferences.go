package web

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/casapps/casai/src/common/i18n"
	"github.com/casapps/casai/src/server/api"
)

const preferenceCookieMaxAge = 31536000

var preferenceKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
var preferenceValuePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

type preferenceSnapshot struct {
	Theme      string            `json:"theme"`
	Lang       string            `json:"lang"`
	Prefs      map[string]string `json:"prefs"`
	ReadFailed bool              `json:"-"`
}

type preferenceResult struct {
	preferenceSnapshot
	Applied           []string `json:"applied"`
	Ignored           []string `json:"ignored"`
	ConsentRequired   bool     `json:"consent_required,omitempty"`
	PersistenceFailed bool     `json:"persistence_failed,omitempty"`
}

var preferenceControlFields = map[string]struct{}{
	"csrf_token": {}, "code": {}, "redirect": {}, "action": {},
	"consent_form": {}, "consent_preferences": {}, "consent_analytics": {}, "ccpa_opt_out": {},
}

func preferenceSnapshotFor(request *http.Request, defaultLanguage, projectName string) preferenceSnapshot {
	theme := requestedTheme(request)
	language := automaticPreferenceLanguage(request, defaultLanguage)
	if !i18n.Supported(language) {
		language = "en"
	}
	if cookie, err := request.Cookie("lang"); err == nil {
		if canonical, valid := canonicalLanguage(cookie.Value); valid && canonical != "auto" {
			language = canonical
		}
	}
	prefs := make(map[string]string)
	prefix := projectName + "_pref_"
	for _, cookie := range request.Cookies() {
		if !strings.HasPrefix(cookie.Name, prefix) {
			continue
		}
		key := strings.TrimPrefix(cookie.Name, prefix)
		if preferenceKeyPattern.MatchString(key) && preferenceValuePattern.MatchString(cookie.Value) {
			prefs[key] = cookie.Value
		}
	}
	return preferenceSnapshot{Theme: theme, Lang: language, Prefs: prefs}
}

func canonicalPreferenceQuery(snapshot preferenceSnapshot, projectName string) string {
	values := url.Values{"theme": {snapshot.Theme}, "lang": {snapshot.Lang}}
	prefix := projectName + "_pref_"
	for key, value := range snapshot.Prefs {
		values.Set(prefix+key, value)
	}
	return values.Encode()
}

func preferenceCode(query string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(query))
}

func preferenceImportValues(input url.Values) url.Values {
	combined := make(url.Values)
	count := 0
	directKeys := make([]string, 0, len(input))
	for key := range input {
		if key == "code" {
			continue
		}
		if _, control := preferenceControlFields[key]; control {
			continue
		}
		directKeys = append(directKeys, key)
	}
	sort.Strings(directKeys)
	for _, key := range directKeys {
		values := input[key]
		if len(values) == 0 {
			continue
		}
		if count == 32 {
			break
		}
		combined[key] = []string{values[len(values)-1]}
		count++
	}
	code := strings.TrimSpace(input.Get("code"))
	if len(code) <= 2048 {
		if index := strings.IndexByte(code, '?'); index >= 0 {
			code = code[index+1:]
		}
		if code != "" {
			query := code
			unpadded := strings.TrimRight(code, "=")
			if !strings.Contains(unpadded, "=") {
				decoded, err := base64.RawURLEncoding.DecodeString(unpadded)
				if err != nil {
					decoded, err = base64.URLEncoding.DecodeString(code)
				}
				if err != nil {
					query = ""
				} else {
					query = string(decoded)
				}
			}
			if decodedValues, err := url.ParseQuery(query); err == nil {
				decodedKeys := make([]string, 0, len(decodedValues))
				for key := range decodedValues {
					decodedKeys = append(decodedKeys, key)
				}
				sort.Strings(decodedKeys)
				for _, key := range decodedKeys {
					if _, control := preferenceControlFields[key]; control {
						continue
					}
					if _, direct := combined[key]; direct {
						continue
					}
					if count == 32 {
						break
					}
					values := decodedValues[key]
					if len(values) > 0 {
						combined[key] = []string{values[len(values)-1]}
						count++
					}
				}
			}
		}
	}
	return combined
}

func validatePreferenceChanges(input url.Values, projectName string) (map[string]string, []string) {
	accepted := make(map[string]string)
	ignored := make([]string, 0)
	prefix := projectName + "_pref_"
	keys := make([]string, 0, len(input))
	for key := range input {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if _, control := preferenceControlFields[key]; control {
			continue
		}
		values := input[key]
		if len(values) == 0 {
			continue
		}
		value := values[len(values)-1]
		if len(value) > 64 {
			ignored = append(ignored, key)
			continue
		}
		valid := false
		switch key {
		case "theme":
			valid = value == "dark" || value == "light" || value == "auto"
		case "lang":
			value, valid = canonicalLanguage(value)
		default:
			if strings.HasPrefix(key, prefix) {
				preferenceKey := strings.TrimPrefix(key, prefix)
				valid = preferenceKeyPattern.MatchString(preferenceKey) && preferenceValuePattern.MatchString(value)
			}
		}
		if valid {
			accepted[key] = value
		} else {
			ignored = append(ignored, key)
		}
	}
	return accepted, ignored
}

func canonicalLanguage(value string) (string, bool) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "auto" {
		return value, true
	}
	if i18n.Supported(value) {
		return value, true
	}
	base, _, _ := strings.Cut(value, "-")
	if base != "" && i18n.Supported(base) {
		return base, true
	}
	return "", false
}

func (h *Handler) preferenceSnapshot(request *http.Request) preferenceSnapshot {
	snapshot := preferenceSnapshotFor(request, h.options.DefaultLanguage, h.options.ProjectName)
	if strings.HasPrefix(request.URL.Path, "/api/") || h.options.UserPreferencesFor == nil || h.options.AgentIdentityFor == nil {
		return snapshot
	}
	if _, authenticated := h.options.AgentIdentityFor(request); !authenticated {
		return snapshot
	}
	values, ok := h.options.UserPreferencesFor(request)
	if !ok {
		return preferenceSnapshot{Theme: "dark", Lang: automaticPreferenceLanguage(request, h.options.DefaultLanguage), Prefs: map[string]string{}, ReadFailed: true}
	}
	if theme := values["theme"]; theme == "dark" || theme == "light" || theme == "auto" {
		snapshot.Theme = theme
	}
	if language, valid := canonicalLanguage(values["lang"]); valid {
		if language == "auto" {
			snapshot.Lang = h.effectiveDefaultLanguage(request)
		} else {
			snapshot.Lang = language
		}
	}
	return snapshot
}

func (h *Handler) effectiveDefaultLanguage(request *http.Request) string {
	return automaticPreferenceLanguage(request, h.options.DefaultLanguage)
}

func automaticPreferenceLanguage(request *http.Request, defaultLanguage string) string {
	language := acceptLanguage(request.Header.Get("Accept-Language"))
	if language == "" {
		language = strings.ToLower(strings.TrimSpace(defaultLanguage))
	}
	if !i18n.Supported(language) {
		return "en"
	}
	return language
}

func (h *Handler) preferenceChoice(request *http.Request, snapshot preferenceSnapshot) string {
	if !strings.HasPrefix(request.URL.Path, "/api/") && h.options.UserPreferencesFor != nil && h.options.AgentIdentityFor != nil {
		if _, authenticated := h.options.AgentIdentityFor(request); authenticated {
			if values, ok := h.options.UserPreferencesFor(request); ok {
				if language, valid := canonicalLanguage(values["lang"]); valid {
					return language
				}
			}
		}
	}
	if snapshot.Lang == "" {
		return languagePreference(request)
	}
	return snapshot.Lang
}

func (h *Handler) preferenceExport(request *http.Request) map[string]any {
	snapshot := h.preferenceSnapshot(request)
	return h.preferenceExportSnapshot(request, snapshot)
}

func (h *Handler) preferenceExportFor(request *http.Request, allowUser bool) map[string]any {
	snapshot := preferenceSnapshotFor(request, h.options.DefaultLanguage, h.options.ProjectName)
	if allowUser {
		snapshot = h.preferenceSnapshot(request)
	}
	return h.preferenceExportSnapshot(request, snapshot)
}

func (h *Handler) preferenceExportSnapshot(request *http.Request, snapshot preferenceSnapshot) map[string]any {
	query := canonicalPreferenceQuery(snapshot, h.options.ProjectName)
	path := "/server/preferences/sync/import?" + query
	if h.options.PublicURLs != nil {
		if origins := h.options.PublicURLs(request); len(origins) > 0 && strings.TrimSpace(origins[0]) != "" {
			path = strings.TrimRight(origins[0], "/") + path
		}
	}
	return map[string]any{"theme": snapshot.Theme, "lang": snapshot.Lang, "prefs": snapshot.Prefs, "url": path, "code": preferenceCode(query)}
}

func (h *Handler) applyPreferenceInput(w http.ResponseWriter, request *http.Request, input url.Values, applyConsent, allowCode bool) preferenceResult {
	snapshot := h.preferenceSnapshot(request)
	var values url.Values
	if allowCode {
		values = preferenceImportValues(input)
	} else {
		values = make(url.Values, len(input))
		for key, items := range input {
			if key != "code" {
				values[key] = append([]string(nil), items...)
			}
		}
	}
	accepted, ignored := validatePreferenceChanges(values, h.options.ProjectName)
	result := preferenceResult{preferenceSnapshot: snapshot, Applied: []string{}, Ignored: ignored}
	writeAllowed := preferencesAllowed(request)
	userScoped := !strings.HasPrefix(request.URL.Path, "/api/") && h.options.AgentIdentityFor != nil && h.options.SaveUserPreferencesFor != nil
	if userScoped {
		_, userScoped = h.options.AgentIdentityFor(request)
	}
	if applyConsent && input.Get("consent_form") == "1" {
		previous := readConsent(request)
		state := consentState{Essential: true, Preferences: input.Has("consent_preferences"), Analytics: input.Has("consent_analytics") && h.options.AnalyticsEnabled, Timestamp: time.Now().Unix()}
		if previous.Preferences && !state.Preferences || previous.Analytics && !state.Analytics {
			if h.options.ClearSiteDataOnConsentWithdrawal == nil || h.options.ClearSiteDataOnConsentWithdrawal() {
				w.Header().Set("Clear-Site-Data", `"cache", "storage"`)
			}
		}
		data, _ := json.Marshal(state)
		h.setPreferenceCookie(w, request, "cookie_consent", url.PathEscape(string(data)))
		writeAllowed = state.Preferences
		if h.options.PrivacyFor != nil {
			_, language := requestLocale(request, h.options.DefaultLanguage)
			if h.options.PrivacyFor(request, language).Sold {
				if input.Get("ccpa_opt_out") == "on" {
					h.setPreferenceCookie(w, request, "ccpa_opt_out", "true")
				} else {
					h.expirePreferenceCookie(w, request, "ccpa_opt_out")
				}
			}
		}
	}
	if len(accepted) > 0 && !writeAllowed && !userScoped {
		result.ConsentRequired = true
	}
	if result.ConsentRequired {
		for key := range accepted {
			ignored = append(ignored, key)
		}
	} else if userScoped {
		userValues := make(map[string]string)
		for key, value := range accepted {
			if key == "theme" || key == "lang" {
				userValues[key] = value
			}
		}
		if len(userValues) > 0 {
			if err := h.options.SaveUserPreferencesFor(request, userValues); err == nil {
				if theme := userValues["theme"]; theme != "" {
					result.Theme = theme
					result.Applied = append(result.Applied, "theme")
				}
				if language := userValues["lang"]; language != "" {
					if language == "auto" {
						result.Lang = h.effectiveDefaultLanguage(request)
					} else {
						result.Lang = language
					}
					result.Applied = append(result.Applied, "lang")
				}
			} else {
				result.PersistenceFailed = true
				for key := range userValues {
					result.Ignored = append(result.Ignored, key)
				}
			}
		}
	} else if writeAllowed {
		for key, value := range accepted {
			cookieName := key
			if strings.HasPrefix(key, h.options.ProjectName+"_pref_") {
				cookieName = key
				result.Prefs[strings.TrimPrefix(key, h.options.ProjectName+"_pref_")] = value
			}
			switch key {
			case "theme":
				result.Theme = value
			case "lang":
				if value == "auto" {
					h.expirePreferenceCookie(w, request, cookieName)
					result.Lang = h.effectiveDefaultLanguage(request)
					result.Applied = append(result.Applied, key)
					continue
				}
				result.Lang = value
			}
			h.setPreferenceCookie(w, request, cookieName, value)
			result.Applied = append(result.Applied, key)
		}
	}
	sort.Strings(result.Applied)
	result.Ignored = uniqueSorted(append(ignored, result.Ignored...))
	return result
}

func uniqueSorted(values []string) []string {
	if len(values) == 0 {
		return []string{}
	}
	sort.Strings(values)
	unique := values[:0]
	for _, value := range values {
		if len(unique) == 0 || unique[len(unique)-1] != value {
			unique = append(unique, value)
		}
	}
	return unique
}

func writePreferenceSuccess(w http.ResponseWriter, status int, data any) {
	_ = api.WriteSuccess(w, status, data)
}

func (h *Handler) preferenceRedirect(request *http.Request, defaultPath string) string {
	target := request.URL.Query().Get("redirect")
	if request.Form != nil && request.Form.Get("redirect") != "" {
		target = request.Form.Get("redirect")
	}
	if validPreferenceRedirect(target) {
		if !preferenceSavePath(target) {
			return target
		}
	}
	if referer := request.Referer(); referer != "" {
		parsed, err := url.Parse(referer)
		scheme := "http"
		if h.csrfCookieSecure(request) {
			scheme = "https"
		}
		if err == nil && parsed.IsAbs() && strings.EqualFold(parsed.Host, request.Host) && strings.EqualFold(parsed.Scheme, scheme) {
			target := parsed.EscapedPath()
			if parsed.RawQuery != "" {
				target += "?" + parsed.RawQuery
			}
			if validPreferenceRedirect(target) && !preferenceSavePath(target) {
				return target
			}
		}
	}
	return defaultPath
}

func validPreferenceRedirect(target string) bool {
	if !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") || strings.HasPrefix(target, "/\\") || strings.ContainsAny(target, "\r\n\\") {
		return false
	}
	parsed, err := url.Parse(target)
	return err == nil && parsed.Scheme == "" && parsed.Host == "" && !parsed.IsAbs()
}

func preferenceSavePath(target string) bool {
	parsed, err := url.Parse(target)
	if err != nil {
		return true
	}
	return parsed.Path == "/server/preferences" || parsed.Path == "/server/preferences/sync" || parsed.Path == "/server/preferences/sync/import"
}

func (h *Handler) servePreferenceImport(w http.ResponseWriter, request *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if request.Method == http.MethodGet {
		h.applyPreferenceInput(w, request, request.URL.Query(), false, true)
	}
	w.Header().Set("Location", h.preferenceRedirect(request, "/"))
	w.WriteHeader(http.StatusSeeOther)
}

func (h *Handler) servePreferencesAPI(w http.ResponseWriter, request *http.Request) {
	_, language := requestLocale(request, h.options.DefaultLanguage)
	w.Header().Set("Content-Language", language)
	w.Header().Add("Vary", "Accept, User-Agent, Accept-Language")
	w.Header().Set("Cache-Control", "no-store")
	path := request.URL.Path
	if request.Method == http.MethodGet || request.Method == http.MethodHead {
		var data any
		switch path {
		case "/api/v1/server/preferences/sync":
			data = h.preferenceExportFor(request, false)
		case "/api/v1/server/preferences/sync/import":
			result := h.preferenceSnapshotResult(request)
			if request.Method == http.MethodGet {
				result = h.applyPreferenceInput(w, request, request.URL.Query(), false, true)
			}
			data = result
		default:
			data = preferenceSnapshotFor(request, h.options.DefaultLanguage, h.options.ProjectName)
		}
		if request.Method == http.MethodHead {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			return
		}
		writePreferenceSuccess(w, http.StatusOK, data)
		return
	}
	if path != "/api/v1/server/preferences" || request.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, HEAD, POST")
		_ = api.WriteError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "Method not allowed", nil)
		return
	}
	input, err := readPreferenceAPIInput(w, request)
	if err != nil {
		_ = api.WriteError(w, http.StatusBadRequest, "INVALID_REQUEST", "Invalid preference request", nil)
		return
	}
	accepted, _ := validatePreferenceChanges(input, h.options.ProjectName)
	if len(accepted) == 0 {
		_ = api.WriteError(w, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "No valid preferences were supplied", nil)
		return
	}
	writePreferenceSuccess(w, http.StatusOK, h.applyPreferenceInput(w, request, input, false, false))
}

func (h *Handler) preferenceSnapshotResult(request *http.Request) preferenceResult {
	return preferenceResult{preferenceSnapshot: preferenceSnapshotFor(request, h.options.DefaultLanguage, h.options.ProjectName), Applied: []string{}, Ignored: []string{}}
}

func readPreferenceAPIInput(w http.ResponseWriter, request *http.Request) (url.Values, error) {
	request.Body = http.MaxBytesReader(w, request.Body, 8<<10)
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil {
		return nil, err
	}
	if mediaType == "application/x-www-form-urlencoded" {
		if err := request.ParseForm(); err != nil {
			return nil, err
		}
		if hasWebOnlyPreferenceControl(request.PostForm) {
			return nil, errors.New("web-only preference controls are not accepted by the API")
		}
		return request.PostForm, nil
	}
	if mediaType != "application/json" {
		return nil, errors.New("unsupported preference content type")
	}
	var fields map[string]json.RawMessage
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&fields); err != nil || fields == nil {
		return nil, errors.New("invalid preference JSON")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, errors.New("trailing preference JSON")
	}
	values := make(url.Values, len(fields))
	for key, raw := range fields {
		if _, webOnly := preferenceControlFields[key]; webOnly {
			return nil, errors.New("web-only preference controls are not accepted by the API")
		}
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, errors.New("preference values must be strings")
		}
		values.Set(key, value)
	}
	return values, nil
}

func hasWebOnlyPreferenceControl(values url.Values) bool {
	for key := range values {
		if _, webOnly := preferenceControlFields[key]; webOnly {
			return true
		}
	}
	return false
}
