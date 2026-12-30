package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/casapps/casai/src/common/i18n"
	"github.com/casapps/casai/src/common/license"
	"github.com/casapps/casai/src/config"
	"github.com/casapps/casai/src/server/api"
	webstatic "github.com/casapps/casai/src/server/static"
)

type Options struct {
	DebugEndpointsEnabled       bool
	OperatorAuthenticated       func(*http.Request) bool
	ReportsRateLimitPerMinute   int
	ReportsRateLimitBurst       int
	ReportsRateLimits           func() (int, int)
	CSPReportsEnabled           func() bool
	CSPReportsSampleRate        func() float64
	ReportLog                   func(string, ...any)
	ReportingHeadersFor         func(*http.Request) http.Header
	SecurityHeadersFor          func(*http.Request) http.Header
	ProjectName                 string
	Version                     string
	BuildCommit                 string
	AssetStamp                  string
	BuildTime                   string
	DefaultLanguage             string
	RepositoryURL               string
	PlatformRepositoryURL       string
	OfficialSite                string
	ThemeColor                  string
	DocsURL                     string
	APIBaseURL                  string
	OpenAPISpecFor              func(*http.Request) []byte
	PublicURLs                  func(*http.Request) []string
	MCPOrigins                  []string
	PageContent                 map[string]map[string]PageContent
	PageContentFor              func(*http.Request, string, string) (PageContent, bool)
	PrivacyFor                  func(*http.Request, string) PrivacyPageData
	Health                      HealthPageData
	HealthFor                   func(*http.Request, string) HealthPageData
	HealthJSONFor               func() any
	HealthStatusCodeFor         func() int
	MCPURL                      string
	MCPAliases                  []string
	MCPTools                    []Tool
	MCPProject                  string
	MCPFor                      func(*http.Request, string) MCPPageData
	SecurityOverviewFor         func(*http.Request, string) SecurityOverviewData
	SecurityPolicyFor           func(*http.Request, string) string
	SecurityDefaultPolicyFor    func(*http.Request, string) string
	SecurityThanksFor           func(*http.Request, string) []SecurityThanksEntry
	SecurityPGPKey              http.Handler
	MetricsEnabled              bool
	MetricsRootEnabled          bool
	MetricsAllowUnauthenticated bool
	MetricsPrometheus           http.Handler
	MetricsGrafana              http.Handler
	MetricsLoki                 http.Handler
	MetricsMiddleware           func(http.Handler) http.Handler
	AuthenticationResult        func(string, string)
	SecurityReportStatusFor     func(*http.Request, bool) (SecurityReportStatusData, bool)
	SecurityReportStatus        http.Handler
	SecurityReportStatusHead    http.Handler
	SecurityLanguages           []string
	APICache                    interface {
		Get(context.Context, string) ([]byte, error)
		Set(context.Context, string, []byte, time.Duration) error
	}
	ContactEnabled               bool
	ContactFields                []ContactField
	ContactCaptcha               CaptchaData
	ContactSubmit                http.Handler
	ContactAPI                   http.Handler
	AuthLoginSubmit              http.Handler
	AuthLogoutSubmit             http.Handler
	ContactPageFor               func(*http.Request, string, string) ContactPageData
	IsAuthenticated              func(*http.Request) bool
	AuthFor                      func(*http.Request, string) AuthPageData
	InstanceAction               http.Handler
	GeoIPMiddleware              func(http.Handler) http.Handler
	AuthenticationAttempt        func(*http.Request, bool) (bool, int)
	ConsentRequired              bool
	ConsentShowUntilAcknowledged bool
	ConsentCategories            []ConsentCategory
	AnalyticsEnabled             bool
	Tagline                      string
}

type PageContent struct{ Title, Lead, Content, Format string }
type Tool struct {
	Name    string `json:"name"`
	Summary string `json:"description"`
}
type Link struct{ Label, Href, Desc string }
type SecurityContact struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}
type SecurityPGP struct {
	Available   bool    `json:"available"`
	URL         *string `json:"url"`
	Fingerprint *string `json:"fingerprint"`
}
type SecurityOverviewData struct {
	Contacts       []SecurityContact `json:"contacts"`
	Expires        string            `json:"expires"`
	PGP            SecurityPGP       `json:"pgp"`
	PolicyURL      *string           `json:"policy_url"`
	ThanksURL      *string           `json:"thanks_url"`
	ReportURL      *string           `json:"-"`
	ContactEnabled bool              `json:"-"`
}
type SecurityThanksEntry struct {
	Credit   string `json:"credit"`
	Date     string `json:"date"`
	Severity string `json:"severity"`
}
type SecurityReportStatusData struct {
	TrackingID        string
	Status            string
	Severity          string
	ResearcherComment string
	DisclosureDate    string
	CVEID             string
}
type ContactFieldOption struct{ Value, LabelKey string }
type ContactField struct {
	Name, Type, LabelKey, HelpKey, Value, RequiredWhen, Class string
	Required, Checked                                         bool
	MaxLength, MinLength                                      int
	Options                                                   []ContactFieldOption
}
type CaptchaData struct{ Provider, ID, Question, SiteKey, FallbackProvider, FallbackID, FallbackQuestion string }
type ConsentCategory struct {
	Name               string
	Required, Accepted bool
}
type HealthCheck struct{ Key, Kind, ID, Status, Icon, Message, Label, StatusClass, StatusText string }
type HealthStatistic struct{ Key, Icon, Value string }
type HealthFeature struct{ Key, Value string }
type HealthSelfHealingData struct {
	Enabled, Exhausted       bool
	Attempts                 int
	LastAttempt, NextAttempt *string
}
type HealthMaintenanceData struct {
	Reason, Message, Since string
	SelfHealing            HealthSelfHealingData
}
type HealthPageData struct {
	Project, Tagline, Description              string
	Status                                     string
	PendingRestart                             bool
	RestartReason, DegradedReasons             []string
	Maintenance                                *HealthMaintenanceData
	Version, GoVersion, BuildCommit, BuildDate string
	Mode                                       string
	Timestamp                                  time.Time
	CacheFallback                              bool
	RequestsTotal, Requests24h                 int64
	ActiveConnections                          int
	Features                                   []HealthFeature
	Checks                                     []HealthCheck
	Statistics                                 []HealthStatistic
	StartedAt, CheckedAt                       time.Time
	Uptime                                     time.Duration
	UptimeText                                 string
}
type MCPPageData struct {
	Enabled         bool
	URL             string
	Aliases         []string
	Tools           []Tool
	OperatorHasMore bool
	Project         string
}
type ContactType struct{ Code, LabelKey string }
type ContactPageData struct {
	Enabled                          bool
	Type, Title, Lead                string
	Types                            []ContactType
	Purpose, SecurityURL, AbuseEmail string
	SecurityNotice, AbuseNotice      string
	Fields, ConfirmFields            []ContactField
	Captcha                          CaptchaData
	FormToken, Step, ReviewToken     string
	Review                           bool
	ConfirmAfterSeconds              int
	Confirmed                        bool
	Values                           map[string]string
	Errors                           map[string]string
	Success                          bool
	SuccessMessage                   string
	SecurityMode                     bool
}
type AuthPageData struct {
	Authenticated, LoginEnabled                                                                                         bool
	DisplayName, UserName, ProfileURL, LogoutURL, LoginURL, AttachURL, CreateURL, CloseURL, LoginError, CurrentInstance string
	CurrentInstanceID, TerminalOutput, StreamURL, InputURL, ResizeURL, RefreshURL                                       string
	Instances                                                                                                           []InstanceData
}
type InstanceData struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Surface   string    `json:"surface"`
	Machine   string    `json:"machine,omitempty"`
	StartedAt time.Time `json:"started_at"`
	Stale     bool      `json:"stale"`
}
type PrivacyPageData struct {
	Configured                 bool                `json:"-"`
	Sold                       bool                `json:"-"`
	StoredOnServer             bool                `json:"-"`
	PreferencesCookiesEnabled  bool                `json:"-"`
	AnalyticsCookiesEnabled    bool                `json:"-"`
	AnalyticsEnabled           bool                `json:"-"`
	TrackingType               string              `json:"-"`
	TrackingTypeName           string              `json:"-"`
	Cookies                    map[string]string   `json:"-"`
	Collection                 string              `json:"-"`
	Usage                      string              `json:"-"`
	Security                   string              `json:"-"`
	Retention                  string              `json:"-"`
	RetentionExportAvailable   bool                `json:"-"`
	RetentionDeletionAvailable bool                `json:"-"`
	Sharing                    []PrivacyShare      `json:"-"`
	ThirdParties               []PrivacyThirdParty `json:"-"`
	DPOName                    string              `json:"-"`
	DPOEmail                   string              `json:"-"`
	ConsentMessage             string              `json:"-"`
	ConsentMessageIfSold       string              `json:"-"`
	CCPAOptedOut               bool                `json:"-"`
	OptOutURL                  string              `json:"-"`
}
type PrivacyShare struct {
	Condition string `json:"condition"`
	When      string `json:"when"`
	Data      string `json:"data"`
}
type PrivacyThirdParty struct {
	Name      string `json:"name"`
	Purpose   string `json:"purpose"`
	DataSent  string `json:"data_sent"`
	PolicyURL string `json:"policy_url"`
}

type Page struct {
	Title, Lead, ProjectName, Theme, ThemeLabel                                 string
	Language, LanguageName, Direction, Section, LanguageAutomatic               string
	BreadcrumbHref, BreadcrumbLabel, LanguageChoice                             string
	Items                                                                       []string
	Links                                                                       []Link
	HomepageSections                                                            []HomepageSection
	IsHome, IsHealth, IsSettings, IsError, IsMCP, IsContact, IsHelp, HasContent bool
	IsLogin                                                                     bool
	CSRFToken, Version, BuildCommit, BuildStamp                                 string
	Content                                                                     template.HTML
	LicenseContent                                                              string
	ContentSource                                                               string
	ContentFormat                                                               string
	MCPURL                                                                      string
	MCPAliases                                                                  []string
	MCPTools                                                                    []Tool
	MCPProject                                                                  template.HTML
	MCPOperatorHasMore                                                          bool
	Health                                                                      HealthPageData
	Privacy                                                                     PrivacyPageData
	Contact                                                                     ContactPageData
	Auth                                                                        AuthPageData
	IsAbout, IsPrivacy, IsTerms                                                 bool
	IsSwagger, IsGraphQL                                                        bool
	IsSecurity, IsSecurityPolicy, IsSecurityThanks                              bool
	IsSecurityReport                                                            bool
	SecurityOverview                                                            SecurityOverviewData
	SecurityPolicy                                                              template.HTML
	SecurityPolicySource                                                        string
	SecurityThanks                                                              []SecurityThanksEntry
	SecurityReport                                                              SecurityReportStatusData
	SecurityReportDisclosureDate                                                string
	SecurityReportStatusLabel, SecurityReportSeverityLabel                      string
	OpenAPISpecURL, GraphQLEndpoint                                             string
	TextBrowser                                                                 bool
	OpenAPIOperations                                                           []APIOperation
	ContactEnabled                                                              bool
	ContactFields                                                               []ContactField
	Captcha                                                                     CaptchaData
	ConsentVisible, ConsentAccepted, ConsentRequired                            bool
	ConsentCategories                                                           []ConsentCategory
	RequestPath                                                                 string
	OfflineVariant                                                              string
	AssetStamp                                                                  string
	ThemeColor                                                                  string
	DocsURL                                                                     string
	Tagline                                                                     string
	OfflineRetryPath                                                            string
	RepositoryURL, PlatformRepositoryURL, OfficialSite                          string
	Languages                                                                   []i18n.Language
	Text                                                                        func(string) string
	TextFormat                                                                  func(string, string, string) string
	FormatTime                                                                  func(time.Time) string
	HealthTime                                                                  func(string) string
	HealthDuration                                                              func(time.Duration) string
	HealthStatus                                                                string
	HealthStatusClass                                                           string
}

type HomepageSection struct {
	ID, TitleKey, DescriptionKey string
	Commands                     []HomepageCommand
}

type HomepageCommand struct {
	ID, Lang, Command string
}

type APIOperation struct {
	Method, Path, Summary string
}

func (handler *Handler) privacyPageData(request *http.Request, language string, locale i18n.Locale) PrivacyPageData {
	data := PrivacyPageData{StoredOnServer: true, PreferencesCookiesEnabled: true, AnalyticsCookiesEnabled: true}
	if handler.options.PrivacyFor != nil {
		data = handler.options.PrivacyFor(request, language)
		data.Configured = true
	}
	if data.Collection == "" {
		data.Collection = locale.Text("privacy.builtin.collection")
	}
	if data.Usage == "" {
		usageKey := "privacy.builtin.usage"
		if data.Sold {
			usageKey = "privacy.builtin.usage_sold"
		}
		data.Usage = locale.Text(usageKey)
	}
	if data.Security == "" {
		data.Security = locale.Text("privacy.builtin.security")
	}
	if data.Retention == "" {
		data.Retention = locale.Text("privacy.retention.default")
	}
	if data.OptOutURL == "" {
		data.OptOutURL = "/server/privacy#ccpa-opt-out"
	}
	data.Cookies = map[string]string{
		"essential":   locale.Text("privacy.cookies.essential"),
		"preferences": locale.Text("privacy.cookies.preferences"),
		"analytics":   locale.Text("privacy.cookies.analytics") + " " + locale.Text(privacyAnalyticsSuffix(data.Sold)),
	}
	data.CCPAOptedOut = false
	if cookie, err := request.Cookie("ccpa_opt_out"); err == nil {
		if optedOut, parseErr := config.ParseBool(cookie.Value); parseErr == nil {
			data.CCPAOptedOut = optedOut
		}
	}
	return data
}

func privacyAnalyticsSuffix(sold bool) string {
	if sold {
		return "privacy.cookies.analytics_suffix_sold"
	}
	return "privacy.cookies.analytics_suffix_not_sold"
}

//go:embed templates/*.tmpl
var templates embed.FS

type Handler struct {
	options  Options
	template *template.Template
}

func PublicPageAPISlugs() []string {
	return []string{"about", "help", "help/mcp", "privacy", "terms", "dpo", "security", "security/policy", "security/thanks", "docs/swagger", "docs/graphql"}
}

// PublicPageRouteExists reports whether the public router recognizes a page path.
func PublicPageRouteExists(path string) bool {
	if path == "/" {
		return true
	}
	if !strings.HasPrefix(path, "/server/") {
		return false
	}
	_, exists := (&Handler{}).pageFor(strings.TrimPrefix(path, "/server/"))
	return exists
}

func NewHandler(options ...Options) http.Handler {
	selected := Options{ProjectName: "casai", Version: "devel", BuildCommit: "N/A", DefaultLanguage: "en", APIBaseURL: "/api/v1", Health: HealthPageData{Status: "unknown"}}
	if len(options) > 0 {
		selected = mergeOptions(selected, options[0])
	}
	if selected.AssetStamp == "" {
		selected.AssetStamp = selected.Version
	}
	base := template.New("public.tmpl").Funcs(template.FuncMap{
		"t": func(locale i18n.Locale, key string) string { return locale.Text(key) },
		"tf": func(locale i18n.Locale, key, name, value string) string {
			return i18n.TranslateFormat(locale, key, map[string]string{name: value})
		},
		"markdown": markdownHTML,
		"rfc3339":  func(value time.Time) string { return value.UTC().Format(time.RFC3339) },
	})
	return &Handler{options: selected, template: template.Must(base.ParseFS(templates, "templates/*.tmpl"))}
}

func (handler *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/debug/error500" {
		handler.serveDebugError500(w, r)
		return
	}
	if metricHandler := handler.metricsHandler(r.URL.Path); metricHandler != nil {
		metricHandler.ServeHTTP(w, r)
		return
	}
	if r.URL.Path == "/.well-known/security.txt" {
		handler.serveSecurityTXT(w, r)
		return
	}
	if r.URL.Path == "/.well-known/pgp-key.asc" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			locale, language := requestLocale(r, handler.options.DefaultLanguage)
			w.Header().Set("Content-Language", language)
			http.Error(w, locale.Text("errors.method_not_allowed"), http.StatusMethodNotAllowed)
			return
		}
		if handler.options.SecurityPGPKey == nil {
			locale, language := requestLocale(r, handler.options.DefaultLanguage)
			w.Header().Set("Content-Language", language)
			http.Error(w, locale.Text("errors.not_found"), http.StatusNotFound)
			return
		}
		handler.options.SecurityPGPKey.ServeHTTP(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/server/security/report/") {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			handler.renderError(w, r, http.StatusMethodNotAllowed, "errors.method_not_allowed")
			return
		}
		if handler.options.SecurityReportStatusFor != nil {
			handler.servePage(w, r)
			return
		}
		if handler.options.SecurityReportStatus == nil {
			handler.renderError(w, r, http.StatusNotFound, "errors.not_found")
			return
		}
		if r.Method == http.MethodHead {
			if handler.options.SecurityReportStatusHead == nil {
				handler.renderError(w, r, http.StatusServiceUnavailable, "state.not_configured")
				return
			}
			handler.options.SecurityReportStatusHead.ServeHTTP(w, r)
			return
		}
		handler.options.SecurityReportStatus.ServeHTTP(w, r)
		return
	}
	if r.URL.Path == "/manifest.webmanifest" || r.URL.Path == "/manifest.json" {
		handler.serveManifest(w, r)
		return
	}
	if r.URL.Path == "/sw.js" {
		handler.serveServiceWorker(w, r)
		return
	}
	if r.URL.Path == "/offline" {
		handler.serveOffline(w, r)
		return
	}
	if isInstanceActionPath(r.URL.Path) && handler.options.InstanceAction != nil {
		handler.options.InstanceAction.ServeHTTP(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/static/") {
		name := strings.TrimPrefix(r.URL.Path, "/static/")
		if strings.Contains(name, "..") || strings.HasPrefix(name, "/") {
			http.NotFound(w, r)
			return
		}
		handler.serveAsset(w, r, path.Clean(name), staticContentType(name), "public, max-age=3600")
		return
	}
	if r.URL.Path == "/server" {
		http.Redirect(w, r, "/server/about", http.StatusMovedPermanently)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/v1/server/") && strings.HasSuffix(r.URL.Path, ".txt") {
		clone := r.Clone(r.Context())
		clone.URL = r.URL.Clone()
		clone.URL.Path = strings.TrimSuffix(r.URL.Path, ".txt")
		handler.serveAPIWithCache(w, clone, true)
		return
	}
	if r.URL.Path == "/api/v1/server/contact" {
		if handler.options.ContactAPI != nil {
			handler.options.ContactAPI.ServeHTTP(w, r)
		} else {
			_ = api.WriteError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Contact service is unavailable", nil)
		}
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/v1/server/") {
		handler.serveAPIWithCache(w, r, false)
		return
	}
	if r.URL.Path == "/server/healthz" && handler.options.HealthJSONFor != nil && !api.AcceptsExplicit(r.Header.Get("Accept"), "text/html") {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			handler.renderError(w, r, http.StatusMethodNotAllowed, "errors.method_not_allowed")
			return
		}
		if api.Negotiate(r, false) == api.FormatText {
			health := handler.options.Health
			if handler.options.HealthFor != nil {
				_, language := requestLocale(r, handler.options.DefaultLanguage)
				health = handler.options.HealthFor(r, language)
			}
			locale, _ := requestLocale(r, handler.options.DefaultLanguage)
			handler.writeHealthText(w, r, health, locale)
			return
		}
		status := http.StatusOK
		if handler.options.HealthStatusCodeFor != nil {
			status = handler.options.HealthStatusCodeFor()
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if r.Method == http.MethodHead {
			w.WriteHeader(status)
			return
		}
		_ = api.WriteJSON(w, status, handler.options.HealthJSONFor())
		return
	}
	if r.URL.Path == "/" || strings.HasPrefix(r.URL.Path, "/server/") {
		handler.servePage(w, r)
		return
	}
	http.NotFound(w, r)
}

func (handler *Handler) metricsHandler(path string) http.Handler {
	if !handler.options.MetricsEnabled {
		return nil
	}
	if path == "/server/metrics" || path == "/server/metrics/prometheus" {
		return handler.options.MetricsPrometheus
	}
	if path == "/server/metrics/grafana" {
		return handler.options.MetricsGrafana
	}
	if path == "/server/metrics/loki" {
		return handler.options.MetricsLoki
	}
	if !handler.options.MetricsRootEnabled {
		return nil
	}
	switch path {
	case "/metrics", "/metrics/prometheus":
		return handler.options.MetricsPrometheus
	case "/metrics/grafana":
		return handler.options.MetricsGrafana
	case "/metrics/loki":
		return handler.options.MetricsLoki
	default:
		return nil
	}
}

func (handler *Handler) servePage(w http.ResponseWriter, r *http.Request) {
	postAllowed := r.URL.Path == "/server/preferences" || r.URL.Path == "/server/login" || r.URL.Path == "/server/auth/login" || r.URL.Path == "/server/auth/logout" || r.URL.Path == "/server/contact" || r.URL.Path == "/server/consent" || r.URL.Path == "/server/privacy/consent" || r.URL.Path == "/server/ccpa"
	if r.Method != http.MethodGet && r.Method != http.MethodHead && (r.Method != http.MethodPost || !postAllowed) {
		w.Header().Set("Allow", "GET, HEAD")
		handler.renderError(w, r, http.StatusMethodNotAllowed, "errors.method_not_allowed")
		return
	}
	slug := strings.TrimPrefix(r.URL.Path, "/server/")
	if r.URL.Path == "/server/auth/login" {
		slug = "login"
	}
	if r.URL.Path == "/" {
		slug = "home"
	}
	if r.Method == http.MethodPost && slug == "preferences" {
		handler.savePreferences(w, r)
		return
	}
	if r.Method == http.MethodPost && (slug == "login" || slug == "auth/login") {
		if handler.options.AuthLoginSubmit == nil {
			handler.renderError(w, r, http.StatusServiceUnavailable, "state.not_configured")
			return
		}
		handler.options.AuthLoginSubmit.ServeHTTP(w, r)
		return
	}
	if r.Method == http.MethodPost && slug == "auth/logout" {
		if handler.options.AuthLogoutSubmit == nil {
			handler.renderError(w, r, http.StatusServiceUnavailable, "state.not_configured")
			return
		}
		handler.options.AuthLogoutSubmit.ServeHTTP(w, r)
		return
	}
	if r.Method == http.MethodPost && (slug == "consent" || slug == "privacy/consent") {
		handler.saveConsent(w, r)
		return
	}
	if r.Method == http.MethodPost && slug == "ccpa" {
		handler.saveCCPA(w, r)
		return
	}
	if r.Method == http.MethodPost && slug == "contact" {
		if !validCSRF(r) {
			handler.renderError(w, r, http.StatusForbidden, "errors.csrf")
			return
		}
		enabled := handler.options.ContactEnabled
		if handler.options.ContactPageFor != nil {
			_, lang := requestLocale(r, handler.options.DefaultLanguage)
			enabled = handler.options.ContactPageFor(r, lang, r.URL.Query().Get("type")).Enabled
		}
		if !enabled {
			handler.renderError(w, r, http.StatusNotFound, "errors.not_found")
			return
		}
		if handler.options.ContactSubmit == nil {
			handler.renderError(w, r, http.StatusServiceUnavailable, "state.not_configured")
			return
		}
		handler.options.ContactSubmit.ServeHTTP(w, r)
		return
	}
	if r.Method == http.MethodPost {
		handler.renderError(w, r, http.StatusMethodNotAllowed, "errors.method_not_allowed")
		return
	}
	page, ok := handler.pageFor(slug)
	if !ok {
		handler.renderError(w, r, http.StatusNotFound, "errors.not_found")
		return
	}
	locale, lang := requestLocale(r, handler.options.DefaultLanguage)
	if page.IsAbout {
		if content, err := license.Read(); err == nil {
			page.LicenseContent = string(content)
		}
	}
	if page.IsSecurityReport {
		if handler.options.SecurityReportStatusFor == nil {
			handler.renderError(w, r, http.StatusServiceUnavailable, "state.not_configured")
			return
		}
		data, valid := handler.options.SecurityReportStatusFor(r, r.Method == http.MethodGet)
		if !valid || !validSecurityReportStatus(data) || data.TrackingID != strings.TrimPrefix(slug, "security/report/") {
			handler.renderError(w, r, http.StatusNotFound, "errors.not_found")
			return
		}
		page.SecurityReport = data
		page.RequestPath = r.URL.Path
		page.SecurityReportStatusLabel = locale.Text("security.report.status." + data.Status)
		page.SecurityReportSeverityLabel = locale.Text("security.report.severity." + data.Severity)
		if data.DisclosureDate != "" {
			date, _ := time.Parse("2006-01-02", data.DisclosureDate)
			page.SecurityReportDisclosureDate = i18n.FormatTime(r, date, lang)
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	}
	page.Language, page.LanguageName, page.LanguageChoice, page.Direction = lang, locale.Meta.NativeName, languagePreference(r), locale.Meta.Direction
	page.Theme, page.CSRFToken, page.Version, page.BuildCommit = requestedTheme(r), handler.csrfToken(w, r), handler.options.Version, handler.options.BuildCommit
	page.ProjectName, page.RepositoryURL, page.PlatformRepositoryURL, page.OfficialSite, page.DocsURL, page.Tagline = handler.options.ProjectName, handler.options.RepositoryURL, handler.options.PlatformRepositoryURL, handler.options.OfficialSite, handler.options.DocsURL, handler.options.Tagline
	page.OpenAPISpecURL = strings.TrimRight(handler.options.APIBaseURL, "/") + "/server/swagger"
	page.GraphQLEndpoint = strings.TrimRight(handler.options.APIBaseURL, "/") + "/server/graphql"
	page.TextBrowser = isTextBrowser(r)
	if page.IsSecurity {
		page.SecurityOverview = handler.securityOverviewFor(r, lang)
	}
	if page.IsSecurityPolicy {
		policy := strings.ReplaceAll(locale.Text("security.policy.default"), "{app_name}", handler.options.ProjectName)
		if handler.options.SecurityDefaultPolicyFor != nil {
			if generated := handler.options.SecurityDefaultPolicyFor(r, lang); generated != "" {
				policy = generated
			}
		}
		if handler.options.SecurityPolicyFor != nil {
			if configured := handler.options.SecurityPolicyFor(r, lang); configured != "" {
				policy = configured
			}
		}
		page.SecurityPolicySource = policy
		page.SecurityPolicy = markdownHTML(policy)
	}
	if page.IsSecurityThanks && handler.options.SecurityThanksFor != nil {
		page.SecurityThanks = normalizeSecurityThanks(handler.options.SecurityThanksFor(r, lang))
	}
	if page.IsSwagger && handler.options.OpenAPISpecFor != nil {
		page.OpenAPIOperations = openAPIOperations(handler.options.OpenAPISpecFor(r))
	}
	page.ThemeColor = handler.options.ThemeColor
	page.Languages, page.Text, page.ContactEnabled = i18n.Languages(), locale.Text, handler.options.ContactEnabled
	page.TextFormat = func(key, name, value string) string {
		return i18n.TranslateFormat(locale, key, map[string]string{name: value})
	}
	page.LanguageAutomatic = i18n.TranslateFormat(locale, "label.automatic_detected", map[string]string{"language": locale.Meta.NativeName})
	page.ContactFields, page.Captcha = handler.options.ContactFields, handler.options.ContactCaptcha
	page.ConsentRequired, page.ConsentCategories = handler.options.ConsentRequired, handler.consentCategories(r)
	page.ConsentVisible, page.ConsentAccepted = !consentCookieAccepted(r), consentCookieAccepted(r)
	page.RequestPath = r.URL.RequestURI()
	if page.IsSecurityReport {
		page.RequestPath = r.URL.Path
	}
	page.AssetStamp = handler.options.AssetStamp
	page.OfflineVariant = offlineVariant(page.Theme, page.Language, readConsent(r))
	page.Title, page.Lead = localizedTitle(locale, slug, handler.options.ProjectName), localizedLead(locale, slug)
	page.BuildStamp = localizedBuildStamp(r, locale, handler.options.BuildTime)
	page.FormatTime = func(value time.Time) string { return i18n.FormatTime(r, value, lang) }
	page.HealthTime = func(value string) string {
		parsed, err := time.Parse(time.RFC3339, value)
		if err != nil {
			return ""
		}
		return i18n.FormatTime(r, parsed, lang)
	}
	page.HealthDuration = func(value time.Duration) string { return i18n.FormatDuration(value, lang) }
	if content, found := handler.pageContentFor(r, slug, lang); found {
		if content.Title != "" {
			page.Title = content.Title
		}
		if content.Lead != "" {
			page.Lead = content.Lead
		}
		page.Content, page.ContentSource, page.ContentFormat, page.HasContent = markdownHTML(content.Content), content.Content, content.Format, content.Content != ""
	}
	page.ThemeLabel = i18n.TranslateFormat(locale, "theme.current", map[string]string{"theme": locale.Text("theme." + page.Theme)})
	page.Section = locale.Text("section.information")
	for index, item := range page.Items {
		page.Items[index] = locale.Text(strings.TrimPrefix(item, "@"))
	}
	for index, link := range page.Links {
		page.Links[index].Label = locale.Text(strings.TrimPrefix(link.Label, "@"))
		if link.Desc != "" {
			page.Links[index].Desc = locale.Text(strings.TrimPrefix(link.Desc, "@"))
		}
	}
	if page.IsHome {
		page.Title, page.Lead = locale.Text("page.home.title"), locale.Text("page.home.lead")
		for index := range page.HomepageSections {
			page.HomepageSections[index].TitleKey = strings.TrimPrefix(page.HomepageSections[index].TitleKey, "@")
			page.HomepageSections[index].DescriptionKey = strings.TrimPrefix(page.HomepageSections[index].DescriptionKey, "@")
		}
	}
	if page.IsHealth {
		page.Section = locale.Text("section.status")
		page.Health = handler.options.Health
		if handler.options.HealthFor != nil {
			page.Health = handler.options.HealthFor(r, lang)
		}
		page.HealthStatusClass = healthStatusClass(page.Health.Status)
		page.HealthStatus = locale.Text("health.status." + page.Health.Status)
		for index := range page.Health.Checks {
			check := &page.Health.Checks[index]
			check.Label = healthCheckLabel(locale, *check)
			check.StatusClass = healthStatusClass(check.Status)
			check.StatusText = locale.Text("health.status." + check.Status)
			if check.Icon == "" {
				check.Icon = healthStatusIcon(check.Status)
			}
		}
	}
	if page.IsMCP {
		data := MCPPageData{Enabled: true, URL: handler.options.MCPURL, Aliases: handler.options.MCPAliases, Tools: handler.options.MCPTools, Project: handler.options.MCPProject}
		if handler.options.MCPFor != nil {
			data = handler.options.MCPFor(r, lang)
		}
		page.MCPURL, page.MCPAliases, page.MCPTools, page.MCPProject, page.MCPOperatorHasMore = data.URL, append([]string(nil), data.Aliases...), append([]Tool(nil), data.Tools...), markdownHTML(projectHelp(locale, data.Project, data.Tools)), data.OperatorHasMore
	}
	if page.IsAbout {
		page.Tagline = handler.options.Tagline
	}
	if page.IsPrivacy {
		page.Privacy = handler.privacyPageData(r, lang, locale)
	}
	if page.IsContact {
		if handler.options.ContactPageFor == nil {
			handler.renderError(w, r, http.StatusServiceUnavailable, "state.not_configured")
			return
		}
		page.Contact = handler.options.ContactPageFor(r, lang, r.URL.Query().Get("type"))
		page.ContactEnabled = page.Contact.Enabled
		page.RequestPath = "/server/contact"
		w.Header().Set("Cache-Control", "no-store")
		if !page.Contact.Enabled {
			handler.renderError(w, r, http.StatusNotFound, "errors.not_found")
			return
		}
		if page.Contact.Purpose == "" {
			page.Contact.Purpose = locale.Text("contact.purpose")
		}
		if page.Contact.SecurityURL == "" {
			page.Contact.SecurityURL = "/server/security"
		}
		if page.Contact.AbuseNotice == "" {
			page.Contact.AbuseNotice = locale.Text("contact.abuse_notice")
		}
		if len(page.Contact.Types) == 0 {
			page.Contact.Types = []ContactType{{Code: "abuse", LabelKey: "contact.type.abuse"}, {Code: "dmca", LabelKey: "contact.type.dmca"}, {Code: "privacy", LabelKey: "contact.type.privacy"}}
			if page.Contact.SecurityMode {
				page.Contact.Types = append(page.Contact.Types, ContactType{Code: "security", LabelKey: "contact.type.security"})
			}
		}
		if page.Contact.Title != "" {
			page.Title = page.Contact.Title
		} else if page.Contact.Type != "" {
			page.Title = locale.Text("contact.type." + page.Contact.Type)
		}
		if page.Contact.Lead != "" {
			page.Lead = page.Contact.Lead
		}
		for index := range page.Contact.Fields {
			if page.Contact.Fields[index].LabelKey == "" {
				page.Contact.Fields[index].LabelKey = "contact.field." + page.Contact.Fields[index].Name
			}
			if value, ok := page.Contact.Values[page.Contact.Fields[index].Name]; ok {
				page.Contact.Fields[index].Value = value
			}
		}
		page.ContactFields, page.Captcha = page.Contact.Fields, page.Contact.Captcha
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	}
	if handler.options.AuthFor != nil {
		page.Auth = handler.options.AuthFor(r, lang)
	}
	if page.IsLogin {
		if !page.Auth.LoginEnabled {
			handler.renderError(w, r, http.StatusNotFound, "errors.not_found")
			return
		}
		page.Title = locale.Text("page.login.title")
		page.Lead = locale.Text("page.login.lead")
	}
	if q, ok := r.URL.Query()["lang"]; ok && len(q) > 0 && i18n.Supported(q[0]) && preferencesAllowed(r) {
		setPreferenceCookie(w, r, "lang", lang)
	}
	mode := detectClientType(r)
	if mode == "json" {
		handler.writePageJSON(w, r, page, slug, locale)
		return
	}
	if mode == "text" {
		handler.writePageText(w, page, locale)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Language", lang)
	w.Header().Add("Vary", "Accept, User-Agent, Accept-Language")
	if page.IsHealth && handler.options.HealthStatusCodeFor != nil {
		w.WriteHeader(handler.options.HealthStatusCodeFor())
	}
	if r.Method == http.MethodGet && slug != "preferences" && slug != "contact" && !page.IsSecurityReport && (handler.options.IsAuthenticated == nil || !handler.options.IsAuthenticated(r)) {
		w.Header().Add("Vary", "Cookie")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Offline-Cache", "public")
		w.Header().Set("X-Offline-Variant", page.OfflineVariant)
	}
	if r.Method != http.MethodHead {
		_ = handler.template.ExecuteTemplate(w, "public.tmpl", page)
	}
}

func (handler *Handler) serveDebugError500(w http.ResponseWriter, r *http.Request) {
	if !handler.options.DebugEndpointsEnabled {
		handler.renderError(w, r, http.StatusNotFound, "errors.not_found")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		handler.renderError(w, r, http.StatusMethodNotAllowed, "errors.method_not_allowed")
		return
	}
	if handler.options.OperatorAuthenticated == nil || !handler.options.OperatorAuthenticated(r) {
		handler.renderError(w, r, http.StatusUnauthorized, "errors.unauthorized")
		return
	}
	handler.renderError(w, r, http.StatusInternalServerError, "errors.internal")
}

func (handler *Handler) renderError(w http.ResponseWriter, r *http.Request, status int, key string) {
	locale, lang := requestLocale(r, handler.options.DefaultLanguage)
	theme := requestedTheme(r)
	title := "error.title"
	if status >= http.StatusInternalServerError {
		title = "error.internal_title"
	}
	page := Page{Title: locale.Text(title), Lead: locale.Text(key), Theme: theme, ThemeLabel: i18n.TranslateFormat(locale, "theme.current", map[string]string{"theme": locale.Text("theme." + theme)}), Language: lang, LanguageName: locale.Meta.NativeName, LanguageChoice: languagePreference(r), Direction: locale.Meta.Direction, Section: locale.Text("section.information"), IsError: true, CSRFToken: handler.csrfToken(w, r), Version: handler.options.Version, BuildCommit: handler.options.BuildCommit, BuildStamp: localizedBuildStamp(r, locale, handler.options.BuildTime), ProjectName: handler.options.ProjectName, RepositoryURL: handler.options.RepositoryURL, OfficialSite: handler.options.OfficialSite, Text: locale.Text, TextFormat: func(key, name, value string) string {
		return i18n.TranslateFormat(locale, key, map[string]string{name: value})
	}, ConsentVisible: !consentCookieAccepted(r), ConsentCategories: handler.consentCategories(r), FormatTime: func(value time.Time) string { return i18n.FormatTime(r, value, lang) }}
	page.ThemeColor, page.AssetStamp, page.DocsURL = handler.options.ThemeColor, handler.options.AssetStamp, handler.options.DocsURL
	w.Header().Set("Content-Language", lang)
	w.Header().Add("Vary", "Accept, User-Agent, Accept-Language")
	if mode := detectClientType(r); mode == "json" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		if r.Method != http.MethodHead {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": httpErrorCode(status), "message": page.Lead, "language": lang})
		}
		return
	} else if mode == "text" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		if r.Method != http.MethodHead {
			_, _ = fmt.Fprintf(w, "%s\n\n%s\n", page.Title, page.Lead)
		}
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_ = handler.template.ExecuteTemplate(w, "public.tmpl", page)
	}
}

func (handler *Handler) pageFor(slug string) (Page, bool) {
	p := Page{}
	if strings.HasPrefix(slug, "security/report/") {
		p.IsSecurityReport = true
		return p, true
	}
	switch slug {
	case "home":
		p.IsHome = true
		p.HomepageSections = []HomepageSection{{
			ID:       "quick-start",
			TitleKey: "home.quick_start.title",
			Commands: []HomepageCommand{{
				ID:      "ask",
				Lang:    "bash",
				Command: `casai ask "Write a concise greeting"`,
			}},
		}}
	case "about":
		p.IsAbout = true
		p.Items = []string{"about.item.cli", "about.item.web", "about.item.models", "about.item.data", "about.item.compatibility", "about.item.agentic"}
	case "help":
		p.IsHelp = true
		p.Items = []string{"help.item.start"}
		p.Links = []Link{{"page.mcp.title", "/server/help/mcp", "page.mcp.lead"}}
	case "help/mcp":
		p.IsMCP = true
		p.BreadcrumbHref = "/server/help"
		p.BreadcrumbLabel = "nav.help"
	case "privacy":
		p.IsPrivacy = true
		p.Items = []string{"privacy.data", "privacy.providers", "privacy.telemetry"}
	case "terms":
		p.IsTerms = true
		p.Items = []string{"terms.acceptance", "terms.use", "terms.liability", "terms.changes", "terms.law", "terms.accounts", "terms.content", "terms.termination"}
	case "contact":
		p.IsContact = true
	case "dpo":
		p.Items = []string{"dpo.unconfigured"}
	case "security":
		p.IsSecurity = true
	case "security/policy":
		p.IsSecurityPolicy = true
	case "security/thanks":
		p.IsSecurityThanks = true
	case "docs/swagger":
		p.IsSwagger = true
	case "docs/graphql":
		p.IsGraphQL = true
	case "healthz":
		p.IsHealth = true
	case "preferences":
		p.IsSettings = true
	case "login":
		p.IsLogin = true
	default:
		return Page{}, false
	}
	for i, item := range p.Items {
		p.Items[i] = "@" + item
	}
	for i := range p.Links {
		p.Links[i].Label = "@" + p.Links[i].Label
		if p.Links[i].Desc != "" {
			p.Links[i].Desc = "@" + p.Links[i].Desc
		}
	}
	return p, true
}

func mergeOptions(d, s Options) Options {
	if s.ProjectName != "" {
		d.ProjectName = s.ProjectName
	}
	if s.Version != "" {
		d.Version = s.Version
	}
	if s.BuildCommit != "" {
		d.BuildCommit = s.BuildCommit
	}
	if s.BuildTime != "" {
		d.BuildTime = s.BuildTime
	}
	if s.AssetStamp != "" {
		d.AssetStamp = s.AssetStamp
	} else if s.Version != "" {
		d.AssetStamp = s.Version
	}
	if s.ThemeColor != "" {
		d.ThemeColor = s.ThemeColor
	}
	if s.DocsURL != "" {
		d.DocsURL = s.DocsURL
	}
	if i18n.Supported(s.DefaultLanguage) {
		d.DefaultLanguage = strings.ToLower(s.DefaultLanguage)
	}
	if s.RepositoryURL != "" {
		d.RepositoryURL = s.RepositoryURL
	}
	if s.OfficialSite != "" {
		d.OfficialSite = s.OfficialSite
	}
	if s.APIBaseURL != "" {
		d.APIBaseURL = s.APIBaseURL
	}
	d.OpenAPISpecFor = s.OpenAPISpecFor
	if s.PageContent != nil {
		d.PageContent = s.PageContent
	}
	if s.Health.Status != "" || s.Health.Checks != nil {
		d.Health = s.Health
	}
	d.PageContentFor, d.PrivacyFor, d.HealthFor = s.PageContentFor, s.PrivacyFor, s.HealthFor
	d.HealthJSONFor, d.HealthStatusCodeFor = s.HealthJSONFor, s.HealthStatusCodeFor
	if s.MCPURL != "" {
		d.MCPURL = s.MCPURL
	}
	if s.MCPAliases != nil {
		d.MCPAliases = append([]string(nil), s.MCPAliases...)
	}
	if s.MCPTools != nil {
		d.MCPTools = append([]Tool(nil), s.MCPTools...)
	}
	if s.MCPProject != "" {
		d.MCPProject = s.MCPProject
	}
	d.MCPFor = s.MCPFor
	d.SecurityOverviewFor, d.SecurityPolicyFor, d.SecurityDefaultPolicyFor, d.SecurityThanksFor = s.SecurityOverviewFor, s.SecurityPolicyFor, s.SecurityDefaultPolicyFor, s.SecurityThanksFor
	d.SecurityReportStatusFor = s.SecurityReportStatusFor
	d.SecurityPGPKey, d.SecurityReportStatus, d.SecurityReportStatusHead = s.SecurityPGPKey, s.SecurityReportStatus, s.SecurityReportStatusHead
	d.MetricsEnabled, d.MetricsRootEnabled, d.MetricsAllowUnauthenticated = s.MetricsEnabled, s.MetricsRootEnabled, s.MetricsAllowUnauthenticated
	d.MetricsPrometheus, d.MetricsGrafana, d.MetricsLoki = s.MetricsPrometheus, s.MetricsGrafana, s.MetricsLoki
	d.MetricsMiddleware = s.MetricsMiddleware
	d.AuthenticationResult = s.AuthenticationResult
	d.SecurityLanguages = append([]string(nil), s.SecurityLanguages...)
	d.APICache = s.APICache
	d.ContactEnabled = s.ContactEnabled
	d.ContactFields = append([]ContactField(nil), s.ContactFields...)
	d.ContactCaptcha = s.ContactCaptcha
	d.ContactSubmit = s.ContactSubmit
	d.ContactAPI = s.ContactAPI
	d.ContactPageFor = s.ContactPageFor
	d.IsAuthenticated = s.IsAuthenticated
	d.AuthFor = s.AuthFor
	d.DebugEndpointsEnabled = s.DebugEndpointsEnabled
	d.OperatorAuthenticated = s.OperatorAuthenticated
	d.AuthLoginSubmit = s.AuthLoginSubmit
	d.AuthLogoutSubmit = s.AuthLogoutSubmit
	d.InstanceAction = s.InstanceAction
	d.ConsentRequired = s.ConsentRequired
	d.ConsentCategories = append([]ConsentCategory(nil), s.ConsentCategories...)
	d.AnalyticsEnabled = s.AnalyticsEnabled
	if s.Tagline != "" {
		d.Tagline = s.Tagline
	}
	return d
}

func (h *Handler) pageContent(slug, lang string) (PageContent, bool) {
	values, ok := h.options.PageContent[slug]
	if !ok {
		return PageContent{}, false
	}
	if p, ok := values[lang]; ok {
		return p, true
	}
	if p, ok := values["default"]; ok {
		return p, true
	}
	p, ok := values["en"]
	return p, ok
}
func (h *Handler) pageContentFor(r *http.Request, slug, lang string) (PageContent, bool) {
	if h.options.PageContentFor != nil {
		if content, ok := h.options.PageContentFor(r, slug, lang); ok {
			return content, true
		}
	}
	return h.pageContent(slug, lang)
}
func projectHelp(locale i18n.Locale, configured string, tools []Tool) string {
	if strings.TrimSpace(configured) != "" {
		return configured
	}
	var content strings.Builder
	if len(tools) > 0 {
		content.WriteString("## Available tools\n\n")
		for _, tool := range tools {
			fmt.Fprintf(&content, "- `%s`: %s\n", tool.Name, strings.TrimSpace(tool.Summary))
		}
		content.WriteString("\n")
	}
	content.WriteString(locale.Text("mcp.project.default"))
	return content.String()
}
func healthCheckLabel(locale i18n.Locale, check HealthCheck) string {
	if text, ok := locale.Messages["health.check."+check.Key]; ok {
		return text
	}
	kind, id := check.Kind, check.ID
	if kind == "" {
		kind, id, _ = strings.Cut(check.Key, "_")
	}
	if _, ok := locale.Messages["health.check_kind."+kind]; ok {
		return i18n.TranslateFormat(locale, "health.check_kind."+kind, map[string]string{"id": id})
	}
	return i18n.TranslateFormat(locale, "health.check.unknown", map[string]string{"key": check.Key})
}
func healthStatusClass(status string) string {
	switch status {
	case "ok":
		return "ok"
	case "degraded":
		return "warning"
	default:
		return "error"
	}
}
func healthStatusIcon(status string) string {
	switch status {
	case "ok":
		return "✅"
	case "degraded":
		return "⚠️"
	default:
		return "❌"
	}
}
func localizedTitle(l i18n.Locale, s, projectName string) string {
	if strings.HasPrefix(s, "security/report/") {
		s = "security.report"
	}
	if s == "healthz" {
		s = "health"
	}
	if s == "help/mcp" {
		s = "mcp"
	}
	title := l.Text("page." + strings.ReplaceAll(s, "/", ".") + ".title")
	if s == "about" {
		title = strings.ReplaceAll(title, "{app_name}", projectName)
	}
	return title
}
func localizedLead(l i18n.Locale, s string) string {
	if strings.HasPrefix(s, "security/report/") {
		s = "security.report"
	}
	if s == "healthz" {
		s = "health"
	}
	if s == "help/mcp" {
		s = "mcp"
	}
	return l.Text("page." + strings.ReplaceAll(s, "/", ".") + ".lead")
}
func httpErrorCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "BAD_REQUEST"
	case http.StatusUnauthorized:
		return "UNAUTHORIZED"
	case http.StatusForbidden:
		return "FORBIDDEN"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusMethodNotAllowed:
		return "METHOD_NOT_ALLOWED"
	case http.StatusNotAcceptable:
		return "NOT_ACCEPTABLE"
	case http.StatusConflict:
		return "CONFLICT"
	case http.StatusRequestEntityTooLarge:
		return "CONTENT_TOO_LARGE"
	case http.StatusTooManyRequests:
		return "RATE_LIMITED"
	case http.StatusBadGateway:
		return "UPSTREAM_ERROR"
	case http.StatusServiceUnavailable:
		return "SERVICE_UNAVAILABLE"
	default:
		return "SERVER_ERROR"
	}
}
func localizedBuildStamp(r *http.Request, l i18n.Locale, raw string) string {
	if raw == "" {
		return l.Text("footer.build_unavailable")
	}
	t, e := time.Parse(time.RFC3339, raw)
	if e != nil {
		return l.Text("footer.build_unavailable")
	}
	return i18n.TranslateFormat(l, "footer.last_update", map[string]string{"datetime": i18n.FormatTime(r, t, l.Meta.Code)})
}

func requestLocale(r *http.Request, defaultLanguage string) (i18n.Locale, string) {
	lang := ""
	if values, exists := r.URL.Query()["lang"]; exists {
		lang = "en"
		if len(values) > 0 && i18n.Supported(values[0]) {
			lang = strings.ToLower(values[0])
		}
	} else if c, e := r.Cookie("lang"); e == nil && c.Value != "" {
		lang = "en"
		if i18n.Supported(c.Value) {
			lang = strings.ToLower(c.Value)
		}
	} else {
		lang = acceptLanguage(r.Header.Get("Accept-Language"))
	}
	if lang == "" {
		lang = defaultLanguage
	}
	if !i18n.Supported(lang) {
		lang = "en"
	}
	l, e := i18n.Load(lang)
	if e != nil {
		l, _ = i18n.Load("en")
		lang = "en"
	}
	return l, lang
}
func acceptLanguage(raw string) string {
	best := ""
	qBest := -1.0
	for _, item := range strings.Split(raw, ",") {
		parts := strings.Split(strings.TrimSpace(item), ";")
		code := strings.ToLower(strings.TrimSpace(parts[0]))
		q := 1.0
		for _, param := range parts[1:] {
			param = strings.TrimSpace(param)
			if strings.HasPrefix(param, "q=") {
				if _, e := fmt.Sscanf(param[2:], "%f", &q); e != nil {
					q = 0
				}
			}
		}
		if q <= 0 || code == "*" {
			continue
		}
		candidate := code
		if !i18n.Supported(candidate) && len(code) > 2 {
			candidate = code[:2]
		}
		if i18n.Supported(candidate) && q > qBest {
			best, qBest = candidate, q
		}
	}
	return best
}
func requestedTheme(r *http.Request) string {
	if c, e := r.Cookie("theme"); e == nil && (c.Value == "dark" || c.Value == "light" || c.Value == "auto") {
		return c.Value
	}
	return "dark"
}
func languagePreference(r *http.Request) string {
	if c, e := r.Cookie("lang"); e == nil && i18n.Supported(c.Value) {
		return strings.ToLower(c.Value)
	}
	return "auto"
}

func (h *Handler) savePreferences(w http.ResponseWriter, r *http.Request) {
	if e := r.ParseForm(); e != nil || !validCSRF(r) {
		h.renderError(w, r, http.StatusForbidden, "errors.invalid_request")
		return
	}
	theme := r.Form.Get("theme")
	if theme != "dark" && theme != "light" && theme != "auto" {
		theme = "dark"
	}
	lang := r.Form.Get("lang")
	if lang != "auto" && !i18n.Supported(lang) {
		lang = "en"
	}
	if preferencesAllowed(r) {
		setPreferenceCookie(w, r, "theme", theme)
		if r.Form.Has("lang") {
			if lang == "auto" {
				expireCookie(w, r, "lang")
			} else {
				setPreferenceCookie(w, r, "lang", lang)
			}
		}
	}
	http.Redirect(w, r, "/server/preferences", http.StatusSeeOther)
}

type consentState struct {
	Essential   bool  `json:"essential"`
	Preferences bool  `json:"preferences"`
	Analytics   bool  `json:"analytics"`
	Timestamp   int64 `json:"timestamp"`
}

func readConsent(r *http.Request) consentState {
	c, e := r.Cookie("cookie_consent")
	if e != nil {
		return consentState{}
	}
	raw, e := url.PathUnescape(c.Value)
	if e != nil {
		return consentState{}
	}
	var state consentState
	if json.Unmarshal([]byte(raw), &state) != nil || !state.Essential {
		return consentState{}
	}
	return state
}
func (h *Handler) saveConsent(w http.ResponseWriter, r *http.Request) {
	if e := r.ParseForm(); e != nil || !validCSRF(r) {
		h.renderError(w, r, http.StatusForbidden, "errors.invalid_request")
		return
	}
	state := consentState{Essential: true, Timestamp: time.Now().Unix()}
	switch r.Form.Get("choice") {
	case "accept":
		state.Preferences = true
		state.Analytics = h.options.AnalyticsEnabled
	case "save":
		if r.Form.Has("consent_preferences") || r.Form.Has("consent_analytics") {
			state.Preferences = r.Form.Has("consent_preferences")
			state.Analytics = r.Form.Has("consent_analytics") && h.options.AnalyticsEnabled
		} else {
			for _, category := range r.Form["category"] {
				if category == "preferences" {
					state.Preferences = true
				}
				if category == "analytics" && h.options.AnalyticsEnabled {
					state.Analytics = true
				}
			}
		}
	case "decline":
	default:
		h.renderError(w, r, http.StatusBadRequest, "errors.invalid_request")
		return
	}
	data, _ := json.Marshal(state)
	http.SetCookie(w, &http.Cookie{Name: "cookie_consent", Value: url.PathEscape(string(data)), Path: "/", MaxAge: 31536000, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil, HttpOnly: true})
	http.Redirect(w, r, safeReturnTo(r.Form.Get("return_to")), http.StatusSeeOther)
}

func (h *Handler) saveCCPA(w http.ResponseWriter, r *http.Request) {
	if r.ParseForm() != nil || !validCSRF(r) {
		h.renderError(w, r, http.StatusForbidden, "errors.invalid_request")
		return
	}
	if h.options.PrivacyFor == nil {
		h.renderError(w, r, http.StatusNotFound, "errors.not_found")
		return
	}
	_, language := requestLocale(r, h.options.DefaultLanguage)
	if !h.options.PrivacyFor(r, language).Sold {
		h.renderError(w, r, http.StatusNotFound, "errors.not_found")
		return
	}
	switch r.Form.Get("choice") {
	case "opt-out":
		http.SetCookie(w, &http.Cookie{Name: "ccpa_opt_out", Value: "true", Path: "/", MaxAge: 31536000, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil, HttpOnly: true})
		state := consentState{Essential: true, Timestamp: time.Now().Unix()}
		data, _ := json.Marshal(state)
		http.SetCookie(w, &http.Cookie{Name: "cookie_consent", Value: url.PathEscape(string(data)), Path: "/", MaxAge: 31536000, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil, HttpOnly: true})
	case "opt-in":
		expireCookie(w, r, "ccpa_opt_out")
	default:
		h.renderError(w, r, http.StatusBadRequest, "errors.invalid_request")
		return
	}
	returnTo := r.Form.Get("return_to")
	if returnTo == "" {
		returnTo = "/server/privacy#ccpa-opt-out"
	}
	http.Redirect(w, r, safeReturnTo(returnTo), http.StatusSeeOther)
}

func (h *Handler) consentCategories(r *http.Request) []ConsentCategory {
	out := append([]ConsentCategory(nil), h.options.ConsentCategories...)
	if out == nil {
		out = []ConsentCategory{{Name: "essential", Required: true}, {Name: "preferences"}}
		if h.options.AnalyticsEnabled {
			out = append(out, ConsentCategory{Name: "analytics"})
		}
	}
	state := readConsent(r)
	kept := out[:0]
	for i := range out {
		switch out[i].Name {
		case "essential":
			out[i].Required = true
			out[i].Accepted = true
		case "preferences":
			out[i].Accepted = state.Preferences
		case "analytics":
			if !h.options.AnalyticsEnabled {
				continue
			}
			out[i].Accepted = state.Analytics
		}
		kept = append(kept, out[i])
	}
	return kept
}
func consentCookieAccepted(r *http.Request) bool { return readConsent(r).Essential }
func preferencesAllowed(r *http.Request) bool    { return readConsent(r).Preferences }
func setPreferenceCookie(w http.ResponseWriter, r *http.Request, n, v string) {
	http.SetCookie(w, &http.Cookie{Name: n, Value: v, Path: "/", MaxAge: 31536000, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil, HttpOnly: true})
}
func expireCookie(w http.ResponseWriter, r *http.Request, n string) {
	http.SetCookie(w, &http.Cookie{Name: n, Value: "", Path: "/", MaxAge: -1, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil, HttpOnly: true})
}
func safeReturnTo(v string) string {
	if v == "" || !strings.HasPrefix(v, "/") || strings.HasPrefix(v, "//") {
		return "/server/preferences"
	}
	return v
}

func (h *Handler) csrfToken(w http.ResponseWriter, r *http.Request) string {
	if c, e := r.Cookie("csrf_token"); e == nil && len(c.Value) == 64 {
		if _, e := hex.DecodeString(c.Value); e == nil {
			return c.Value
		}
	}
	b := make([]byte, 32)
	if _, e := rand.Read(b); e != nil {
		return ""
	}
	token := hex.EncodeToString(b)
	http.SetCookie(w, &http.Cookie{Name: "csrf_token", Value: token, Path: "/", SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil, HttpOnly: false})
	return token
}
func validCSRF(r *http.Request) bool {
	c, e := r.Cookie("csrf_token")
	if e != nil {
		return false
	}
	token := r.Form.Get("csrf_token")
	return len(token) == len(c.Value) && subtle.ConstantTimeCompare([]byte(c.Value), []byte(token)) == 1
}

func detectClientType(r *http.Request) string {
	a := strings.ToLower(strings.TrimSpace(r.Header.Get("Accept")))
	if acceptsExplicit(a, "application/json") {
		return "json"
	}
	if acceptsExplicit(a, "text/html") {
		return "html"
	}
	if acceptsExplicit(a, "text/plain") {
		return "text"
	}
	if a == "*/*" || a == "" {
		ua := strings.ToLower(r.UserAgent())
		if a == "*/*" {
			return "html"
		}
		if isTextBrowser(r) {
			return "html"
		}
		for _, x := range []string{"curl/", "wget/", "httpie", "python-requests", "go-http-client", "libwww-perl", "java/"} {
			if strings.Contains(ua, x) {
				return "text"
			}
		}
	}
	return "html"
}

func isTextBrowser(r *http.Request) bool {
	ua := strings.ToLower(r.UserAgent())
	for _, candidate := range []string{"lynx", "w3m", "links", "elinks", "www/"} {
		if strings.Contains(ua, candidate) {
			return true
		}
	}
	return false
}

func openAPIOperations(specification []byte) []APIOperation {
	var document struct {
		Paths map[string]map[string]struct {
			Summary     string `json:"summary"`
			OperationID string `json:"operationId"`
		} `json:"paths"`
	}
	if len(specification) == 0 || json.Unmarshal(specification, &document) != nil {
		return nil
	}
	operations := make([]APIOperation, 0)
	for pathName, methods := range document.Paths {
		for method, operation := range methods {
			method = strings.ToUpper(method)
			switch method {
			case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions, http.MethodTrace:
			default:
				continue
			}
			summary := strings.TrimSpace(operation.Summary)
			if summary == "" {
				summary = operation.OperationID
			}
			operations = append(operations, APIOperation{Method: method, Path: pathName, Summary: summary})
		}
	}
	sort.Slice(operations, func(i, j int) bool {
		if operations[i].Path != operations[j].Path {
			return operations[i].Path < operations[j].Path
		}
		return operations[i].Method < operations[j].Method
	})
	return operations
}
func acceptsExplicit(header, media string) bool {
	for _, item := range strings.Split(header, ",") {
		parts := strings.Split(strings.TrimSpace(item), ";")
		if strings.TrimSpace(parts[0]) != media {
			continue
		}
		q := 1.0
		for _, p := range parts[1:] {
			p = strings.TrimSpace(p)
			if strings.HasPrefix(p, "q=") {
				if _, e := fmt.Sscanf(p[2:], "%f", &q); e != nil {
					q = 0
				}
			}
		}
		if q > 0 {
			return true
		}
	}
	return false
}

func (h *Handler) writePageJSON(w http.ResponseWriter, r *http.Request, page Page, slug string, locale i18n.Locale) {
	w.Header().Set("Content-Language", page.Language)
	w.Header().Add("Vary", "Accept, User-Agent, Accept-Language")
	content := page.ContentSource
	if content == "" {
		var items []string
		for _, item := range page.Items {
			items = append(items, locale.Text(strings.TrimPrefix(item, "@")))
		}
		content = strings.Join(items, "\n\n")
	}
	format := page.ContentFormat
	if format == "" {
		format = "markdown"
	}
	data := map[string]any{"title": page.Title, "content": content, "format": format, "language": page.Language}
	if slug == "help" {
		data["pages"] = []map[string]string{{"title": locale.Text("page.mcp.title"), "path": "/server/help/mcp"}}
	}
	if page.IsAbout {
		data["licenses"] = page.LicenseContent
		data["version"], data["commit"], data["build_date"] = page.Version, page.BuildCommit, page.BuildStamp
	}
	if slug == "help/mcp" {
		data = map[string]any{"enabled": page.MCPURL != "", "url": page.MCPURL, "aliases": page.MCPAliases, "auth": map[string]string{"scheme": "Bearer"}, "tools": page.MCPTools, "project": string(page.MCPProject)}
	}
	if slug == "contact" {
		data["enabled"], data["fields"], data["captcha"] = page.ContactEnabled, page.ContactFields, page.Captcha
	}
	if slug == "privacy" {
		consentMessage := page.Privacy.ConsentMessage
		if page.Privacy.Sold && page.Privacy.ConsentMessageIfSold != "" {
			consentMessage = page.Privacy.ConsentMessageIfSold
		}
		if consentMessage == "" {
			key := "privacy.consent.message"
			if page.Privacy.Sold {
				key = "privacy.consent.message_if_sold"
			}
			consentMessage = locale.Text(key)
		}
		data = map[string]any{
			"summary": map[string]bool{
				"data_stored_on_server": page.Privacy.StoredOnServer,
				"data_sold":             page.Privacy.Sold,
				"user_control":          true,
			},
			"cookies": map[string]any{
				"essential":   map[string]any{"enabled": true, "description": page.Privacy.Cookies["essential"]},
				"preferences": map[string]any{"enabled": page.Privacy.PreferencesCookiesEnabled, "description": page.Privacy.Cookies["preferences"]},
				"analytics":   map[string]any{"enabled": page.Privacy.AnalyticsCookiesEnabled, "description": page.Privacy.Cookies["analytics"]},
			},
			"data": map[string]any{
				"sold":             page.Privacy.Sold,
				"stored_on_server": page.Privacy.StoredOnServer,
				"sharing":          page.Privacy.Sharing,
			},
			"tracking": map[string]any{
				"enabled":   page.Privacy.AnalyticsEnabled,
				"type":      page.Privacy.TrackingType,
				"type_name": page.Privacy.TrackingTypeName,
			},
			"retention": map[string]any{
				"period":             page.Privacy.Retention,
				"export_available":   page.Privacy.RetentionExportAvailable,
				"deletion_available": page.Privacy.RetentionDeletionAvailable,
			},
			"third_party": map[string]any{"services": page.Privacy.ThirdParties},
			"content": map[string]string{
				"consent_message": consentMessage,
				"data_usage":      page.Privacy.Usage,
			},
			"extension": string(page.Content),
		}
		if page.Privacy.Sold {
			data["ccpa"] = map[string]any{
				"applicable":     true,
				"opt_out_url":    page.Privacy.OptOutURL,
				"user_opted_out": page.Privacy.CCPAOptedOut,
			}
		}
	}
	if slug == "docs/swagger" {
		data["endpoint"], data["operations"] = page.OpenAPISpecURL, page.OpenAPIOperations
	}
	if slug == "docs/graphql" {
		data["endpoint"], data["read_only"] = page.GraphQLEndpoint, true
	}
	if slug == "security" {
		data = map[string]any{
			"contacts": page.SecurityOverview.Contacts, "expires": page.SecurityOverview.Expires,
			"pgp": page.SecurityOverview.PGP, "policy_url": page.SecurityOverview.PolicyURL,
			"thanks_url": page.SecurityOverview.ThanksURL,
		}
		if page.SecurityOverview.ContactEnabled {
			data["report_url"] = page.SecurityOverview.ReportURL
		}
	}
	if slug == "security/policy" {
		data = map[string]any{"policy": page.SecurityPolicySource}
	}
	if slug == "security/thanks" {
		entries := page.SecurityThanks
		if entries == nil {
			entries = []SecurityThanksEntry{}
		}
		data = map[string]any{"entries": entries}
	}
	if r.Method != http.MethodHead {
		_ = api.WriteSuccess(w, http.StatusOK, data)
	} else {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	}
}

func normalizeSecurityOverview(data SecurityOverviewData) SecurityOverviewData {
	contactOrder := map[string]int{"github": 0, "contact_form": 1, "email": 2}
	contacts := make([]SecurityContact, 0, len(data.Contacts))
	seen := make(map[string]bool, len(data.Contacts))
	for _, contact := range data.Contacts {
		if _, allowed := contactOrder[contact.Type]; !allowed || seen[contact.Type] {
			continue
		}
		parsed, err := url.Parse(contact.Value)
		if err != nil || contact.Value == "" || strings.ContainsAny(contact.Value, "\r\n") || parsed.User != nil {
			continue
		}
		if contact.Type == "email" {
			if parsed.Scheme != "mailto" || parsed.Opaque == "" {
				continue
			}
		} else if (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
			continue
		}
		seen[contact.Type] = true
		contacts = append(contacts, contact)
	}
	sort.SliceStable(contacts, func(left, right int) bool {
		return contactOrder[contacts[left].Type] < contactOrder[contacts[right].Type]
	})
	data.Contacts = contacts
	if data.PGP.Available && (data.PGP.URL == nil || !validPublicURL(*data.PGP.URL) || data.PGP.Fingerprint == nil || !validPGPFingerprint(*data.PGP.Fingerprint)) {
		data.PGP.Available = false
	}
	if !data.PGP.Available {
		data.PGP.URL = nil
		data.PGP.Fingerprint = nil
	}
	if data.PolicyURL != nil && !validPublicURL(*data.PolicyURL) {
		data.PolicyURL = nil
	}
	if data.ThanksURL != nil && !validPublicURL(*data.ThanksURL) {
		data.ThanksURL = nil
	}
	if data.ReportURL != nil && !validPublicURL(*data.ReportURL) {
		data.ReportURL = nil
	}
	return data
}

func validPGPFingerprint(value string) bool {
	if len(value) != 40 || value != strings.ToUpper(value) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func (handler *Handler) securityOverviewFor(request *http.Request, language string) SecurityOverviewData {
	data := SecurityOverviewData{Contacts: []SecurityContact{}}
	data.ContactEnabled = handler.options.ContactEnabled
	if handler.options.SecurityOverviewFor != nil {
		data = handler.options.SecurityOverviewFor(request, language)
	}
	if !handler.options.ContactEnabled {
		contacts := data.Contacts[:0]
		for _, contact := range data.Contacts {
			if contact.Type != "contact_form" {
				contacts = append(contacts, contact)
			}
		}
		data.Contacts = contacts
		data.ReportURL = nil
	}
	data.ContactEnabled = handler.options.ContactEnabled
	return normalizeSecurityOverview(data)
}

func normalizeSecurityThanks(entries []SecurityThanksEntry) []SecurityThanksEntry {
	result := append([]SecurityThanksEntry(nil), entries...)
	sort.SliceStable(result, func(left, right int) bool {
		return result[left].Date > result[right].Date
	})
	return result
}

var securityCVEPattern = regexp.MustCompile(`^CVE-[0-9]{4}-[0-9]{4,}$`)

func validSecurityReportStatus(data SecurityReportStatusData) bool {
	if len(data.TrackingID) != 20 || !strings.HasPrefix(data.TrackingID, "sec_") {
		return false
	}
	id := strings.TrimPrefix(data.TrackingID, "sec_")
	if id != strings.ToLower(id) {
		return false
	}
	if _, err := hex.DecodeString(id); err != nil {
		return false
	}
	if !containsString([]string{"received", "triaged", "confirmed", "patching", "disclosed", "wont_fix"}, data.Status) {
		return false
	}
	if !containsString([]string{"critical", "high", "medium", "low", "informational"}, data.Severity) || len(data.ResearcherComment) > 2000 {
		return false
	}
	if data.DisclosureDate != "" {
		parsed, err := time.Parse("2006-01-02", data.DisclosureDate)
		if err != nil || parsed.Format("2006-01-02") != data.DisclosureDate {
			return false
		}
	}
	return data.CVEID == "" || securityCVEPattern.MatchString(data.CVEID)
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func (handler *Handler) serveSecurityTXT(w http.ResponseWriter, r *http.Request) {
	locale, language := requestLocale(r, handler.options.DefaultLanguage)
	w.Header().Set("Content-Language", language)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, locale.Text("errors.method_not_allowed"), http.StatusMethodNotAllowed)
		return
	}
	var content string
	var ok bool
	if handler.options.SecurityOverviewFor != nil {
		content, ok = renderSecurityTXT(handler.securityOverviewFor(r, language), handler.securityLanguages(), handler.options.DefaultLanguage)
	}
	if !ok || strings.TrimSpace(content) == "" {
		http.Error(w, locale.Text("state.not_configured"), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("Content-Language", language)
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(strings.TrimRight(content, "\r\n") + "\n"))
	}
}

func (handler *Handler) securityLanguages() []i18n.Language {
	available := i18n.Languages()
	byCode := make(map[string]i18n.Language, len(available))
	for _, language := range available {
		byCode[strings.ToLower(language.Code)] = language
	}
	selected := make([]i18n.Language, 0, len(available))
	seen := make(map[string]bool, len(available))
	codes := handler.options.SecurityLanguages
	if len(codes) == 0 {
		for _, language := range available {
			codes = append(codes, language.Code)
		}
	}
	for _, code := range codes {
		canonical := strings.ToLower(strings.TrimSpace(code))
		language, ok := byCode[canonical]
		if !ok || seen[canonical] {
			continue
		}
		seen[canonical] = true
		selected = append(selected, language)
	}
	defaultCode := strings.ToLower(handler.options.DefaultLanguage)
	if defaultCode == "" {
		defaultCode = "en"
	}
	if defaultLanguage, ok := byCode[defaultCode]; ok && !seen[defaultCode] {
		selected = append([]i18n.Language{defaultLanguage}, selected...)
	} else if seen[defaultCode] {
		for index, language := range selected {
			if strings.EqualFold(language.Code, defaultCode) && index > 0 {
				copy(selected[1:index+1], selected[0:index])
				selected[0] = language
				break
			}
		}
	}
	return selected
}

func renderSecurityTXT(data SecurityOverviewData, languages []i18n.Language, defaultLanguage string) (string, bool) {
	if len(data.Contacts) == 0 || data.Expires == "" || data.PolicyURL == nil {
		return "", false
	}
	if _, err := time.Parse(time.RFC3339, data.Expires); err != nil {
		return "", false
	}
	lines := make([]string, 0, len(data.Contacts)+4)
	for _, contact := range data.Contacts {
		parsed, err := url.Parse(contact.Value)
		if err != nil || contact.Value == "" || strings.ContainsAny(contact.Value, "\r\n") {
			return "", false
		}
		if parsed.Scheme == "mailto" && parsed.Opaque == "" {
			return "", false
		}
		if parsed.Scheme != "mailto" && ((parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil) {
			return "", false
		}
		lines = append(lines, "Contact: "+contact.Value)
	}
	if data.PGP.Available && data.PGP.URL != nil {
		if !validPublicURL(*data.PGP.URL) {
			return "", false
		}
		lines = append(lines, "Encryption: "+*data.PGP.URL)
	}
	if !validPublicURL(*data.PolicyURL) {
		return "", false
	}
	lines = append(lines, "Policy: "+*data.PolicyURL, "Expires: "+data.Expires)
	if len(languages) > 1 {
		ordered := make([]string, 0, len(languages))
		ordered = append(ordered, defaultLanguage)
		for _, language := range languages {
			if !strings.EqualFold(language.Code, defaultLanguage) {
				ordered = append(ordered, language.Code)
			}
		}
		lines = append(lines, "Preferred-Languages: "+strings.Join(ordered, ", "))
	}
	if data.PGP.Available && data.PGP.URL != nil {
		if !validPublicURL(*data.PGP.URL) {
			return "", false
		}
		lines = append(lines, "Encryption: "+*data.PGP.URL)
	}
	return strings.Join(lines, "\n"), true
}

func validPublicURL(value string) bool {
	parsed, err := url.Parse(value)
	return err == nil && parsed.User == nil && parsed.Host != "" && (parsed.Scheme == "http" || parsed.Scheme == "https") && !strings.ContainsAny(value, "\r\n")
}

func (h *Handler) writePageText(w http.ResponseWriter, p Page, l i18n.Locale) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Language", p.Language)
	w.Header().Add("Vary", "Accept, User-Agent, Accept-Language")
	_, _ = fmt.Fprintf(w, "%s\n\n%s\n", p.Title, p.Lead)
	if p.IsAbout {
		_, _ = fmt.Fprintf(w, "\n%s: %s\n%s: %s\n%s: %s\n\n%s\n", l.Text("about.version"), p.Version, l.Text("about.commit"), p.BuildCommit, l.Text("about.build_date"), p.BuildStamp, p.LicenseContent)
	}
	for _, item := range p.Items {
		_, _ = fmt.Fprintf(w, "- %s\n", l.Text(strings.TrimPrefix(item, "@")))
	}
	if p.HasContent {
		_, _ = fmt.Fprintf(w, "\n%s\n", string(p.Content))
	}
	if p.IsSecurity {
		for _, contact := range p.SecurityOverview.Contacts {
			_, _ = fmt.Fprintf(w, "\n%s: %s\n", l.Text("security.contact."+contact.Type), contact.Value)
		}
		if p.SecurityOverview.Expires != "" {
			_, _ = fmt.Fprintf(w, "%s: %s\n", l.Text("security.expires"), p.SecurityOverview.Expires)
		}
	}
	if p.IsSecurityPolicy {
		_, _ = fmt.Fprintf(w, "\n%s\n", p.SecurityPolicySource)
	}
	if p.IsSecurityThanks {
		for _, entry := range p.SecurityThanks {
			_, _ = fmt.Fprintf(w, "\n%s — %s — %s\n", entry.Credit, entry.Date, entry.Severity)
		}
	}
	if p.IsSecurityReport {
		_, _ = fmt.Fprintf(w, "\n%s: %s\n%s: %s\n%s: %s\n", l.Text("security.report.tracking_id"), p.SecurityReport.TrackingID, l.Text("security.report.status.label"), p.SecurityReportStatusLabel, l.Text("security.report.severity.label"), p.SecurityReportSeverityLabel)
		if p.SecurityReport.ResearcherComment != "" {
			_, _ = fmt.Fprintf(w, "%s: %s\n", l.Text("security.report.comment"), p.SecurityReport.ResearcherComment)
		}
		if p.SecurityReport.DisclosureDate != "" {
			_, _ = fmt.Fprintf(w, "%s: %s\n", l.Text("security.report.disclosure_date"), p.SecurityReportDisclosureDate)
		}
		if p.SecurityReport.CVEID != "" {
			_, _ = fmt.Fprintf(w, "%s: %s\n", l.Text("security.report.cve_id"), p.SecurityReport.CVEID)
		}
	}
}

func (h *Handler) serveAPIWithCache(w http.ResponseWriter, r *http.Request, forceText bool) {
	if !cacheableAPIRequest(r) {
		h.serveAPI(w, r, forceText)
		return
	}
	_, language := requestLocale(r, h.options.DefaultLanguage)
	format := api.Negotiate(r, false)
	if forceText {
		format = api.FormatText
	}
	query := r.URL.Query().Encode()
	material := strings.Join([]string{r.Method, r.URL.Path, query, string(format), language}, "\n")
	digest := sha256.Sum256([]byte(material))
	key := "v1:api:response:" + hex.EncodeToString(digest[:])
	if h.options.APICache != nil {
		if encoded, err := h.options.APICache.Get(r.Context(), key); err == nil {
			var cached cachedAPIResponse
			if json.Unmarshal(encoded, &cached) == nil && cached.Status == http.StatusOK {
				copyResponseHeaders(w.Header(), cached.Headers)
				w.Header().Set("Cache-Control", "public, max-age=30")
				w.WriteHeader(cached.Status)
				if r.Method != http.MethodHead {
					_, _ = w.Write(cached.Body)
				}
				return
			}
		}
	}
	recorder := &apiResponseRecorder{header: make(http.Header)}
	h.serveAPI(recorder, r, forceText)
	if recorder.status == 0 {
		recorder.status = http.StatusOK
	}
	if recorder.status == http.StatusOK && len(recorder.header.Values("Set-Cookie")) == 0 && !responseHasPrivateCachePolicy(recorder.header) {
		recorder.header.Set("Cache-Control", "public, max-age=30")
		if h.options.APICache != nil {
			encoded, err := json.Marshal(cachedAPIResponse{Status: recorder.status, Headers: recorder.header.Clone(), Body: recorder.body})
			if err == nil {
				_ = h.options.APICache.Set(r.Context(), key, encoded, 30*time.Second)
			}
		}
	}
	copyResponseHeaders(w.Header(), recorder.header)
	w.WriteHeader(recorder.status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(recorder.body)
	}
}

func cacheableAPIRequest(request *http.Request) bool {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		return false
	}
	if request.Header.Get("Authorization") != "" || len(request.Cookies()) != 0 {
		return false
	}
	slug := strings.TrimPrefix(request.URL.Path, "/api/v1/server/")
	return slug == "about" || slug == "terms"
}

func responseHasPrivateCachePolicy(header http.Header) bool {
	policy := strings.ToLower(header.Get("Cache-Control"))
	return strings.Contains(policy, "no-store") || strings.Contains(policy, "private")
}

func copyResponseHeaders(destination, source http.Header) {
	for name, values := range source {
		destination[name] = append([]string(nil), values...)
	}
}

type cachedAPIResponse struct {
	Status  int
	Headers http.Header
	Body    []byte
}

type apiResponseRecorder struct {
	header http.Header
	status int
	body   []byte
}

func (recorder *apiResponseRecorder) Header() http.Header { return recorder.header }

func (recorder *apiResponseRecorder) WriteHeader(status int) {
	if recorder.status == 0 {
		recorder.status = status
	}
}

func (recorder *apiResponseRecorder) Write(body []byte) (int, error) {
	if recorder.status == 0 {
		recorder.status = http.StatusOK
	}
	recorder.body = append(recorder.body, body...)
	return len(body), nil
}

func (h *Handler) serveAPI(w http.ResponseWriter, r *http.Request, forceText bool) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.writeAPIError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "errors.method_not_allowed", forceText)
		return
	}
	slug := strings.TrimPrefix(r.URL.Path, "/api/v1/server/")
	textMode := forceText || api.Negotiate(r, false) == api.FormatText
	l, lang := requestLocale(r, h.options.DefaultLanguage)
	if strings.HasPrefix(slug, "security/report/") {
		h.writeAPIError(w, r, http.StatusNotFound, "NOT_FOUND", "errors.not_found", textMode)
		return
	}
	if slug == "healthz" {
		health := h.options.Health
		if h.options.HealthFor != nil {
			health = h.options.HealthFor(r, lang)
		}
		if textMode {
			h.writeHealthText(w, r, health, l)
		} else {
			w.Header().Set("Content-Language", lang)
			status := http.StatusOK
			if h.options.HealthStatusCodeFor != nil {
				status = h.options.HealthStatusCodeFor()
			}
			payload := any(health)
			if h.options.HealthJSONFor != nil {
				payload = h.options.HealthJSONFor()
			}
			if r.Method != http.MethodHead {
				_ = api.WriteJSON(w, status, payload)
			} else {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(status)
			}
		}
		return
	}
	p, ok := h.pageFor(slug)
	if !ok || slug == "home" || slug == "preferences" {
		h.writeAPIError(w, r, http.StatusNotFound, "NOT_FOUND", "errors.not_found", textMode)
		return
	}
	p.Language, p.Title = lang, localizedTitle(l, slug, h.options.ProjectName)
	p.Version, p.BuildCommit = h.options.Version, h.options.BuildCommit
	p.BuildStamp = localizedBuildStamp(r, l, h.options.BuildTime)
	if p.IsAbout {
		if content, err := license.Read(); err == nil {
			p.LicenseContent = string(content)
		}
	}
	if c, found := h.pageContentFor(r, slug, lang); found {
		if c.Title != "" {
			p.Title = c.Title
		}
		p.ContentSource, p.ContentFormat, p.HasContent = c.Content, c.Format, c.Content != ""
	}
	if slug == "about" && p.ContentSource == "" {
		p.ContentSource = defaultAboutContent(h.options, p, l)
		p.ContentFormat = "markdown"
		p.HasContent = true
	}
	p.MCPURL, p.MCPAliases, p.MCPTools = h.options.MCPURL, h.options.MCPAliases, h.options.MCPTools
	if h.options.MCPFor != nil && p.IsMCP {
		data := h.options.MCPFor(r, lang)
		p.MCPURL, p.MCPAliases, p.MCPTools = data.URL, data.Aliases, data.Tools
		p.MCPProject = template.HTML(projectHelp(l, data.Project, data.Tools))
	} else {
		p.MCPProject = template.HTML(projectHelp(l, h.options.MCPProject, h.options.MCPTools))
	}
	p.ContactFields, p.Captcha = h.options.ContactFields, h.options.ContactCaptcha
	p.ContactEnabled = h.options.ContactEnabled
	if p.IsContact && h.options.ContactPageFor != nil {
		data := h.options.ContactPageFor(r, lang, r.URL.Query().Get("type"))
		p.Contact = data
		p.ContactEnabled = data.Enabled
		p.ContactFields, p.Captcha = data.Fields, data.Captcha
	}
	if p.IsPrivacy {
		p.Privacy = h.privacyPageData(r, lang, l)
	}
	if p.IsSecurity {
		p.SecurityOverview = h.securityOverviewFor(r, lang)
	}
	if p.IsSecurityPolicy {
		p.SecurityPolicySource = strings.ReplaceAll(l.Text("security.policy.default"), "{app_name}", h.options.ProjectName)
		if h.options.SecurityDefaultPolicyFor != nil {
			if generated := h.options.SecurityDefaultPolicyFor(r, lang); generated != "" {
				p.SecurityPolicySource = generated
			}
		}
		if h.options.SecurityPolicyFor != nil {
			if configured := h.options.SecurityPolicyFor(r, lang); configured != "" {
				p.SecurityPolicySource = configured
			}
		}
		p.SecurityPolicy = markdownHTML(p.SecurityPolicySource)
	}
	if p.IsSecurityThanks && h.options.SecurityThanksFor != nil {
		p.SecurityThanks = normalizeSecurityThanks(h.options.SecurityThanksFor(r, lang))
	}
	if p.IsContact && !p.ContactEnabled {
		h.writeAPIError(w, r, http.StatusNotFound, "NOT_FOUND", "errors.not_found", textMode)
		return
	}
	if textMode {
		h.writePageAPIText(w, r, p, slug, l)
	} else {
		h.writePageJSON(w, r, p, slug, l)
	}
}

func (h *Handler) serveAsset(w http.ResponseWriter, r *http.Request, name, contentType, cache string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	b, e := webstatic.Files.ReadFile(name)
	if e != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", cache)
	if r.Method != http.MethodHead {
		_, _ = w.Write(b)
	}
}
func staticContentType(name string) string {
	switch path.Ext(name) {
	case ".css":
		return "text/css; charset=utf-8"
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	default:
		return "application/octet-stream"
	}
}
func (h *Handler) serveManifest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	icons := []map[string]string{{"src": "/static/icons/icon-192.svg", "sizes": "192x192", "type": "image/svg+xml", "purpose": "any"}, {"src": "/static/icons/icon-512.svg", "sizes": "512x512", "type": "image/svg+xml", "purpose": "any"}, {"src": "/static/icons/icon-192.svg", "sizes": "192x192", "type": "image/svg+xml", "purpose": "maskable"}, {"src": "/static/icons/icon-512.svg", "sizes": "512x512", "type": "image/svg+xml", "purpose": "maskable"}}
	manifest := map[string]any{"id": "/", "name": h.options.ProjectName, "short_name": h.options.ProjectName, "start_url": "/", "scope": "/", "display": "standalone", "icons": icons}
	if h.options.ThemeColor != "" {
		manifest["theme_color"] = h.options.ThemeColor
	}
	w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
	if r.Method != http.MethodHead {
		_ = json.NewEncoder(w).Encode(manifest)
	}
}
func (h *Handler) serveOffline(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		h.renderError(w, r, http.StatusMethodNotAllowed, "errors.method_not_allowed")
		return
	}
	l, lang := requestLocale(r, h.options.DefaultLanguage)
	p := Page{Title: l.Text("pwa.offline.title"), Lead: l.Text("pwa.offline.message"), Theme: requestedTheme(r), Language: lang, LanguageName: l.Meta.NativeName, LanguageChoice: languagePreference(r), Direction: l.Meta.Direction, ProjectName: h.options.ProjectName, Version: h.options.Version, IsError: true, Text: l.Text, CSRFToken: h.csrfToken(w, r), OfflineRetryPath: safeReturnTo(r.URL.Query().Get("return_to")), AssetStamp: h.options.AssetStamp, ThemeColor: h.options.ThemeColor, RepositoryURL: h.options.RepositoryURL, OfficialSite: h.options.OfficialSite, DocsURL: h.options.DocsURL}
	p.ThemeLabel = i18n.TranslateFormat(l, "theme.current", map[string]string{"theme": l.Text("theme." + p.Theme)})
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Language", lang)
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodHead {
		_ = h.template.ExecuteTemplate(w, "public.tmpl", p)
	}
}

func (h *Handler) serveServiceWorker(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	data, e := webstatic.Files.ReadFile("js/sw.js")
	if e != nil {
		http.NotFound(w, r)
		return
	}
	stamp := h.options.AssetStamp
	if stamp == "" {
		stamp = h.options.Version
	}
	body := strings.ReplaceAll(string(data), "__ASSET_STAMP__", stamp)
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Service-Worker-Allowed", "/")
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(body))
	}
}

func offlineVariant(theme, language string, state consentState) string {
	pref, analytics := "p0", "a0"
	if state.Preferences {
		pref = "p1"
	}
	if state.Analytics {
		analytics = "a1"
	}
	return theme + "." + language + ".e1" + pref + analytics
}

var markdownHeading = regexp.MustCompile(`^#{1,6} +(.+)$`)
var markdownBullet = regexp.MustCompile(`^[-*] +(.+)$`)
var markdownLink = regexp.MustCompile(`\[([^\]]+)\]\(([^)\s]+)\)`)
var markdownStrong = regexp.MustCompile(`\*\*(.+?)\*\*`)
var markdownEmphasis = regexp.MustCompile(`\*(.+?)\*`)

func markdownHTML(source string) template.HTML {
	var output strings.Builder
	lines := strings.Split(strings.ReplaceAll(source, "\r\n", "\n"), "\n")
	paragraph := []string{}
	listOpen, codeOpen := false, false
	flush := func() {
		if len(paragraph) == 0 {
			return
		}
		output.WriteString("<p>")
		output.WriteString(renderInlineMarkdown(strings.Join(paragraph, " ")))
		output.WriteString("</p>")
		paragraph = paragraph[:0]
	}
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			flush()
			if listOpen {
				output.WriteString("</ul>")
				listOpen = false
			}
			if codeOpen {
				output.WriteString("</code></pre>")
			} else {
				output.WriteString("<pre class=\"code-block\"><code>")
			}
			codeOpen = !codeOpen
			continue
		}
		if codeOpen {
			output.WriteString(html.EscapeString(line))
			output.WriteByte('\n')
			continue
		}
		if strings.TrimSpace(line) == "" {
			flush()
			if listOpen {
				output.WriteString("</ul>")
				listOpen = false
			}
			continue
		}
		if match := markdownHeading.FindStringSubmatch(line); match != nil {
			flush()
			if listOpen {
				output.WriteString("</ul>")
				listOpen = false
			}
			level := len(strings.SplitN(line, " ", 2)[0])
			if level > 3 {
				level = 3
			}
			fmt.Fprintf(&output, "<h%d>%s</h%d>", level, renderInlineMarkdown(match[1]), level)
			continue
		}
		if match := markdownBullet.FindStringSubmatch(line); match != nil {
			flush()
			if !listOpen {
				output.WriteString("<ul>")
				listOpen = true
			}
			output.WriteString("<li>")
			output.WriteString(renderInlineMarkdown(match[1]))
			output.WriteString("</li>")
			continue
		}
		if listOpen {
			output.WriteString("</ul>")
			listOpen = false
		}
		paragraph = append(paragraph, line)
	}
	flush()
	if listOpen {
		output.WriteString("</ul>")
	}
	if codeOpen {
		output.WriteString("</code></pre>")
	}
	return template.HTML(output.String())
}

func renderInlineMarkdown(raw string) string {
	var output strings.Builder
	last := 0
	for _, match := range markdownLink.FindAllStringSubmatchIndex(raw, -1) {
		output.WriteString(renderInlineText(raw[last:match[0]]))
		label, href := raw[match[2]:match[3]], raw[match[4]:match[5]]
		if safeMarkdownHref(href) {
			fmt.Fprintf(&output, "<a href=\"%s\">%s</a>", html.EscapeString(href), renderInlineText(label))
		} else {
			output.WriteString(renderInlineText(label))
		}
		last = match[1]
	}
	output.WriteString(renderInlineText(raw[last:]))
	return output.String()
}

func renderInlineText(raw string) string {
	result := html.EscapeString(raw)
	for strings.Contains(result, "`") {
		start := strings.IndexByte(result, '`')
		relativeEnd := strings.IndexByte(result[start+1:], '`')
		if relativeEnd < 0 {
			break
		}
		end := start + 1 + relativeEnd
		result = result[:start] + "<code>" + result[start+1:end] + "</code>" + result[end+1:]
	}
	result = markdownStrong.ReplaceAllString(result, "<strong>$1</strong>")
	result = markdownEmphasis.ReplaceAllString(result, "<em>$1</em>")
	return result
}

func safeMarkdownHref(href string) bool {
	parsed, err := url.Parse(href)
	if err != nil || parsed.User != nil {
		return false
	}
	if parsed.IsAbs() {
		return (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != ""
	}
	return parsed.Scheme == "" && !strings.HasPrefix(href, "//")
}

func (h *Handler) writeAPIError(w http.ResponseWriter, r *http.Request, status int, code, key string, textMode bool) {
	l, lang := requestLocale(r, h.options.DefaultLanguage)
	w.Header().Set("Content-Language", lang)
	w.Header().Add("Vary", "Accept, User-Agent, Accept-Language")
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		return
	}
	_ = api.WriteError(w, status, code, l.Text(key), nil)
}

func (h *Handler) writeHealthText(w http.ResponseWriter, r *http.Request, health HealthPageData, locale i18n.Locale) {
	w.Header().Set("Content-Language", locale.Meta.Code)
	w.Header().Add("Vary", "Accept, User-Agent, Accept-Language")
	var output strings.Builder
	machine := strings.HasPrefix(r.URL.Path, "/api/")
	fmt.Fprintf(&output, "project.name: %s\n", health.Project)
	fmt.Fprintf(&output, "project.tagline: %s\n", health.Tagline)
	fmt.Fprintf(&output, "project.description: %s\n", health.Description)
	status := locale.Text("health.status." + health.Status)
	if machine {
		status = health.Status
	}
	fmt.Fprintf(&output, "status: %s\n", status)
	if health.PendingRestart {
		fmt.Fprintf(&output, "pending_restart: %t\n", health.PendingRestart)
	}
	for _, reason := range health.RestartReason {
		fmt.Fprintf(&output, "restart_reason: %s\n", reason)
	}
	for _, reason := range health.DegradedReasons {
		value := reason
		if !machine {
			value = locale.Text("health.reason." + reason)
		}
		fmt.Fprintf(&output, "degraded_reason: %s\n", value)
	}
	if health.Maintenance != nil {
		reason := health.Maintenance.Reason
		if !machine {
			reason = locale.Text("health.reason." + reason)
		}
		since := health.Maintenance.Since
		if !machine {
			if parsed, err := time.Parse(time.RFC3339, since); err == nil {
				since = i18n.FormatTime(r, parsed, locale.Meta.Code)
			}
		}
		fmt.Fprintf(&output, "maintenance.reason: %s\nmaintenance.message: %s\nmaintenance.since: %s\n", reason, health.Maintenance.Message, since)
		if machine {
			fmt.Fprintf(&output, "maintenance.self_healing.enabled: %t\nmaintenance.self_healing.exhausted: %t\n", health.Maintenance.SelfHealing.Enabled, health.Maintenance.SelfHealing.Exhausted)
		} else {
			enabled, exhausted := locale.Text("health.disabled"), locale.Text("health.no")
			if health.Maintenance.SelfHealing.Enabled {
				enabled = locale.Text("health.enabled")
			}
			if health.Maintenance.SelfHealing.Exhausted {
				exhausted = locale.Text("health.yes")
			}
			fmt.Fprintf(&output, "maintenance.self_healing.enabled: %s\nmaintenance.self_healing.exhausted: %s\n", enabled, exhausted)
		}
		attempts := strconv.Itoa(health.Maintenance.SelfHealing.Attempts)
		if !machine {
			attempts = i18n.FormatNumber(float64(health.Maintenance.SelfHealing.Attempts), locale.Meta.Code)
		}
		fmt.Fprintf(&output, "maintenance.self_healing.attempts: %s\n", attempts)
		lastAttempt, nextAttempt := "null", "null"
		if health.Maintenance.SelfHealing.LastAttempt != nil {
			lastAttempt = *health.Maintenance.SelfHealing.LastAttempt
		}
		if health.Maintenance.SelfHealing.NextAttempt != nil {
			nextAttempt = *health.Maintenance.SelfHealing.NextAttempt
		}
		if !machine {
			if parsed, err := time.Parse(time.RFC3339, lastAttempt); err == nil {
				lastAttempt = i18n.FormatTime(r, parsed, locale.Meta.Code)
			}
			if parsed, err := time.Parse(time.RFC3339, nextAttempt); err == nil {
				nextAttempt = i18n.FormatTime(r, parsed, locale.Meta.Code)
			}
		}
		fmt.Fprintf(&output, "maintenance.self_healing.last_attempt: %s\nmaintenance.self_healing.next_attempt: %s\n", lastAttempt, nextAttempt)
	}
	buildDate := health.BuildDate
	if !machine {
		if parsed, err := time.Parse(time.RFC3339, buildDate); err == nil {
			buildDate = i18n.FormatTime(r, parsed, locale.Meta.Code)
		} else {
			buildDate = locale.Text("footer.build_unavailable")
		}
	}
	fmt.Fprintf(&output, "version: %s\ngo_version: %s\nbuild.commit: %s\nbuild.date: %s\n", health.Version, health.GoVersion, health.BuildCommit, buildDate)
	if machine {
		fmt.Fprintf(&output, "uptime: %s\nmode: %s\ntimestamp: %s\n", health.UptimeText, health.Mode, health.Timestamp.UTC().Format(time.RFC3339))
	} else {
		fmt.Fprintf(&output, "uptime: %s\nmode: %s\ntimestamp: %s\n", i18n.FormatDuration(health.Uptime, locale.Meta.Code), health.Mode, i18n.FormatTime(r, health.Timestamp, locale.Meta.Code))
	}
	for _, feature := range health.Features {
		if machine {
			key := "features." + feature.Key
			if feature.Key == "cache_fallback" {
				key = "features.cache.fallback"
			}
			value := feature.Value
			if feature.Key == "cache_fallback" {
				value = strconv.FormatBool(health.CacheFallback)
			}
			fmt.Fprintf(&output, "%s: %s\n", key, value)
		} else {
			fmt.Fprintf(&output, "%s: %s\n", locale.Text("health.feature."+feature.Key), locale.Text("health.feature_value."+feature.Value))
		}
	}
	for _, check := range health.Checks {
		value := check.Status
		if !machine {
			value = locale.Text("health.status." + check.Status)
		}
		fmt.Fprintf(&output, "check.%s: %s\n", check.Key, value)
	}
	if machine {
		fmt.Fprintf(&output, "stats.requests_total: %d\nstats.requests_24h: %d\nstats.active_connections: %d\n", health.RequestsTotal, health.Requests24h, health.ActiveConnections)
	} else {
		for _, statistic := range health.Statistics {
			fmt.Fprintf(&output, "stats.%s: %s\n", statistic.Key, statistic.Value)
		}
	}
	httpStatus := http.StatusOK
	if h.options.HealthStatusCodeFor != nil {
		httpStatus = h.options.HealthStatusCodeFor()
	}
	if r.Method != http.MethodHead {
		_ = api.WriteText(w, httpStatus, strings.TrimSuffix(output.String(), "\n"))
	} else {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(httpStatus)
	}
}

func (h *Handler) writePageAPIText(w http.ResponseWriter, r *http.Request, page Page, slug string, locale i18n.Locale) {
	w.Header().Set("Content-Language", page.Language)
	w.Header().Add("Vary", "Accept, User-Agent, Accept-Language")
	var output strings.Builder
	fmt.Fprintf(&output, "OK: %s\n", locale.Text("api.retrieved"))
	fmt.Fprintf(&output, "title: %s\n", page.Title)
	if page.IsAbout {
		fmt.Fprintf(&output, "%s: %s\n%s: %s\n%s: %s\nlicenses:\n%s\n", locale.Text("about.version"), page.Version, locale.Text("about.commit"), page.BuildCommit, locale.Text("about.build_date"), page.BuildStamp, page.LicenseContent)
	}
	if page.Lead != "" {
		fmt.Fprintf(&output, "lead: %s\n", page.Lead)
	}
	for _, item := range page.Items {
		fmt.Fprintf(&output, "- %s\n", locale.Text(strings.TrimPrefix(item, "@")))
	}
	if page.ContentSource != "" {
		fmt.Fprintf(&output, "content: %s\n", page.ContentSource)
	}
	if page.IsContact {
		fmt.Fprintf(&output, "enabled: %t\n", page.ContactEnabled)
	}
	if page.IsMCP {
		fmt.Fprintf(&output, "enabled: %t\nurl: %s\n", page.MCPURL != "", page.MCPURL)
		for _, alias := range page.MCPAliases {
			fmt.Fprintf(&output, "alias: %s\n", alias)
		}
		for _, tool := range page.MCPTools {
			fmt.Fprintf(&output, "tool: %s — %s\n", tool.Name, tool.Summary)
		}
	}
	if page.IsHealth {
		fmt.Fprintf(&output, "status: %s\n", page.Health.Status)
	}
	if page.IsPrivacy {
		fmt.Fprintf(&output, "collection: %s\nusage: %s\nsecurity: %s\nretention: %s\n", page.Privacy.Collection, page.Privacy.Usage, page.Privacy.Security, page.Privacy.Retention)
	}
	if r.Method != http.MethodHead {
		_ = api.WriteText(w, http.StatusOK, strings.TrimSuffix(output.String(), "\n"))
	} else {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
}

func defaultAboutContent(options Options, page Page, locale i18n.Locale) string {
	var content strings.Builder
	fmt.Fprintf(&content, "# %s\n\n%s\n\n## %s\n", options.ProjectName, locale.Text("about.description"), locale.Text("section.capabilities"))
	for _, item := range page.Items {
		fmt.Fprintf(&content, "- %s\n", locale.Text(strings.TrimPrefix(item, "@")))
	}
	fmt.Fprintf(&content, "\n## %s\n\n%s\n", locale.Text("about.version"), options.Version)
	if options.RepositoryURL != "" {
		fmt.Fprintf(&content, "\n- [%s](%s)\n", locale.Text("about.repository"), options.RepositoryURL)
	}
	if options.DocsURL != "" {
		fmt.Fprintf(&content, "- [%s](%s)\n", locale.Text("footer.docs"), options.DocsURL)
	}
	return strings.TrimSpace(content.String())
}
