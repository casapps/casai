package contact

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/mail"
	"net/netip"
	"net/smtp"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/casapps/casai/src/common/i18n"
	"github.com/casapps/casai/src/server/api"
	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/geoip"
	"github.com/casapps/casai/src/server/security"
	"github.com/casapps/casai/src/server/web"
	"golang.org/x/text/language"
)

const (
	formMinimumAge   = 3 * time.Second
	formMaximumAge   = 12 * time.Hour
	reviewMinimumAge = 2 * time.Second
	reviewMaximumAge = 15 * time.Minute
	captchaLifetime  = 10 * time.Minute
)

var contactEmailPattern = regexp.MustCompile(`(?i)[A-Z0-9._%+-]+@[A-Z0-9.-]+\.[A-Z]{2,}`)
var contactLinkPattern = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^\s<>]+|www\.[^\s<>]+|\b(?:[a-z0-9-]+\.)+[a-z]{2,}(?:/[^\s<>]*)?)`)
var contactTemplateVariablePattern = regexp.MustCompile(`\{([a-z][a-z0-9_]*)\}`)
var securityTrackingIDPattern = regexp.MustCompile(`^sec_[a-f0-9]{16}$`)
var securityCVEIDPattern = regexp.MustCompile(`^CVE-[0-9]{4}-[0-9]{4,}$`)
var errInvalidResearcherKey = errors.New("researcher public key is invalid")
var blockedResearcherKeyPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("::1/128"), netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"), netip.MustParsePrefix("2001:db8::/32"),
}

// Options configures the public report form and its delivery path.
type Options struct {
	Enabled                         bool
	EnabledFor                      func() bool
	CurrentValues                   func() map[string]any
	SMTPRuntime                     *SMTPRuntime
	SuccessMessage                  string
	CaptchaProvider                 string
	CaptchaSiteKey                  string
	CaptchaSecret                   string
	TemplateDirectory               string
	InstallationSecret              []byte
	PreviousInstallationSecret      []byte
	PreviousInstallationSecretUntil time.Time
	EncryptionKey                   []byte
	EncryptSecurityReport           func(context.Context, []byte, string) ([]byte, string, error)
	LogBlocked                      func(string, string)
	LogWarning                      func(string)
	Values                          map[string]any
	Store                           *database.Store
	ResolveHost                     func(*http.Request) string
	AllowedHosts                    func() []string
	BuildURL                        func(*http.Request, string) (string, bool)
	RouteExists                     func(*http.Request, string) bool
	LogSecurityReport               func(string, bool, string, string)
	LogSecurityReportUpdate         func(string, string, string)
	LogInvalidSecurityID            func(string, string, string)
	AppVersion                      string
	CommitHash                      string
	Send                            func(context.Context, string, string, string, string, string) error
}

// Service implements the HTML and JSON contact form endpoints.
type Service struct {
	options         Options
	tokens          *security.ContactTokens
	mu              sync.Mutex
	pending         map[string]pendingForm
	acceptedByIP    map[string][]time.Time
	acceptedByEmail map[string][]time.Time
	acceptedGlobal  []time.Time
	strikes         map[string][]time.Time
	banned          map[string]time.Time
	duplicates      map[string]time.Time
	blocked         map[string]uint64
}

type pendingForm struct {
	values     map[string]string
	flag       string
	errorField string
	csrfDigest string
	expires    time.Time
}

// SecurityReportUpdate contains only fields an operator may change.
type SecurityReportUpdate struct {
	Status         *string
	Severity       *string
	ResearcherNote *string
	DisclosureDate *string
	CVEID          *string
}

// SecurityReportUpdateResult describes the persisted transition without report content.
type SecurityReportUpdateResult struct {
	TrackingID string
	OldStatus  string
	Status     string
	CVEID      string
	Changed    bool
}

type apiField struct {
	Name          string               `json:"name"`
	Type          string               `json:"type"`
	Required      bool                 `json:"required"`
	MaxLength     *int                 `json:"max_length"`
	RequiredWhen  *requiredCondition   `json:"required_when"`
	MaxLengthWhen []maxLengthCondition `json:"max_length_when"`
	Options       []string             `json:"options,omitempty"`
	Value         string               `json:"value,omitempty"`
}

type requiredCondition struct {
	Field  string   `json:"field"`
	Equals string   `json:"equals,omitempty"`
	In     []string `json:"in,omitempty"`
}
type maxLengthCondition struct {
	Prefix    string `json:"prefix"`
	MaxLength int    `json:"max_length"`
}

func intPointer(value int) *int { return &value }

// New creates a contact service after the application startup schema is ready.
func New(ctx context.Context, options Options) (*Service, error) {
	if options.Store == nil {
		return nil, errors.New("contact database is unavailable")
	}
	if len(options.InstallationSecret) == 0 {
		return nil, errors.New("contact installation secret is unavailable")
	}
	if len(options.EncryptionKey) != 32 {
		return nil, errors.New("security report encryption key is unavailable")
	}
	tokens, err := security.NewContactTokens(options.InstallationSecret, nil)
	if err != nil {
		return nil, err
	}
	service := &Service{options: options, tokens: tokens, pending: make(map[string]pendingForm), acceptedByIP: make(map[string][]time.Time), acceptedByEmail: make(map[string][]time.Time), strikes: make(map[string][]time.Time), banned: make(map[string]time.Time), duplicates: make(map[string]time.Time), blocked: make(map[string]uint64)}
	service.warnMissingCaptchaKeys()
	return service, nil
}

// PageFor builds a fresh, non-cacheable contact page model.
func (service *Service) PageFor(request *http.Request, languageCode string, requestedType string) web.ContactPageData {
	locale, localeErr := i18n.Load(languageCode)
	if localeErr != nil {
		locale, _ = i18n.Load("en")
	}
	page := web.ContactPageData{Enabled: service.enabled(), SecurityURL: "/server/security", AbuseEmail: service.publicAbuseEmail(service.host(request)), Values: map[string]string{}}
	if !page.Enabled {
		return page
	}
	page.Types = []web.ContactType{{Code: "abuse", LabelKey: "contact.type.abuse"}, {Code: "dmca", LabelKey: "contact.type.dmca"}, {Code: "privacy", LabelKey: "contact.type.privacy"}}
	if errorToken := request.URL.Query().Get("error_token"); errorToken != "" {
		if pending, ok := service.takeError(errorToken, request); ok {
			page.Values = pending.values
			page.Type = pending.values["type"]
			page.SecurityMode = page.Type == "security" && service.validSecurityID(pending.values["security_id"])
			page.FormToken = pending.values["form_token"]
			page.Errors = map[string]string{pending.errorField: "Your message could not be sent. Please review the form and try again."}
			page.Captcha = service.newCaptcha(request.Context())
			if page.SecurityMode {
				page.Title = locale.Text("security.report.form.title")
				page.Fields = securityFields(pending.values["security_id"], page.Values)
			} else if validType(page.Type) {
				page.Title = locale.Text("contact.type." + page.Type)
				page.Fields = fieldsFor(page.Type, service.host(request))
			} else {
				page.Type = ""
			}
			if page.Type != "" {
				return page
			}
		}
	}
	if securityID := request.URL.Query().Get("security_id"); securityID != "" {
		if _, valid := security.ValidateSecurityID(service.options.InstallationSecret, securityID, time.Now()); valid {
			page.SecurityMode, page.Type = true, "security"
			page.Title = locale.Text("security.report.form.title")
			page.FormToken, _ = service.tokens.IssueForm()
			page.Values = service.securityContext(request)
			page.Values["security_id"], page.Values["form_token"] = securityID, page.FormToken
			page.Captcha = service.newCaptcha(request.Context())
			page.Fields = securityFields(securityID, page.Values)
			if field := request.URL.Query().Get("error"); field != "" {
				page.Errors = map[string]string{field: "Your message could not be sent. Please review the form and try again."}
			}
			return page
		}
		service.logInvalidSecurityID(request, securityID)
	}
	if request.URL.Query().Get("sent") == "security" {
		page.SecurityMode, page.Success = true, true
		trackingID := request.URL.Query().Get("tracking_id")
		if securityTrackingIDPattern.MatchString(trackingID) {
			page.Title = locale.Text("security.report.form.title")
			page.SuccessMessage = i18n.TranslateFormat(locale, "security.report.received", map[string]string{"tracking_id": trackingID})
			if request.URL.Query().Get("ack") == "1" {
				page.SuccessMessage += " " + locale.Text("security.report.ack_sent")
			}
		}
		return page
	}
	if request.URL.Query().Get("sent") == "1" {
		page.Success = true
		page.SuccessMessage = service.options.SuccessMessage
		return page
	}
	if request.URL.Query().Get("error") != "" {
		page.Errors = map[string]string{request.URL.Query().Get("error"): "Your message could not be sent. Please review the form and try again."}
	}
	if reviewToken := request.URL.Query().Get("review"); reviewToken != "" {
		if pending, ok := service.getPending(reviewToken); ok {
			page.Type = pending.values["type"]
			page.SecurityMode = page.Type == "security"
			page.Review, page.ReviewToken = true, reviewToken
			page.Values = pending.values
			page.FormToken = pending.values["form_token"]
			page.ConfirmAfterSeconds = int(reviewMinimumAge.Seconds())
			if pending.errorField != "" {
				page.Errors = map[string]string{pending.errorField: "Please read the details and confirm."}
			}
			if page.SecurityMode {
				page.ConfirmFields = securityFields(pending.values["security_id"], pending.values)
			} else {
				page.ConfirmFields = fieldsFor(page.Type, service.host(request))
			}
			return page
		}
	}
	if editToken := request.URL.Query().Get("edit"); editToken != "" {
		if pending, ok := service.getPending(editToken); ok {
			requestedType = pending.values["type"]
			page.Values = pending.values
		}
	}
	if requestedType == "security" && page.Values["security_id"] != "" && service.validSecurityID(page.Values["security_id"]) {
		page.SecurityMode, page.Type, page.Title = true, "security", locale.Text("security.report.form.title")
		page.FormToken, _ = service.tokens.IssueForm()
		page.Values["form_token"] = page.FormToken
		page.Captcha = service.newCaptcha(request.Context())
		page.Fields = securityFields(page.Values["security_id"], page.Values)
		return page
	}
	if requestedType != "abuse" && requestedType != "dmca" && requestedType != "privacy" {
		return page
	}
	page.Type = requestedType
	page.Title = locale.Text("contact.type." + requestedType)
	page.FormToken, _ = service.tokens.IssueForm()
	if page.Values == nil {
		page.Values = map[string]string{}
	}
	page.Values["form_token"] = page.FormToken
	page.Captcha = service.newCaptcha(request.Context())
	page.Fields = fieldsFor(requestedType, service.host(request))
	return page
}

// Submit handles a browser form post. The caller enforces the CSRF cookie.
func (service *Service) Submit(writer http.ResponseWriter, request *http.Request) {
	if !service.enabled() {
		http.NotFound(writer, request)
		return
	}
	request.Body = http.MaxBytesReader(writer, request.Body, 256<<10)
	if err := request.ParseForm(); err != nil {
		service.logBlocked(request, "shape")
		service.htmlError(writer, request, http.StatusBadRequest, "shape")
		return
	}
	if !sameOrigin(request) {
		service.strike(request)
		service.logBlocked(request, "origin")
		service.htmlError(writer, request, http.StatusUnprocessableEntity, "origin")
		return
	}
	values := formValues(request.PostForm)
	typeName := values["type"]
	if values["security_id"] != "" && !service.validSecurityID(values["security_id"]) {
		service.logInvalidSecurityID(request, values["security_id"])
	}
	if typeName == "" && service.validSecurityID(values["security_id"]) {
		typeName = "security"
		values["type"] = typeName
	}
	step := values["step"]
	if step == "" {
		step = "submit"
	}
	flag := ""
	if values["website"] != "" {
		flag = "d"
	}
	securityMode := typeName == "security" && service.validSecurityID(values["security_id"])
	if (typeName == "security" && !securityMode) || (!validType(typeName) && !securityMode) || !validFields(typeName, values) {
		service.logBlocked(request, "shape")
		service.htmlError(writer, request, http.StatusUnprocessableEntity, invalidField(typeName, values))
		return
	}
	if !securityMode && !service.validContent(request, typeName, values, service.host(request)) {
		service.strike(request)
		field := service.contentFailureField(request, typeName, values, service.host(request))
		service.logBlocked(request, field)
		service.htmlError(writer, request, http.StatusUnprocessableEntity, field)
		return
	}
	if retry, reason := service.rateCheck(request, values["email"], false); retry > 0 {
		service.logBlocked(request, reason)
		writer.Header().Set("Retry-After", strconv.Itoa(retry))
		http.Error(writer, "Too many requests", http.StatusTooManyRequests)
		return
	}
	fields := normalizedFields(values)
	if step == "edit" {
		pending, exists := service.getPending(values["review_token"])
		if !exists || service.tokens.VerifyReview(values["review_token"], fields, pending.flag, 0, reviewMaximumAge) != nil {
			service.strike(request)
			service.logBlocked(request, "replay")
			service.htmlError(writer, request, http.StatusUnprocessableEntity, "review")
			return
		}
		flag = pending.flag
		if flag == "d" {
			values["website"] = "d"
		}
		freshToken, err := service.tokens.IssueForm()
		if err != nil {
			service.htmlError(writer, request, http.StatusServiceUnavailable, "form_token")
			return
		}
		values["form_token"], values["review_token"] = freshToken, ""
		service.storePending(values, flag)
		http.Redirect(writer, request, "/server/contact?type="+url.QueryEscape(typeName)+"&edit="+url.QueryEscape(values["review_token"]), http.StatusSeeOther)
		return
	}
	if step == "submit" {
		if err := service.tokens.VerifyForm(values["form_token"], formMinimumAge, formMaximumAge); err != nil {
			service.strike(request)
			service.logBlocked(request, "fill_time")
			service.htmlError(writer, request, http.StatusUnprocessableEntity, "form_token")
			return
		}
		if !service.verifyCaptcha(request.Context(), values, geoip.ClientAddress(request).String()) {
			service.strike(request)
			service.logBlocked(request, "captcha")
			service.htmlError(writer, request, http.StatusUnprocessableEntity, "captcha")
			return
		}
		if flag != "" {
			service.strike(request)
			service.logBlocked(request, "honeypot")
		}
		token, err := service.tokens.IssueReview(fields, flag)
		if err != nil {
			service.htmlError(writer, request, http.StatusServiceUnavailable, "review")
			return
		}
		values["review_token"] = token
		service.storePending(values, flag)
		http.Redirect(writer, request, "/server/contact?type="+url.QueryEscape(typeName)+"&review="+url.QueryEscape(token), http.StatusSeeOther)
		return
	}
	if step != "confirm" || values["confirmed"] != "true" || service.tokens.VerifyReview(values["review_token"], fields, flag, reviewMinimumAge, reviewMaximumAge) != nil {
		service.logBlocked(request, "review")
		service.strike(request)
		service.htmlError(writer, request, http.StatusUnprocessableEntity, "review")
		return
	}
	if retry, reason := service.rateCheck(request, values["email"], true); retry > 0 {
		service.logBlocked(request, reason)
		writer.Header().Set("Retry-After", strconv.Itoa(retry))
		http.Error(writer, "Too many requests", http.StatusTooManyRequests)
		return
	}
	if flag == "" && !securityMode {
		if service.isDuplicate(values) {
			service.strike(request)
			http.Redirect(writer, request, "/server/contact?type="+url.QueryEscape(typeName)+"&sent=1", http.StatusSeeOther)
			return
		}
		if err := service.deliver(request.Context(), request, typeName, values); err != nil {
			service.htmlError(writer, request, http.StatusServiceUnavailable, "delivery")
			return
		}
		service.rememberDuplicate(values)
	} else if securityMode {
		trackingID, acknowledged, err := service.storeSecurityReport(request.Context(), request, values)
		if errors.Is(err, errInvalidResearcherKey) {
			service.htmlError(writer, request, http.StatusUnprocessableEntity, "researcher_gpg")
			return
		}
		if err != nil {
			service.htmlError(writer, request, http.StatusServiceUnavailable, "delivery")
			return
		}
		ack := "0"
		if acknowledged {
			ack = "1"
		}
		http.Redirect(writer, request, "/server/contact?sent=security&tracking_id="+url.QueryEscape(trackingID)+"&ack="+ack, http.StatusSeeOther)
		return
	}
	http.Redirect(writer, request, "/server/contact?type="+url.QueryEscape(typeName)+"&sent=1", http.StatusSeeOther)
}

// API serves both the JSON form description and its two-step submission.
func (service *Service) API(writer http.ResponseWriter, request *http.Request) {
	if !service.enabled() {
		_ = api.WriteError(writer, http.StatusNotFound, "NOT_FOUND", "Resource not found", nil)
		return
	}
	if request.Method == http.MethodHead {
		writer.Header().Set("Content-Type", "application/json; charset=utf-8")
		writer.WriteHeader(http.StatusOK)
		return
	}
	if request.Method == http.MethodGet || request.Method == http.MethodHead {
		page := service.PageFor(request, "en", request.URL.Query().Get("type"))
		if page.FormToken == "" {
			page.FormToken, _ = service.tokens.IssueForm()
		}
		if page.Captcha.Provider == "" {
			page.Captcha = service.newCaptcha(request.Context())
		}
		fields := apiFields()
		types := []string{"abuse", "dmca", "privacy"}
		if page.SecurityMode {
			fields = securityAPIFields(page.Values["security_id"], page.Values)
			types = append(types, "security")
		}
		data := map[string]any{"fields": fields, "captcha": captchaJSON(page.Captcha), "form_token": page.FormToken, "types": types, "security_url": page.SecurityURL, "abuse_email": page.AbuseEmail}
		_ = api.WriteSuccess(writer, http.StatusOK, data)
		return
	}
	if request.Method != http.MethodPost {
		writer.Header().Set("Allow", "GET, HEAD, POST")
		_ = api.WriteError(writer, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "Method not allowed", nil)
		return
	}
	body, err := io.ReadAll(io.LimitReader(request.Body, (256<<10)+1))
	if err != nil || len(body) > 256<<10 {
		service.logBlocked(request, "shape")
		_ = api.WriteError(writer, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Your message could not be sent", nil)
		return
	}
	var values map[string]string
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	if err := decoder.Decode(&values); err != nil {
		service.logBlocked(request, "shape")
		_ = api.WriteError(writer, http.StatusBadRequest, "INVALID_JSON", "Request body must be a JSON object", nil)
		return
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		service.logBlocked(request, "shape")
		_ = api.WriteError(writer, http.StatusBadRequest, "INVALID_JSON", "Request body must contain one JSON object", nil)
		return
	}
	if _, includesWebsite := values["website"]; includesWebsite {
		service.logBlocked(request, "shape")
		_ = api.WriteError(writer, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Your message could not be sent", map[string]any{"field": "website"})
		return
	}
	if values["security_id"] != "" && !service.validSecurityID(values["security_id"]) {
		service.logInvalidSecurityID(request, values["security_id"])
	}
	securityMode := values["type"] == "security" && service.validSecurityID(values["security_id"])
	if (values["type"] == "security" && !securityMode) || (!validType(values["type"]) && !securityMode) || !validFields(values["type"], values) {
		service.logBlocked(request, "shape")
		_ = api.WriteError(writer, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Your message could not be sent", map[string]any{"field": invalidField(values["type"], values)})
		return
	}
	if !securityMode && !service.validContent(request, values["type"], values, service.host(request)) {
		service.strike(request)
		field := service.contentFailureField(request, values["type"], values, service.host(request))
		service.logBlocked(request, field)
		_ = api.WriteError(writer, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Your message could not be sent", map[string]any{"field": field})
		return
	}
	flag := ""
	fields := normalizedFields(values)
	if values["step"] != "confirm" {
		if retry, reason := service.rateCheck(request, values["email"], false); retry > 0 {
			service.logBlocked(request, reason)
			writer.Header().Set("Retry-After", strconv.Itoa(retry))
			_ = api.WriteError(writer, http.StatusTooManyRequests, "RATE_LIMITED", "Too many requests", nil)
			return
		}
		if service.tokens.VerifyForm(values["form_token"], formMinimumAge, formMaximumAge) != nil {
			service.strike(request)
			service.logBlocked(request, "fill_time")
			fresh, _ := service.tokens.IssueForm()
			_ = api.WriteError(writer, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Please wait a moment and submit again", map[string]any{"field": "form_token", "form_token": fresh})
			return
		}
		if !service.verifyCaptcha(request.Context(), values, geoip.ClientAddress(request).String()) {
			service.logBlocked(request, "captcha")
			fresh, _ := service.tokens.IssueForm()
			_ = api.WriteError(writer, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Your message could not be sent", map[string]any{"field": "captcha", "form_token": fresh, "captcha": captchaJSON(service.newCaptcha(request.Context()))})
			return
		}
		if flag != "" {
			service.strike(request)
			service.logBlocked(request, "honeypot")
		}
		token, err := service.tokens.IssueReview(fields, flag)
		if err != nil {
			_ = api.WriteError(writer, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Contact service is unavailable", nil)
			return
		}
		subject := values["subject"]
		if securityMode {
			subject = values["vulnerability_summary"]
		}
		_ = api.WriteSuccess(writer, http.StatusOK, map[string]any{"review": map[string]string{"type": values["type"], "email": values["email"], "subject": subject}, "review_token": token, "confirm_after_seconds": int(reviewMinimumAge.Seconds())})
		return
	}
	if values["confirmed"] != "true" || service.tokens.VerifyReview(values["review_token"], fields, flag, reviewMinimumAge, reviewMaximumAge) != nil {
		service.strike(request)
		service.logBlocked(request, "review")
		fresh, issueErr := service.tokens.IssueReview(fields, flag)
		if issueErr != nil {
			_ = api.WriteError(writer, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Contact service is unavailable", nil)
			return
		}
		_ = api.WriteError(writer, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Please read the details and confirm", map[string]any{"field": "review_token", "review_token": fresh, "confirm_after_seconds": int(reviewMinimumAge.Seconds())})
		return
	}
	if retry, reason := service.rateCheck(request, values["email"], true); retry > 0 {
		service.logBlocked(request, reason)
		_ = api.WriteError(writer, http.StatusTooManyRequests, "RATE_LIMITED", "Too many requests", nil)
		return
	}
	if flag == "" && !securityMode {
		if service.isDuplicate(values) {
			service.strike(request)
			service.logBlocked(request, "duplicate")
			_ = api.WriteSuccess(writer, http.StatusOK, map[string]any{"message": service.options.SuccessMessage})
			return
		}
		if err := service.deliver(request.Context(), request, values["type"], values); err != nil {
			_ = api.WriteError(writer, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Contact delivery is unavailable", nil)
			return
		}
		service.rememberDuplicate(values)
	} else if securityMode {
		trackingID, acknowledged, err := service.storeSecurityReport(request.Context(), request, values)
		if errors.Is(err, errInvalidResearcherKey) {
			service.writeFreshFormValidation(writer, request, "researcher_gpg", "The researcher public key is invalid")
			return
		}
		if err != nil {
			_ = api.WriteError(writer, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Security report storage is unavailable", nil)
			return
		}
		data := map[string]any{"tracking_id": trackingID, "message": "We received your report. Your tracking ID is " + trackingID + "."}
		if acknowledged {
			data["message"] = data["message"].(string) + " A confirmation email is on its way."
		}
		_ = api.WriteSuccess(writer, http.StatusOK, data)
		return
	}
	_ = api.WriteSuccess(writer, http.StatusOK, map[string]any{"message": service.options.SuccessMessage})
}

func (service *Service) writeFreshFormValidation(writer http.ResponseWriter, request *http.Request, field, message string) {
	fresh, err := service.tokens.IssueForm()
	if err != nil {
		_ = api.WriteError(writer, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Contact service is unavailable", nil)
		return
	}
	_ = api.WriteError(writer, http.StatusUnprocessableEntity, "VALIDATION_FAILED", message, map[string]any{
		"field":      field,
		"form_token": fresh,
		"captcha":    captchaJSON(service.newCaptcha(request.Context())),
	})
}

func (service *Service) newCaptcha(ctx context.Context) web.CaptchaData {
	provider, siteKey, _ := service.captchaConfig()
	if provider != "simple" {
		fallback := service.issueChallenge(ctx)
		return web.CaptchaData{Provider: provider, SiteKey: siteKey, FallbackProvider: "simple", FallbackID: fallback.ID, FallbackQuestion: fallback.Question}
	}
	challenge := service.issueChallenge(ctx)
	return web.CaptchaData{Provider: "simple", ID: challenge.ID, Question: challenge.Question}
}

func (service *Service) captchaConfig() (string, string, string) {
	provider, siteKey, secret := service.options.CaptchaProvider, service.options.CaptchaSiteKey, service.options.CaptchaSecret
	values := service.values()
	if configured, ok := nestedValue(values, "page", "contact", "captcha").(string); ok {
		provider = configured
	}
	if configured, ok := nestedValue(values, "page", "contact", "captcha_site_key").(string); ok {
		siteKey = configured
	}
	if configured, ok := nestedValue(values, "page", "contact", "captcha_secret_key").(string); ok {
		secret = configured
	}
	if provider != "recaptcha" && provider != "hcaptcha" {
		provider = "simple"
	}
	if provider != "simple" && (strings.TrimSpace(siteKey) == "" || strings.TrimSpace(secret) == "") {
		provider = "simple"
	}
	return provider, siteKey, secret
}

func (service *Service) warnMissingCaptchaKeys() {
	provider := service.options.CaptchaProvider
	values := service.values()
	if configured, ok := nestedValue(values, "page", "contact", "captcha").(string); ok {
		provider = configured
	}
	if provider != "recaptcha" && provider != "hcaptcha" {
		return
	}
	if service.options.LogWarning == nil {
		return
	}
	siteKey := service.options.CaptchaSiteKey
	secret := service.options.CaptchaSecret
	if configured, ok := nestedValue(values, "page", "contact", "captcha_site_key").(string); ok {
		siteKey = configured
	}
	if configured, ok := nestedValue(values, "page", "contact", "captcha_secret_key").(string); ok {
		secret = configured
	}
	if strings.TrimSpace(siteKey) == "" {
		service.options.LogWarning("page.contact.captcha.site_key")
	}
	if strings.TrimSpace(secret) == "" {
		service.options.LogWarning("page.contact.captcha.secret_key")
	}
}

type challenge struct{ ID, Question string }

func (service *Service) issueChallenge(ctx context.Context) challenge {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return challenge{}
	}
	firstRaw, secondRaw := [1]byte{}, [1]byte{}
	if _, err := rand.Read(firstRaw[:]); err != nil {
		return challenge{}
	}
	if _, err := rand.Read(secondRaw[:]); err != nil {
		return challenge{}
	}
	a, b := int(firstRaw[0]%20)+1, int(secondRaw[0]%20)+1
	operation := "+"
	answer := a + b
	if raw[0]&1 == 1 {
		operation = "-"
		if a < b {
			a, b = b, a
		}
		answer = a - b
	}
	id := hex.EncodeToString(raw[:])
	hash := sha256.Sum256([]byte(strconv.Itoa(answer)))
	table, err := service.options.Store.TableName("captcha_challenges")
	if err != nil {
		return challenge{}
	}
	if err := service.options.Store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+table+" (id, answer_hash, expires_at) VALUES (?, ?, ?)", id, hex.EncodeToString(hash[:]), time.Now().UTC().Add(captchaLifetime).Format(time.RFC3339Nano))
		return err
	}); err != nil {
		return challenge{}
	}
	return challenge{ID: id, Question: fmt.Sprintf("What is %d %s %d?", a, operation, b)}
}

func (service *Service) verifyCaptcha(ctx context.Context, values map[string]string, clientIP string) bool {
	provider, _, secret := service.captchaConfig()
	if provider == "recaptcha" || provider == "hcaptcha" {
		response := values["captcha_response"]
		if response == "" && provider == "recaptcha" {
			response = values["g-recaptcha-response"]
		}
		if response == "" && provider == "hcaptcha" {
			response = values["h-captcha-response"]
		}
		if response == "" {
			return false
		}
		endpoint := "https://www.google.com/recaptcha/api/siteverify"
		if provider == "hcaptcha" {
			endpoint = "https://api.hcaptcha.com/siteverify"
		}
		form := url.Values{"secret": {secret}, "response": {response}}
		if clientIP != "" {
			form.Set("remoteip", clientIP)
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
		if err != nil {
			return false
		}
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		client := &http.Client{Timeout: 5 * time.Second}
		result, err := client.Do(request)
		if err != nil {
			return false
		}
		defer func() { _ = result.Body.Close() }()
		var verification struct {
			Success bool `json:"success"`
		}
		return result.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(result.Body, 4096)).Decode(&verification) == nil && verification.Success
	}
	id, answer := values["captcha_id"], strings.TrimSpace(values["captcha_answer"])
	if len(id) != 32 || answer == "" {
		return false
	}
	table, tableErr := service.options.Store.TableName("captcha_challenges")
	if tableErr != nil {
		return false
	}
	provided := sha256.Sum256([]byte(answer))
	valid := false
	err := service.options.Store.Write(ctx, func(tx *sql.Tx) error {
		var expected string
		var expires string
		if err := tx.QueryRowContext(ctx, "SELECT answer_hash, expires_at FROM "+table+" WHERE id = ?", id).Scan(&expected, &expires); err != nil {
			return err
		}
		deadline, err := time.Parse(time.RFC3339Nano, expires)
		if err != nil {
			return err
		}
		actual := hex.EncodeToString(provided[:])
		valid = time.Now().Before(deadline) && subtle.ConstantTimeCompare([]byte(actual), []byte(expected)) == 1
		_, err = tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE id = ?", id)
		return err
	})
	return err == nil && valid
}

func (service *Service) deliver(ctx context.Context, request *http.Request, reportType string, values map[string]string) error {
	role := "abuse"
	if reportType == "privacy" {
		role = "dpo"
	}
	webhookRole := role
	if role == "dpo" {
		webhookRole = "general"
	}
	webhookSettings := service.values()
	webhookConfigured := len(resolveWebhookURLs(webhookSettings, webhookRole)) > 0
	webhookErr := sendConfiguredWebhooks(ctx, webhookSettings, webhookEvent{
		Role: webhookRole, Event: "contact.report_received", Subject: "Contact form received", Severity: "info", Timestamp: time.Now().UTC(),
	})
	recipient := service.resolveEmail(role, service.host(request))
	if recipient == "" {
		recipient = service.resolveEmail("general", service.host(request))
	}
	if recipient == "" {
		recipient = service.resolveEmail("admin", service.host(request))
	}
	if recipient == "" {
		if webhookConfigured && webhookErr == nil {
			return nil
		}
		if webhookErr != nil {
			return webhookErr
		}
		return errors.New("contact recipient is unavailable")
	}
	if service.options.Send == nil {
		emailErr := service.sendSMTP(ctx, recipient, values["email"], "[casai contact] "+values["subject"], values, reportType)
		if webhookConfigured && webhookErr == nil {
			return nil
		}
		return errors.Join(webhookErr, emailErr)
	}
	subject := "[casai contact] " + strings.ReplaceAll(strings.ReplaceAll(values["subject"], "\r", " "), "\n", " ")
	body := fmt.Sprintf("Type: %s\nName: %s\nEmail: %s\nReported URL: %s\nReason: %s\nCopyrighted work: %s\nGood-faith statement: %s\nAccuracy statement: %s\nSignature: %s\nRequest kind: %s\nSubject: %s\n\n%s\n", reportType, values["name"], values["email"], values["reported_url"], values["reason"], values["copyrighted_work"], values["good_faith"], values["accuracy"], values["signature"], values["request_kind"], values["subject"], values["message"])
	emailErr := service.options.Send(ctx, recipient, values["email"], subject, body, reportType)
	if webhookConfigured && webhookErr == nil {
		return nil
	}
	return errors.Join(webhookErr, emailErr)
}

func (service *Service) enabled() bool {
	if service.options.EnabledFor != nil {
		return service.options.EnabledFor()
	}
	return service.options.Enabled
}
func (service *Service) values() map[string]any {
	if service.options.CurrentValues != nil {
		return service.options.CurrentValues()
	}
	return service.options.Values
}
func (service *Service) host(request *http.Request) string {
	if service.options.ResolveHost != nil {
		return service.options.ResolveHost(request)
	}
	return ""
}

func (service *Service) securityContext(request *http.Request) map[string]string {
	return map[string]string{
		"app_version":        service.options.AppVersion,
		"commit_hash":        service.options.CommitHash,
		"timestamp":          time.Now().UTC().Format(time.RFC3339Nano),
		"request_user_agent": request.UserAgent(),
	}
}

func (service *Service) sendMessage(ctx context.Context, recipient, replyTo, subject, body, kind string) error {
	if service.options.Send != nil {
		return service.options.Send(ctx, recipient, replyTo, subject, body, kind)
	}
	return service.sendSMTPText(ctx, recipient, replyTo, subject, body)
}

// SendAdminNotice sends a translated, plain-text operational notice to the configured admin role.
func (service *Service) SendAdminNotice(ctx context.Context, subject, body string) error {
	recipient := service.resolveEmail("admin", "")
	if recipient == "" {
		return errors.New("admin notification recipient is unavailable")
	}
	return service.sendMessage(ctx, recipient, "", subject, body, "operator_notice")
}

// AdminNotifier sends operational notices without requiring a database-backed contact service.
type AdminNotifier struct {
	currentValues func() map[string]any
	runtime       *SMTPRuntime
	sendWebhooks  func(context.Context, map[string]any, webhookEvent) error
}

// Available reports whether the configured or detected SMTP endpoint passed its handshake.
func (notifier *AdminNotifier) Available(values map[string]any) bool {
	return notifier != nil && notifier.runtime != nil && notifier.runtime.SMTPAvailability(values)
}

// NewAdminNotifier creates a notifier that reads current SMTP and recipient settings per send.
func NewAdminNotifier(currentValues func() map[string]any, runtime ...*SMTPRuntime) *AdminNotifier {
	notifier := &AdminNotifier{currentValues: currentValues}
	if len(runtime) > 0 {
		notifier.runtime = runtime[0]
	}
	return notifier
}

// SendAdminNotice sends a translated, plain-text notice to the configured admin role.
func (notifier *AdminNotifier) SendAdminNotice(ctx context.Context, subject, body string) error {
	return notifier.SendAdminEvent(ctx, "server.notice", subject, body)
}

// SendAdminEvent sends a notice with its originating event identity to configured transports.
func (notifier *AdminNotifier) SendAdminEvent(ctx context.Context, event, subject, body string) error {
	if notifier == nil || notifier.currentValues == nil {
		return errors.New("admin notification settings are unavailable")
	}
	if strings.TrimSpace(event) == "" {
		return errors.New("admin notification event is unavailable")
	}
	settings := notifier.currentValues()
	webhookConfigured := len(resolveWebhookURLs(settings, "admin")) > 0
	webhookEvent := webhookEvent{
		Role: "admin", Event: event, Subject: subject, Severity: webhookNoticeSeverity(subject + " " + body), Timestamp: time.Now().UTC(),
	}
	var webhookErr error
	if notifier.sendWebhooks != nil {
		webhookErr = notifier.sendWebhooks(ctx, settings, webhookEvent)
	} else {
		webhookErr = sendConfiguredWebhooks(ctx, settings, webhookEvent)
	}
	recipient, _ := nestedValue(settings, "contact", "admin", "email").(string)
	recipient = strings.TrimSpace(recipient)
	if recipient == "" {
		if webhookConfigured && webhookErr == nil {
			return nil
		}
		if webhookErr != nil {
			return webhookErr
		}
		return errors.New("admin notification recipient is unavailable")
	}
	if parsed, err := mail.ParseAddress(recipient); err != nil || parsed.Address != recipient {
		if webhookConfigured && webhookErr == nil {
			return nil
		}
		if webhookErr != nil {
			return webhookErr
		}
		return errors.New("admin notification recipient is invalid")
	}
	emailErr := sendSMTPTextWithRuntime(settings, ctx, recipient, "", subject, body, notifier.runtime)
	if webhookConfigured && webhookErr == nil {
		return nil
	}
	return errors.Join(webhookErr, emailErr)
}

func (service *Service) logBlocked(request *http.Request, reason string) {
	address := geoip.ClientAddress(request).String()
	service.mu.Lock()
	service.blocked[reason]++
	service.mu.Unlock()
	if service.options.LogBlocked != nil {
		service.options.LogBlocked(reason, address)
	}
}

// BlockedTotal returns the process-local total for one contact spam reason.
func (service *Service) BlockedTotal(reason string) uint64 {
	service.mu.Lock()
	defer service.mu.Unlock()
	return service.blocked[reason]
}

func (service *Service) validSecurityID(candidate string) bool {
	_, valid := security.ValidateSecurityID(service.options.InstallationSecret, candidate, time.Now())
	if valid {
		return true
	}
	if len(service.options.PreviousInstallationSecret) == 32 && time.Now().Before(service.options.PreviousInstallationSecretUntil) {
		_, valid = security.ValidateSecurityID(service.options.PreviousInstallationSecret, candidate, time.Now())
	}
	return valid
}

func (service *Service) storeSecurityReport(ctx context.Context, request *http.Request, values map[string]string) (string, bool, error) {
	idWindow, valid := security.ValidateSecurityID(service.options.InstallationSecret, values["security_id"], time.Now())
	if !valid {
		service.logInvalidSecurityID(request, values["security_id"])
		return "", false, errors.New("security report identifier expired")
	}
	table, err := service.options.Store.TableName("security_reports")
	if err != nil {
		return "", false, err
	}
	var randomID [8]byte
	if _, err := rand.Read(randomID[:]); err != nil {
		return "", false, err
	}
	trackingID := "sec_" + hex.EncodeToString(randomID[:])
	statusTokenBytes := make([]byte, 32)
	if _, err := rand.Read(statusTokenBytes); err != nil {
		return "", false, err
	}
	statusToken := hex.EncodeToString(statusTokenBytes)
	researcherKey, err := service.loadResearcherKey(ctx, values["researcher_gpg"])
	if err != nil {
		return "", false, errInvalidResearcherKey
	}
	contactBytes, err := json.Marshal(map[string]string{"email": values["email"], "researcher_gpg": values["researcher_gpg"]})
	if err != nil {
		return "", false, err
	}
	bodyBytes, err := json.Marshal(map[string]string{"name": values["name"], "email": values["email"], "researcher_gpg": values["researcher_gpg"], "component": service.reportComponent(values), "endpoint": values["endpoint"], "severity": values["severity"], "vulnerability_summary": values["vulnerability_summary"], "steps_to_reproduce": values["steps_to_reproduce"], "impact": values["impact"], "suggested_fix": values["suggested_fix"], "cve_requested": values["cve_requested"], "disclosure_days": values["disclosure_days"], "credit_preference": values["credit_preference"], "credit_handle": values["credit_handle"], "coordinated_agreement": values["coordinated_agreement"], "app_version": service.options.AppVersion, "commit_hash": service.options.CommitHash, "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "request_user_agent": request.UserAgent()})
	if err != nil {
		return "", false, err
	}
	bodyEncrypted, bodyAlgorithm, err := service.encryptSecurityReport(ctx, bodyBytes, "")
	if err != nil {
		return "", false, err
	}
	contactEncrypted, err := encrypt(service.options.EncryptionKey, contactBytes)
	if err != nil {
		return "", false, err
	}
	if values["researcher_gpg"] != "" {
		if _, algorithm, keyErr := service.encryptSecurityReport(ctx, []byte("security report acknowledgment key validation"), researcherKey); keyErr != nil || algorithm != "pgp" {
			return "", false, errInvalidResearcherKey
		}
	}
	statusURL := ""
	if service.options.BuildURL != nil {
		statusURL, _ = service.options.BuildURL(request, "/server/security/report/"+trackingID+"?token="+statusToken)
	}
	ackBody := ""
	ackSubject := "{tracking_id}"
	if statusURL != "" {
		ackLocale, localeErr := i18n.Load(service.researcherLanguage(request))
		if localeErr != nil {
			ackLocale, _ = i18n.Load("en")
		}
		ackBody = i18n.TranslateFormat(ackLocale, "security.report.ack_body", map[string]string{"tracking_id": trackingID, "status_url": statusURL})
		ackSubject = ackLocale.Text("security.report.form.title") + " - {tracking_id}"
		ackSubject, ackBody, err = renderContactEmailTemplate(service.options.TemplateDirectory, "security_report_ack", ackSubject, ackBody, map[string]string{
			"tracking_id": trackingID,
			"status_url":  statusURL,
		})
		if err != nil {
			return "", false, err
		}
		if values["researcher_gpg"] != "" {
			ciphertext, algorithm, encryptErr := service.encryptSecurityReport(ctx, []byte(ackBody), researcherKey)
			if encryptErr != nil || algorithm != "pgp" {
				return "", false, errInvalidResearcherKey
			}
			ackBody = string(ciphertext)
		}
	}
	tokenHash := sha256.Sum256(statusTokenBytes)
	if err := service.options.Store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+table+" (tracking_id, id_window, severity, component, status, body_enc, body_alg, contact_enc, researcher_language, credit_pref, credit_name, token_hash) VALUES (?, ?, ?, ?, 'received', ?, ?, ?, ?, ?, ?, ?)", trackingID, idWindow, values["severity"], service.reportComponent(values), bodyEncrypted, bodyAlgorithm, contactEncrypted, service.researcherLanguage(request), values["credit_preference"], service.reportCredit(values), hex.EncodeToString(tokenHash[:]))
		return err
	}); err != nil {
		return "", false, err
	}
	acknowledged := false
	message := "casai security report received for " + service.host(request) + ". Tracking ID: " + trackingID + ".\n"
	if bodyAlgorithm == "aes-256-gcm" {
		message += "WARNING: no project PGP key is configured; the attached report is encrypted with AES-256-GCM and can be decrypted with the configured security encryption key.\n"
	}
	securityRecipient := service.resolveEmail("security", service.host(request))
	notified := false
	webhookSettings := service.values()
	webhooksConfigured := len(resolveWebhookURLs(webhookSettings, "security")) > 0
	webhookErr := sendConfiguredWebhooks(ctx, webhookSettings, webhookEvent{
		Role: "security", Event: "security.report_received", Subject: "Security report received",
		Severity: securityReportWebhookSeverity(values["severity"]), TrackingID: trackingID,
		Component: sanitizeComponent(service.reportComponent(values)), Timestamp: time.Now().UTC(),
	})
	if webhooksConfigured && webhookErr == nil {
		notified = true
	}
	if securityRecipient != "" {
		if sendErr := service.sendEncryptedSecurityReport(ctx, securityRecipient, trackingID, values["vulnerability_summary"], bodyAlgorithm, bodyEncrypted, message); sendErr == nil {
			notified = true
		}
	} else if adminRecipient := service.resolveEmail("admin", service.host(request)); adminRecipient != "" {
		summary := fmt.Sprintf("A security report was received for %s. Tracking ID: %s. Severity: %s. Component: %s. The encrypted report is available through the security export command.", service.host(request), trackingID, values["severity"], sanitizeComponent(service.reportComponent(values)))
		if sendErr := service.sendMessage(ctx, adminRecipient, "", "[casai security] report received", summary, "security_report_summary"); sendErr == nil {
			notified = true
		}
	}
	if statusURL != "" {
		if values["researcher_gpg"] != "" {
			acknowledged = service.sendEncryptedResearcherNotice(ctx, values["email"], ackSubject, ackBody)
		} else {
			acknowledged = service.sendMessage(ctx, values["email"], values["email"], ackSubject, ackBody, "security_report_ack") == nil
		}
	}
	if service.options.LogSecurityReport != nil {
		service.options.LogSecurityReport(trackingID, notified, values["severity"], sanitizeComponent(service.reportComponent(values)))
	}
	return trackingID, acknowledged, nil
}

func securityReportWebhookSeverity(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "critical", "high", "error":
		return "critical"
	case "medium", "warning":
		return "warning"
	default:
		return "info"
	}
}

func (service *Service) sendEncryptedSecurityReport(ctx context.Context, recipient, trackingID, summary, algorithm string, encrypted []byte, notice string) error {
	subject := "[casai security] " + sanitizeComponent(summary) + " (" + trackingID + ")"
	if service.options.Send != nil {
		payload := notice + "\nEncrypted report (base64):\n" + base64.StdEncoding.EncodeToString(encrypted)
		return service.options.Send(ctx, recipient, "", subject, payload, "security_report_encrypted")
	}
	filename := "security-report.asc"
	if algorithm == "aes-256-gcm" {
		filename = "security-report.enc"
	}
	return sendSMTPAttachmentWithRuntime(service.values(), ctx, recipient, subject, notice, filename, encrypted, service.options.SMTPRuntime)
}

func (service *Service) sendEncryptedResearcherNotice(ctx context.Context, recipient, subject, ciphertext string) bool {
	if service.options.Send != nil {
		return service.options.Send(ctx, recipient, recipient, subject, ciphertext, "security_report_status") == nil
	}
	return sendSMTPAttachmentWithRuntime(service.values(), ctx, recipient, subject, "An encrypted security report update is attached.", "security-report-status.asc", []byte(ciphertext), service.options.SMTPRuntime) == nil
}

// UpdateSecurityReport validates and commits an operator's report workflow update.
func (service *Service) UpdateSecurityReport(ctx context.Context, trackingID string, update SecurityReportUpdate) (SecurityReportUpdateResult, error) {
	result := SecurityReportUpdateResult{TrackingID: trackingID}
	if service == nil || service.options.Store == nil || !securityTrackingIDPattern.MatchString(trackingID) {
		return result, errors.New("security report tracking id is invalid")
	}
	if update.Status == nil && update.Severity == nil && update.ResearcherNote == nil && update.DisclosureDate == nil && update.CVEID == nil {
		return result, errors.New("security report update has no fields")
	}
	if update.Severity != nil && !contains([]string{"critical", "high", "medium", "low", "informational"}, *update.Severity) {
		return result, errors.New("security report severity is invalid")
	}
	if update.ResearcherNote != nil {
		if utf8.RuneCountInString(strings.TrimSpace(*update.ResearcherNote)) > 2000 || !utf8.ValidString(*update.ResearcherNote) {
			return result, errors.New("security report researcher note is invalid")
		}
		for _, character := range *update.ResearcherNote {
			if unicode.IsControl(character) && character != '\n' && character != '\r' && character != '\t' {
				return result, errors.New("security report researcher note is invalid")
			}
		}
	}
	if update.DisclosureDate != nil {
		if _, err := time.Parse("2006-01-02", *update.DisclosureDate); err != nil {
			return result, errors.New("security report disclosure date is invalid")
		}
	}
	if update.CVEID != nil && !securityCVEIDPattern.MatchString(*update.CVEID) {
		return result, errors.New("security report CVE id is invalid")
	}
	reportsTable, err := service.options.Store.TableName("security_reports")
	if err != nil {
		return result, err
	}
	thanksTable, err := service.options.Store.TableName("security_thanks")
	if err != nil {
		return result, err
	}
	var oldStatus, oldCVE string
	var contactExists bool
	var updateResult SecurityReportUpdateResult
	now := time.Now().UTC()
	err = service.options.Store.Write(ctx, func(tx *sql.Tx) error {
		var currentSeverity, creditPreference string
		var creditName, currentCVE sql.NullString
		var contact sql.NullString
		if err := tx.QueryRowContext(ctx, "SELECT status, severity, credit_pref, credit_name, cve_id, CASE WHEN contact_enc IS NULL THEN NULL ELSE 'present' END FROM "+reportsTable+" WHERE tracking_id = ?", trackingID).Scan(&oldStatus, &currentSeverity, &creditPreference, &creditName, &currentCVE, &contact); err != nil {
			return err
		}
		oldCVE = currentCVE.String
		contactExists = contact.Valid
		newStatus := oldStatus
		newSeverity := currentSeverity
		if update.Status != nil {
			newStatus = *update.Status
			if !validSecurityStatusTransition(oldStatus, newStatus) {
				return errors.New("security report status cannot move backward or leave a closed state")
			}
		}
		newCVE := oldCVE
		if update.CVEID != nil {
			newCVE = *update.CVEID
		}
		if update.Severity != nil {
			newSeverity = *update.Severity
		}
		assignments := []string{"updated_at = ?"}
		arguments := []any{now.Format(time.RFC3339Nano)}
		if update.Status != nil {
			assignments = append(assignments, "status = ?")
			arguments = append(arguments, newStatus)
			if (newStatus == "disclosed" || newStatus == "wont_fix") && oldStatus != newStatus {
				assignments = append(assignments, "closed_at = ?")
				arguments = append(arguments, now.Format(time.RFC3339Nano))
			}
		}
		if update.Severity != nil {
			assignments = append(assignments, "severity = ?")
			arguments = append(arguments, *update.Severity)
		}
		if update.ResearcherNote != nil {
			assignments = append(assignments, "researcher_comment = ?")
			arguments = append(arguments, strings.TrimSpace(*update.ResearcherNote))
		}
		if update.DisclosureDate != nil {
			assignments = append(assignments, "disclosure_date = ?")
			arguments = append(arguments, *update.DisclosureDate)
		}
		if update.CVEID != nil {
			assignments = append(assignments, "cve_id = ?")
			arguments = append(arguments, newCVE)
		}
		arguments = append(arguments, trackingID)
		if _, err := tx.ExecContext(ctx, "UPDATE "+reportsTable+" SET "+strings.Join(assignments, ", ")+" WHERE tracking_id = ?", arguments...); err != nil {
			return err
		}
		if update.Status != nil && newStatus == "disclosed" && oldStatus != "disclosed" && creditPreference != "no" {
			credit := creditName.String
			if creditPreference == "anon" {
				var count int
				if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+thanksTable+" t INNER JOIN "+reportsTable+" r ON r.tracking_id = t.tracking_id WHERE r.credit_pref = ?", "anon").Scan(&count); err != nil {
					return err
				}
				credit = fmt.Sprintf("Anonymous Researcher #%d", count+1)
			}
			var existing int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+thanksTable+" WHERE tracking_id = ?", trackingID).Scan(&existing); err != nil {
				return err
			}
			if existing == 0 {
				if _, err := tx.ExecContext(ctx, "INSERT INTO "+thanksTable+" (tracking_id, credit, severity, disclosed_on) VALUES (?, ?, ?, ?)", trackingID, credit, newSeverity, now.Format("2006-01-02")); err != nil {
					return err
				}
			}
		}
		updateResult = SecurityReportUpdateResult{TrackingID: trackingID, OldStatus: oldStatus, Status: newStatus, CVEID: newCVE, Changed: oldStatus != newStatus || oldCVE != newCVE || update.Severity != nil || update.ResearcherNote != nil || update.DisclosureDate != nil}
		return nil
	})
	if err != nil {
		return result, err
	}
	if service.options.LogSecurityReportUpdate != nil && updateResult.Changed {
		service.options.LogSecurityReportUpdate(trackingID, updateResult.OldStatus, updateResult.Status)
	}
	if updateResult.OldStatus != updateResult.Status || oldCVE != updateResult.CVEID {
		if contactExists {
			if _, err := service.SendSecurityReportStatusNotice(ctx, trackingID, updateResult.Status, updateResult.CVEID); err != nil {
				return updateResult, err
			}
		}
	}
	return updateResult, nil
}

func validSecurityStatusTransition(current, next string) bool {
	order := map[string]int{"received": 0, "triaged": 1, "confirmed": 2, "patching": 3, "disclosed": 4}
	if current == "wont_fix" || current == "disclosed" {
		return next == current
	}
	if next == "wont_fix" {
		return true
	}
	currentOrder, currentValid := order[current]
	nextOrder, nextValid := order[next]
	return currentValid && nextValid && nextOrder >= currentOrder
}

// SendSecurityReportStatusNotice sends only the tracking id, public status and optional CVE id.
func (service *Service) SendSecurityReportStatusNotice(ctx context.Context, trackingID, status, cveID string) (bool, error) {
	if service == nil || service.options.Store == nil || !securityTrackingIDPattern.MatchString(trackingID) {
		return false, errors.New("security report tracking id is invalid")
	}
	if !contains([]string{"received", "triaged", "confirmed", "patching", "disclosed", "wont_fix"}, status) {
		return false, errors.New("security report status is invalid")
	}
	if cveID != "" && !securityCVEIDPattern.MatchString(cveID) {
		return false, errors.New("security report CVE id is invalid")
	}
	table, err := service.options.Store.TableName("security_reports")
	if err != nil {
		return false, err
	}
	var encryptedContact []byte
	var languageCode string
	err = service.options.Store.Read(ctx, func(query database.ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT contact_enc, researcher_language FROM "+table+" WHERE tracking_id = ?", trackingID).Scan(&encryptedContact, &languageCode)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	webhookSettings := service.values()
	if len(resolveWebhookURLs(webhookSettings, "security")) > 0 {
		eventName := "security.report_status_updated"
		if cveID != "" {
			eventName = "security.cve_assigned"
		}
		_ = sendConfiguredWebhooks(ctx, webhookSettings, webhookEvent{
			Role: "security", Event: eventName, Subject: "Security report status: " + status,
			Severity: webhookNoticeSeverity(status), TrackingID: trackingID, Component: "security report", Timestamp: time.Now().UTC(),
		})
	}
	if len(encryptedContact) == 0 {
		return false, nil
	}
	if service.options.Send == nil {
		smtpHost, _ := nestedValue(service.values(), "notify", "email", "smtp", "host").(string)
		if strings.TrimSpace(smtpHost) == "" {
			return false, nil
		}
	}
	plaintext, err := decrypt(service.options.EncryptionKey, encryptedContact)
	if err != nil {
		return false, errors.New("security report contact could not be decrypted")
	}
	var contactRecord struct {
		Email         string `json:"email"`
		ResearcherGPG string `json:"researcher_gpg"`
	}
	if err := json.Unmarshal(plaintext, &contactRecord); err != nil {
		return false, errors.New("security report contact record is invalid")
	}
	address, err := mail.ParseAddress(contactRecord.Email)
	if err != nil || address.Address != contactRecord.Email {
		return false, errors.New("security report researcher address is invalid")
	}
	if !i18n.Supported(languageCode) {
		languageCode = "en"
	}
	locale, err := i18n.Load(languageCode)
	if err != nil {
		return false, err
	}
	variables := map[string]string{
		"tracking_id": trackingID,
		"status":      locale.Text("security.report.status." + status),
		"cve_id":      cveID,
	}
	defaultSubject := locale.Text("security.report.status.heading") + " - {tracking_id}"
	defaultBody := locale.Text("security.report.tracking_id") + ": {tracking_id}\n" + locale.Text("security.report.status.label") + ": {status}"
	if cveID != "" {
		defaultBody += "\n" + locale.Text("security.report.cve_id") + ": {cve_id}"
	}
	subject, body, err := renderContactEmailTemplate(service.options.TemplateDirectory, "security_report_status", defaultSubject, defaultBody, variables)
	if err != nil {
		return false, err
	}
	if contactRecord.ResearcherGPG != "" {
		ciphertext, algorithm, encryptErr := service.encryptSecurityReport(ctx, []byte(body), contactRecord.ResearcherGPG)
		if encryptErr != nil || algorithm != "pgp" {
			return false, errors.New("security report status could not be encrypted for researcher")
		}
		return service.sendEncryptedResearcherNotice(ctx, contactRecord.Email, subject, string(ciphertext)), nil
	}
	if err := service.sendMessage(ctx, contactRecord.Email, contactRecord.Email, subject, body, "security_report_status"); err != nil {
		return false, err
	}
	return true, nil
}

func renderContactEmailTemplate(directory, name, defaultSubject, defaultBody string, variables map[string]string) (string, string, error) {
	if directory == "" {
		return substituteContactTemplate(defaultSubject, defaultBody, variables)
	}
	path := filepath.Join(directory, "template", "email", name)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return substituteContactTemplate(defaultSubject, defaultBody, variables)
	}
	if err != nil {
		return "", "", err
	}
	if !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return "", "", errors.New("contact email template is not a regular file within the size limit")
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	lines := strings.SplitN(string(content), "\n", 2)
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "Subject: ") {
		return "", "", errors.New("contact email template has an invalid subject line")
	}
	if !strings.HasPrefix(lines[1], "---\n") {
		return "", "", errors.New("contact email template is missing its separator")
	}
	body := strings.TrimPrefix(lines[1], "---\n")
	return substituteContactTemplate(strings.TrimSuffix(strings.TrimPrefix(lines[0], "Subject: "), "\r"), body, variables)
}

func substituteContactTemplate(subject, body string, variables map[string]string) (string, string, error) {
	if strings.ContainsAny(subject, "\r\n") || strings.TrimSpace(subject) == "" {
		return "", "", errors.New("contact email subject is invalid")
	}
	known := make(map[string]bool, len(variables))
	for key := range variables {
		known[key] = true
	}
	for _, content := range []string{subject, body} {
		for _, match := range contactTemplateVariablePattern.FindAllStringSubmatch(content, -1) {
			if !known[match[1]] {
				return "", "", fmt.Errorf("contact email template uses unsupported variable %q", match[1])
			}
		}
	}
	replacerValues := make([]string, 0, len(variables)*2)
	for key, value := range variables {
		replacerValues = append(replacerValues, "{"+key+"}", value)
	}
	replacer := strings.NewReplacer(replacerValues...)
	return replacer.Replace(subject), replacer.Replace(body), nil
}

func decrypt(key, ciphertext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	sealed, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(ciphertext) < sealed.NonceSize() {
		return nil, errors.New("encrypted contact is truncated")
	}
	nonce, payload := ciphertext[:sealed.NonceSize()], ciphertext[sealed.NonceSize():]
	return sealed.Open(nil, nonce, payload, nil)
}

func (service *Service) logInvalidSecurityID(request *http.Request, supplied string) {
	if service.options.LogInvalidSecurityID == nil {
		return
	}
	digest := sha256.Sum256([]byte(supplied))
	service.options.LogInvalidSecurityID(geoip.ClientAddress(request).String(), request.UserAgent(), hex.EncodeToString(digest[:4]))
}

func sanitizeComponent(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 255 {
		value = value[:255]
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, value)
}

func (service *Service) loadResearcherKey(ctx context.Context, value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if !strings.HasPrefix(strings.ToLower(value), "https://") {
		return value, nil
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Hostname() == "" {
		return "", errInvalidResearcherKey
	}
	host := parsed.Hostname()
	port := parsed.Port()
	if port == "" {
		port = "443"
	}
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(addresses) == 0 {
		return "", errInvalidResearcherKey
	}
	for _, address := range addresses {
		if !isPublicResearcherKeyAddress(address) {
			return "", errInvalidResearcherKey
		}
	}
	client := &http.Client{
		Timeout:       8 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			Proxy:           nil,
			TLSClientConfig: &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12},
			DialContext: func(dialCtx context.Context, network, address string) (net.Conn, error) {
				dialHost, dialPort, splitErr := net.SplitHostPort(address)
				if splitErr != nil || !strings.EqualFold(dialHost, host) || dialPort != port {
					return nil, errors.New("researcher key host changed during fetch")
				}
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(dialCtx, network, net.JoinHostPort(addresses[0].String(), port))
			},
		},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return "", errInvalidResearcherKey
	}
	request.Header.Set("User-Agent", "casai-security-key-fetch")
	response, err := client.Do(request)
	if err != nil {
		return "", errInvalidResearcherKey
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return "", errInvalidResearcherKey
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 16<<10+1))
	if err != nil || len(body) == 0 || len(body) > 16<<10 || !utf8.Valid(body) {
		return "", errInvalidResearcherKey
	}
	return strings.TrimSpace(string(body)), nil
}

func isPublicResearcherKeyAddress(address netip.Addr) bool {
	if address.Is4In6() {
		address = address.Unmap()
	}
	if !address.IsValid() || !address.IsGlobalUnicast() || address.IsPrivate() || address.IsLoopback() || address.IsLinkLocalUnicast() || address.IsMulticast() || address.IsUnspecified() {
		return false
	}
	for _, prefix := range blockedResearcherKeyPrefixes {
		if prefix.Contains(address) {
			return false
		}
	}
	return true
}

func (service *Service) researcherLanguage(request *http.Request) string {
	if cookie, err := request.Cookie("lang"); err == nil {
		candidate := strings.ToLower(strings.TrimSpace(cookie.Value))
		if candidate != "" && candidate != "auto" && i18n.Supported(candidate) {
			return candidate
		}
	}
	tags, _, err := language.ParseAcceptLanguage(request.Header.Get("Accept-Language"))
	if err == nil && len(tags) > 0 {
		supported := make([]language.Tag, 0, len(i18n.Languages()))
		for _, item := range i18n.Languages() {
			tag, parseErr := language.Parse(item.Code)
			if parseErr == nil {
				supported = append(supported, tag)
			}
		}
		matched, _, _ := language.NewMatcher(supported).Match(tags...)
		base, _ := matched.Base()
		candidate := base.String()
		if i18n.Supported(candidate) {
			return candidate
		}
	}
	if candidate, ok := nestedValue(service.values(), "i18n", "default_language").(string); ok && i18n.Supported(candidate) {
		return strings.ToLower(candidate)
	}
	return "en"
}

func encrypt(key, plaintext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	sealed, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, sealed.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return append(nonce, sealed.Seal(nil, nonce, plaintext, nil)...), nil
}

func (service *Service) encryptSecurityReport(ctx context.Context, plaintext []byte, researcherPublicKey string) ([]byte, string, error) {
	if service.options.EncryptSecurityReport != nil {
		ciphertext, algorithm, err := service.options.EncryptSecurityReport(ctx, plaintext, researcherPublicKey)
		if err != nil {
			return nil, "", err
		}
		if algorithm != "pgp" && algorithm != "aes-256-gcm" {
			return nil, "", errors.New("security report encryption algorithm is unsupported")
		}
		if researcherPublicKey != "" && algorithm != "pgp" {
			return nil, "", errInvalidResearcherKey
		}
		return ciphertext, algorithm, nil
	}
	if researcherPublicKey != "" {
		return nil, "", errors.New("researcher public-key encryption is unavailable")
	}
	ciphertext, err := encrypt(service.options.EncryptionKey, plaintext)
	if err != nil {
		return nil, "", err
	}
	return ciphertext, "aes-256-gcm", nil
}

func (service *Service) reportComponent(values map[string]string) string {
	if values["component"] == "other" {
		return strings.TrimSpace(values["component_other"])
	}
	return strings.TrimSpace(values["component"])
}
func (service *Service) reportCredit(values map[string]string) any {
	if values["credit_preference"] == "name" {
		return strings.TrimSpace(values["name"])
	}
	if values["credit_preference"] == "handle" {
		return strings.TrimSpace(values["credit_handle"])
	}
	return nil
}

// SecurityStatus consumes a report's opaque status token at most once per UTC day.
func (service *Service) SecurityStatus(request *http.Request, consume bool) (web.SecurityReportStatusData, bool) {
	trackingID := strings.TrimPrefix(request.URL.Path, "/server/security/report/")
	statusToken := request.URL.Query().Get("token")
	if !securityTrackingIDPattern.MatchString(trackingID) || len(statusToken) != 64 {
		return web.SecurityReportStatusData{}, false
	}
	table, tableErr := service.options.Store.TableName("security_reports")
	if tableErr != nil {
		return web.SecurityReportStatusData{}, false
	}
	statusBytes, err := hex.DecodeString(statusToken)
	if err != nil {
		return web.SecurityReportStatusData{}, false
	}
	tokenDigest := sha256.Sum256(statusBytes)
	var expectedHash, status, severity, comment string
	var date, cve, closedAt sql.NullString
	var lastUsed sql.NullString
	if err := service.options.Store.Read(request.Context(), func(query database.ReadQuerier) error {
		return query.QueryRowContext(request.Context(), "SELECT token_hash, status, severity, researcher_comment, disclosure_date, cve_id, token_last_used, closed_at FROM "+table+" WHERE tracking_id = ?", trackingID).Scan(&expectedHash, &status, &severity, &comment, &date, &cve, &lastUsed, &closedAt)
	}); err != nil {
		return web.SecurityReportStatusData{}, false
	}
	if closedAt.Valid {
		closedValue := closedAt.String
		if len(closedValue) > len("2006-01-02") {
			closedValue = closedValue[:len("2006-01-02")]
		}
		closedTime, parseErr := time.Parse("2006-01-02", closedValue)
		if parseErr != nil || time.Now().UTC().After(closedTime.Add(30*24*time.Hour)) {
			return web.SecurityReportStatusData{}, false
		}
	}
	actual := hex.EncodeToString(tokenDigest[:])
	if subtle.ConstantTimeCompare([]byte(expectedHash), []byte(actual)) != 1 {
		return web.SecurityReportStatusData{}, false
	}
	today := time.Now().UTC().Format("2006-01-02")
	if lastUsed.Valid && lastUsed.String >= today {
		return web.SecurityReportStatusData{}, false
	}
	if consume {
		if err := service.options.Store.Write(request.Context(), func(tx *sql.Tx) error {
			result, err := tx.ExecContext(request.Context(), "UPDATE "+table+" SET token_last_used = ? WHERE tracking_id = ? AND token_hash = ? AND (token_last_used IS NULL OR token_last_used < ?)", today, trackingID, expectedHash, today)
			if err != nil {
				return err
			}
			rows, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if rows != 1 {
				return errors.New("security status token was already used")
			}
			return nil
		}); err != nil {
			return web.SecurityReportStatusData{}, false
		}
	}
	data := web.SecurityReportStatusData{TrackingID: trackingID, Status: status, Severity: severity, ResearcherComment: comment}
	if date.Valid {
		data.DisclosureDate = date.String
	}
	if cve.Valid {
		data.CVEID = cve.String
	}
	return data, true
}
func (service *Service) publicAbuseEmail(host string) string {
	email := service.resolveEmail("abuse", host)
	if email == "" {
		email = service.resolveEmail("general", host)
	}
	return email
}
func (service *Service) resolveEmail(role, host string) string {
	value, _ := nestedValue(service.values(), "contact", role, "email").(string)
	value = strings.ReplaceAll(strings.TrimSpace(value), "{fqdn}", host)
	if parsed, err := mail.ParseAddress(value); err == nil && parsed.Address == value {
		return value
	}
	return ""
}

func fieldsFor(reportType, host string) []web.ContactField {
	field := func(name, typ, key string, required bool, max int) web.ContactField {
		return web.ContactField{Name: name, Type: typ, LabelKey: "contact.field." + key, Required: required, MaxLength: max}
	}
	fields := []web.ContactField{field("name", "text", "name", true, 100), field("email", "email", "email", true, 254)}
	switch reportType {
	case "abuse":
		reason := field("reason", "select", "reason", true, 0)
		reason.Options = []web.ContactFieldOption{{Value: "illegal_content", LabelKey: "contact.reason.illegal_content"}, {Value: "terms_violation", LabelKey: "contact.reason.terms_violation"}, {Value: "harassment", LabelKey: "contact.reason.harassment"}, {Value: "malware_phishing", LabelKey: "contact.reason.malware_phishing"}, {Value: "other", LabelKey: "contact.reason.other"}}
		fields = append(fields, field("reported_url", "url", "reported_url", true, 2048), reason)
	case "dmca":
		fields = append(fields, field("reported_url", "url", "reported_url", true, 2048), field("copyrighted_work", "textarea", "copyrighted_work", true, 2000), field("good_faith", "checkbox", "good_faith", true, 0), field("accuracy", "checkbox", "accuracy", true, 0), field("signature", "text", "signature", true, 100))
	case "privacy":
		requestKind := field("request_kind", "select", "request_kind", true, 0)
		requestKind.Options = []web.ContactFieldOption{{Value: "access", LabelKey: "contact.privacy.access"}, {Value: "export", LabelKey: "contact.privacy.export"}, {Value: "deletion", LabelKey: "contact.privacy.deletion"}, {Value: "correction", LabelKey: "contact.privacy.correction"}, {Value: "opt_out", LabelKey: "contact.privacy.opt_out"}, {Value: "other", LabelKey: "contact.privacy.other"}}
		fields = append(fields, requestKind)
	}
	fields = append(fields, field("subject", "text", "subject", true, 200), field("message", "textarea", "message", true, 5000))
	_ = host
	return fields
}

func securityFields(securityID string, contexts ...map[string]string) []web.ContactField {
	contextValues := map[string]string{}
	if len(contexts) > 0 {
		contextValues = contexts[0]
	}
	field := func(name, typ, key string, required bool, maxLength int) web.ContactField {
		return web.ContactField{Name: name, Type: typ, LabelKey: "security.report.field." + key, Required: required, MaxLength: maxLength}
	}
	component := field("component", "select", "component", true, 255)
	component.Options = []web.ContactFieldOption{{Value: "auth", LabelKey: "security.report.component.auth"}, {Value: "api", LabelKey: "security.report.component.api"}, {Value: "frontend", LabelKey: "security.report.component.frontend"}, {Value: "cli", LabelKey: "security.report.component.cli"}, {Value: "other", LabelKey: "security.report.component.other"}}
	componentOther := field("component_other", "text", "component_other", false, 255)
	componentOther.RequiredWhen = "component=other"
	severity := field("severity", "select", "severity", true, 0)
	severity.Options = []web.ContactFieldOption{{Value: "critical", LabelKey: "security.report.severity.critical"}, {Value: "high", LabelKey: "security.report.severity.high"}, {Value: "medium", LabelKey: "security.report.severity.medium"}, {Value: "low", LabelKey: "security.report.severity.low"}, {Value: "informational", LabelKey: "security.report.severity.informational"}}
	credit := field("credit_preference", "select", "credit_preference", true, 0)
	credit.Options = []web.ContactFieldOption{{Value: "name", LabelKey: "security.report.credit.name"}, {Value: "handle", LabelKey: "security.report.credit.handle"}, {Value: "no", LabelKey: "security.report.credit.no"}, {Value: "anon", LabelKey: "security.report.credit.anon"}}
	creditHandle := field("credit_handle", "text", "credit_handle", false, 100)
	creditHandle.RequiredWhen = "credit_preference=handle"
	return []web.ContactField{
		field("name", "text", "name", true, 100), field("email", "email", "email", true, 254),
		field("researcher_gpg", "textarea", "researcher_gpg", false, 16384), component,
		componentOther, field("endpoint", "text", "endpoint", false, 2048), severity,
		field("vulnerability_summary", "text", "vulnerability_summary", true, 200),
		field("steps_to_reproduce", "textarea", "steps_to_reproduce", true, 10000), field("impact", "textarea", "impact", true, 5000),
		field("suggested_fix", "textarea", "suggested_fix", false, 5000), field("cve_requested", "checkbox", "cve_requested", false, 0),
		{Name: "disclosure_days", Type: "number", LabelKey: "security.report.field.disclosure_days", Value: "90", MaxLength: 3}, credit,
		creditHandle, field("coordinated_agreement", "checkbox", "coordinated_agreement", true, 0),
		{Name: "app_version", Type: "hidden", Value: contextValues["app_version"]},
		{Name: "commit_hash", Type: "hidden", Value: contextValues["commit_hash"]},
		{Name: "timestamp", Type: "hidden", Value: contextValues["timestamp"]},
		{Name: "request_user_agent", Type: "hidden", Value: contextValues["request_user_agent"]},
		{Name: "security_id", Type: "hidden", Value: securityID},
	}
}

func fieldDescriptor(name, typ string, required bool, max int) apiField {
	field := apiField{Name: name, Type: typ, Required: required}
	if max > 0 {
		field.MaxLength = intPointer(max)
	}
	return field
}

func securityAPIFields(securityID string, contexts ...map[string]string) []apiField {
	contextValues := map[string]string{}
	if len(contexts) > 0 {
		contextValues = contexts[0]
	}
	fields := []apiField{
		fieldDescriptor("name", "text", true, 100), fieldDescriptor("email", "email", true, 254),
		fieldDescriptor("researcher_gpg", "text", false, 16384), fieldDescriptor("component", "select", true, 255),
		fieldDescriptor("component_other", "text", false, 255), fieldDescriptor("endpoint", "text", false, 2048),
		fieldDescriptor("severity", "select", true, 0), fieldDescriptor("vulnerability_summary", "text", true, 200),
		fieldDescriptor("steps_to_reproduce", "textarea", true, 10000), fieldDescriptor("impact", "textarea", true, 5000),
		fieldDescriptor("suggested_fix", "textarea", false, 5000), fieldDescriptor("cve_requested", "checkbox", false, 0),
		fieldDescriptor("disclosure_days", "number", false, 0), fieldDescriptor("credit_preference", "select", true, 0),
		fieldDescriptor("credit_handle", "text", false, 100), fieldDescriptor("coordinated_agreement", "checkbox", true, 0),
	}
	fields[2].MaxLengthWhen = []maxLengthCondition{{Prefix: "https://", MaxLength: 2048}}
	fields[4].RequiredWhen = &requiredCondition{Field: "component", Equals: "other"}
	fields[14].RequiredWhen = &requiredCondition{Field: "credit_preference", Equals: "handle"}
	fields[3].Options = []string{"auth", "api", "frontend", "cli", "other"}
	fields[6].Options = []string{"critical", "high", "medium", "low", "informational"}
	fields[13].Options = []string{"name", "handle", "no", "anon"}
	fields[12].Value = "90"
	fields = append(fields,
		apiField{Name: "app_version", Type: "hidden", Value: contextValues["app_version"]},
		apiField{Name: "commit_hash", Type: "hidden", Value: contextValues["commit_hash"]},
		apiField{Name: "timestamp", Type: "hidden", Value: contextValues["timestamp"]},
		apiField{Name: "request_user_agent", Type: "hidden", Value: contextValues["request_user_agent"]},
		apiField{Name: "security_id", Type: "hidden", Value: securityID},
	)
	return fields
}

func validType(value string) bool { return value == "abuse" || value == "dmca" || value == "privacy" }

func invalidField(reportType string, values map[string]string) string {
	if reportType != "security" && !validType(reportType) {
		return "type"
	}
	required := []string{"name", "email"}
	if reportType == "security" {
		required = append(required, "security_id", "component", "severity", "vulnerability_summary", "steps_to_reproduce", "impact", "credit_preference", "coordinated_agreement")
	} else {
		required = append(required, "subject", "message")
		switch reportType {
		case "abuse":
			required = append(required, "reported_url", "reason")
		case "dmca":
			required = append(required, "reported_url", "copyrighted_work", "good_faith", "accuracy", "signature")
		case "privacy":
			required = append(required, "request_kind")
		}
	}
	for _, name := range required {
		if strings.TrimSpace(values[name]) == "" {
			return name
		}
	}
	allowed := map[string]bool{"type": true, "name": true, "email": true, "captcha_id": true, "captcha_answer": true, "captcha_response": true, "g-recaptcha-response": true, "h-captcha-response": true, "website": true, "form_token": true, "step": true, "review_token": true, "confirmed": true}
	if reportType == "security" {
		for _, name := range []string{"researcher_gpg", "component", "component_other", "endpoint", "severity", "vulnerability_summary", "steps_to_reproduce", "impact", "suggested_fix", "cve_requested", "disclosure_days", "credit_preference", "credit_handle", "coordinated_agreement", "security_id", "app_version", "commit_hash", "timestamp", "request_user_agent"} {
			allowed[name] = true
		}
	} else {
		for _, name := range []string{"subject", "message"} {
			allowed[name] = true
		}
		switch reportType {
		case "abuse":
			allowed["reported_url"], allowed["reason"] = true, true
		case "dmca":
			for _, name := range []string{"reported_url", "copyrighted_work", "good_faith", "accuracy", "signature"} {
				allowed[name] = true
			}
		case "privacy":
			allowed["request_kind"] = true
		}
	}
	for name := range values {
		if !allowed[name] {
			return name
		}
	}
	for _, name := range []string{"name", "email", "subject", "message", "reported_url", "copyrighted_work", "signature", "researcher_gpg", "component", "component_other", "endpoint", "vulnerability_summary", "steps_to_reproduce", "impact", "suggested_fix", "credit_handle"} {
		value := values[name]
		if !utf8.ValidString(value) {
			return name
		}
		for _, character := range value {
			if character == 0 || unicode.Is(unicode.Cf, character) {
				return name
			}
			if unicode.IsControl(character) {
				textarea := name == "message" || name == "copyrighted_work" || name == "steps_to_reproduce" || name == "impact" || name == "suggested_fix"
				if !textarea || character != '\n' && character != '\r' && character != '\t' {
					return name
				}
			}
		}
	}
	if reportType == "security" {
		if address, err := mail.ParseAddress(values["email"]); err != nil || address.Address != values["email"] {
			return "email"
		}
		for _, field := range []struct {
			name  string
			limit int
		}{{"name", 100}, {"email", 254}, {"researcher_gpg", 16384}, {"component", 255}, {"component_other", 255}, {"endpoint", 2048}, {"vulnerability_summary", 200}, {"steps_to_reproduce", 10000}, {"impact", 5000}, {"suggested_fix", 5000}, {"credit_handle", 100}} {
			if utf8.RuneCountInString(strings.TrimSpace(values[field.name])) > field.limit {
				return field.name
			}
		}
		if values["component"] == "other" && strings.TrimSpace(values["component_other"]) == "" {
			return "component_other"
		}
		if values["credit_preference"] == "handle" && strings.TrimSpace(values["credit_handle"]) == "" {
			return "credit_handle"
		}
		if values["severity"] != "critical" && values["severity"] != "high" && values["severity"] != "medium" && values["severity"] != "low" && values["severity"] != "informational" {
			return "severity"
		}
		if values["component"] != "auth" && values["component"] != "api" && values["component"] != "frontend" && values["component"] != "cli" && values["component"] != "other" {
			return "component"
		}
		if values["credit_preference"] != "name" && values["credit_preference"] != "handle" && values["credit_preference"] != "no" && values["credit_preference"] != "anon" {
			return "credit_preference"
		}
		if values["disclosure_days"] != "" {
			days, err := strconv.Atoi(values["disclosure_days"])
			if err != nil || days < 1 || days > 365 {
				return "disclosure_days"
			}
		}
		if strings.HasPrefix(strings.ToLower(values["researcher_gpg"]), "https://") && utf8.RuneCountInString(strings.TrimSpace(values["researcher_gpg"])) > 2048 {
			return "researcher_gpg"
		}
		if values["cve_requested"] != "" && values["cve_requested"] != "true" && values["cve_requested"] != "false" {
			return "cve_requested"
		}
		if values["coordinated_agreement"] != "true" {
			return "coordinated_agreement"
		}
	} else {
		if address, err := mail.ParseAddress(values["email"]); err != nil || address.Address != values["email"] {
			return "email"
		}
		for _, field := range []struct {
			name  string
			limit int
		}{{"name", 100}, {"email", 254}, {"subject", 200}, {"message", 5000}, {"reported_url", 2048}, {"copyrighted_work", 2000}, {"signature", 100}} {
			if utf8.RuneCountInString(strings.TrimSpace(values[field.name])) > field.limit {
				return field.name
			}
		}
		if reportType == "abuse" && !contains([]string{"illegal_content", "terms_violation", "harassment", "malware_phishing", "other"}, values["reason"]) {
			return "reason"
		}
		if reportType == "privacy" && !contains([]string{"access", "export", "deletion", "correction", "opt_out", "other"}, values["request_kind"]) {
			return "request_kind"
		}
		if reportType == "dmca" {
			if values["good_faith"] != "true" {
				return "good_faith"
			}
			if values["accuracy"] != "true" {
				return "accuracy"
			}
		}
	}
	return "form"
}

func validFields(reportType string, values map[string]string) bool {
	if reportType == "security" {
		allowed := map[string]bool{"type": true, "name": true, "email": true, "researcher_gpg": true, "component": true, "component_other": true, "endpoint": true, "severity": true, "vulnerability_summary": true, "steps_to_reproduce": true, "impact": true, "suggested_fix": true, "cve_requested": true, "disclosure_days": true, "credit_preference": true, "credit_handle": true, "coordinated_agreement": true, "security_id": true, "app_version": true, "commit_hash": true, "timestamp": true, "request_user_agent": true, "captcha_id": true, "captcha_answer": true, "captcha_response": true, "g-recaptcha-response": true, "h-captcha-response": true, "website": true, "form_token": true, "step": true, "review_token": true, "confirmed": true}
		for name := range values {
			if !allowed[name] {
				return false
			}
		}
		for _, name := range []string{"name", "email", "component", "severity", "vulnerability_summary", "steps_to_reproduce", "impact", "credit_preference", "coordinated_agreement"} {
			if strings.TrimSpace(values[name]) == "" {
				return false
			}
		}
		for _, field := range []struct {
			name  string
			limit int
		}{{"name", 100}, {"email", 254}, {"researcher_gpg", 16384}, {"component", 255}, {"component_other", 255}, {"endpoint", 2048}, {"vulnerability_summary", 200}, {"steps_to_reproduce", 10000}, {"impact", 5000}, {"suggested_fix", 5000}, {"credit_handle", 100}} {
			if utf8.RuneCountInString(strings.TrimSpace(values[field.name])) > field.limit {
				return false
			}
		}
		if strings.HasPrefix(strings.ToLower(values["researcher_gpg"]), "https://") && utf8.RuneCountInString(strings.TrimSpace(values["researcher_gpg"])) > 2048 {
			return false
		}
		for key, value := range values {
			if !utf8.ValidString(value) {
				return false
			}
			for _, character := range value {
				if character == 0 || unicode.Is(unicode.Cf, character) {
					return false
				}
				if unicode.IsControl(character) {
					allowedTextareaControl := (key == "steps_to_reproduce" || key == "impact" || key == "suggested_fix") && (character == '\n' || character == '\r' || character == '\t')
					if !allowedTextareaControl {
						return false
					}
				}
			}
		}
		if values["component"] != "auth" && values["component"] != "api" && values["component"] != "frontend" && values["component"] != "cli" && values["component"] != "other" {
			return false
		}
		if values["cve_requested"] != "" && values["cve_requested"] != "true" && values["cve_requested"] != "false" {
			return false
		}
		address, err := mail.ParseAddress(values["email"])
		if err != nil || address.Address != values["email"] || !contains([]string{"critical", "high", "medium", "low", "informational"}, values["severity"]) || !contains([]string{"name", "handle", "no", "anon"}, values["credit_preference"]) {
			return false
		}
		if values["component"] == "other" && strings.TrimSpace(values["component_other"]) == "" {
			return false
		}
		if values["credit_preference"] == "handle" && strings.TrimSpace(values["credit_handle"]) == "" {
			return false
		}
		if values["coordinated_agreement"] != "true" {
			return false
		}
		if values["disclosure_days"] != "" {
			days, err := strconv.Atoi(values["disclosure_days"])
			if err != nil || days < 1 || days > 365 {
				return false
			}
		}
		return true
	}
	allowed := map[string]bool{"type": true, "name": true, "email": true, "subject": true, "message": true, "reported_url": reportType == "abuse" || reportType == "dmca", "reason": reportType == "abuse", "copyrighted_work": reportType == "dmca", "good_faith": reportType == "dmca", "accuracy": reportType == "dmca", "signature": reportType == "dmca", "request_kind": reportType == "privacy", "captcha_id": true, "captcha_answer": true, "captcha_response": true, "g-recaptcha-response": true, "h-captcha-response": true, "website": true, "form_token": true, "step": true, "review_token": true, "confirmed": true}
	for name := range values {
		if !allowed[name] {
			return false
		}
	}
	for _, name := range []string{"name", "email", "subject", "message"} {
		if strings.TrimSpace(values[name]) == "" {
			return false
		}
	}
	if utf8.RuneCountInString(strings.TrimSpace(values["name"])) > 100 || utf8.RuneCountInString(strings.TrimSpace(values["email"])) > 254 || utf8.RuneCountInString(strings.TrimSpace(values["subject"])) > 200 || utf8.RuneCountInString(strings.TrimSpace(values["message"])) > 5000 || utf8.RuneCountInString(strings.TrimSpace(values["reported_url"])) > 2048 || utf8.RuneCountInString(strings.TrimSpace(values["copyrighted_work"])) > 2000 || utf8.RuneCountInString(strings.TrimSpace(values["signature"])) > 100 {
		return false
	}
	if strings.ContainsAny(values["name"]+values["email"]+values["subject"], "\r\n\x00") {
		return false
	}
	address, err := mail.ParseAddress(values["email"])
	if err != nil || address.Address != values["email"] {
		return false
	}
	if reportType == "abuse" && (values["reported_url"] == "" || !contains([]string{"illegal_content", "terms_violation", "harassment", "malware_phishing", "other"}, values["reason"])) {
		return false
	}
	if reportType == "dmca" && (values["reported_url"] == "" || values["copyrighted_work"] == "" || values["good_faith"] != "true" || values["accuracy"] != "true" || values["signature"] == "") {
		return false
	}
	if reportType == "privacy" && !contains([]string{"access", "export", "deletion", "correction", "opt_out", "other"}, values["request_kind"]) {
		return false
	}
	for key, value := range values {
		if !utf8.ValidString(value) {
			return false
		}
		for _, character := range value {
			if character == 0 || unicode.Is(unicode.Cf, character) {
				return false
			}
			if unicode.IsControl(character) {
				if key == "name" || key == "email" || key == "subject" {
					return false
				}
				allowedTextareaControl := (key == "message" || key == "copyrighted_work") && (character == '\n' || character == '\r' || character == '\t')
				if !allowedTextareaControl {
					return false
				}
			}
		}
	}
	return true
}

func contains(values []string, sought string) bool {
	for _, value := range values {
		if value == sought {
			return true
		}
	}
	return false
}

func (service *Service) validContent(request *http.Request, reportType string, values map[string]string, host string) bool {
	return service.contentFailureField(request, reportType, values, host) == ""
}

func (service *Service) contentFailureField(request *http.Request, reportType string, values map[string]string, host string) string {
	if reportType == "security" {
		return ""
	}
	linkCount := 0
	for key, value := range values {
		if key == "website" || key == "captcha_answer" || key == "captcha_id" || key == "form_token" || key == "review_token" || key == "step" || key == "confirmed" {
			continue
		}
		lower := strings.ToLower(value)
		decoded := html.UnescapeString(value)
		if strings.ContainsAny(decoded, "<>") || strings.Contains(lower, "[url") || strings.Contains(lower, "[img") || strings.Contains(lower, "[b]") || strings.Contains(lower, "[/") {
			return key
		}
		text := contactEmailPattern.ReplaceAllString(value, "")
		links := contactLinkPattern.FindAllString(text, -1)
		linkCount += len(links)
		if linkCount > 10 || ((key == "name" || key == "subject") && len(links) > 0) {
			return key
		}
		for _, link := range links {
			candidate := link
			if strings.HasPrefix(strings.ToLower(candidate), "www.") {
				candidate = "https://" + candidate
			}
			if !strings.Contains(candidate, "://") {
				candidate = "https://" + candidate
			}
			parsed, err := url.Parse(candidate)
			if err != nil || !service.hostAllowed(parsed.Hostname(), host) {
				return key
			}
		}
	}
	for _, key := range []string{"reported_url"} {
		if values[key] == "" {
			continue
		}
		parsed, err := url.Parse(values[key])
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || (host != "" && !strings.EqualFold(parsed.Hostname(), host)) {
			return key
		}
		if parsed.Path == "" || parsed.Path == "/" || parsed.Path == "/server/contact" || strings.HasPrefix(parsed.Path, "/api/") {
			return key
		}
		if reportType == "abuse" || reportType == "dmca" {
			if service.options.RouteExists == nil || !service.options.RouteExists(request, parsed.Path) {
				return key
			}
		}
	}
	return ""
}

func (service *Service) contentFailureReason(values map[string]string) string {
	for key, value := range values {
		if key == "website" || key == "captcha_answer" || key == "captcha_id" || key == "form_token" || key == "review_token" || key == "step" || key == "confirmed" {
			continue
		}
		lower := strings.ToLower(value)
		if strings.ContainsAny(html.UnescapeString(value), "<>") || strings.Contains(lower, "[url") || strings.Contains(lower, "[img") || strings.Contains(lower, "[b]") || strings.Contains(lower, "[/") {
			return "markup"
		}
	}
	return "content"
}

func (service *Service) hostAllowed(candidate, requestHost string) bool {
	if candidate == "" {
		return false
	}
	if requestHost != "" && strings.EqualFold(strings.TrimSuffix(candidate, "."), strings.TrimSuffix(requestHost, ".")) {
		return true
	}
	if service.options.AllowedHosts != nil {
		for _, configured := range service.options.AllowedHosts() {
			if strings.EqualFold(strings.TrimSpace(configured), candidate) {
				return true
			}
		}
	}
	return false
}

func normalizedFields(values map[string]string) string {
	keys := []string{"type", "name", "email", "reported_url", "reason", "copyrighted_work", "good_faith", "accuracy", "signature", "request_kind", "subject", "message", "security_id", "researcher_gpg", "component", "component_other", "endpoint", "severity", "vulnerability_summary", "steps_to_reproduce", "impact", "suggested_fix", "cve_requested", "disclosure_days", "credit_preference", "credit_handle", "coordinated_agreement", "app_version", "commit_hash", "timestamp", "request_user_agent"}
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		value := strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(values[key])), " "))
		parts = append(parts, key+"="+value)
	}
	return strings.Join(parts, "\n")
}
func formValues(form url.Values) map[string]string {
	values := make(map[string]string, len(form))
	for key := range form {
		values[key] = form.Get(key)
	}
	return values
}
func sameOrigin(request *http.Request) bool {
	fetchSite := strings.TrimSpace(request.Header.Get("Sec-Fetch-Site"))
	if fetchSite != "" && fetchSite != "same-origin" {
		return false
	}
	source := request.Header.Get("Origin")
	if source == "" {
		source = request.Header.Get("Referer")
	}
	if source == "" {
		return fetchSite == "same-origin"
	}
	parsed, err := url.Parse(source)
	if err != nil || parsed.Host == "" || !strings.EqualFold(parsed.Host, request.Host) || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return false
	}
	expectedScheme := request.URL.Scheme
	if request.TLS != nil {
		expectedScheme = "https"
	}
	return expectedScheme == "" || strings.EqualFold(parsed.Scheme, expectedScheme)
}
func captchaJSON(captcha web.CaptchaData) map[string]any {
	data := map[string]any{"provider": captcha.Provider}
	if captcha.Provider == "simple" {
		data["captcha_id"], data["question"] = captcha.ID, captcha.Question
	} else {
		data["site_key"] = captcha.SiteKey
		data["fallback"] = map[string]string{"provider": captcha.FallbackProvider, "captcha_id": captcha.FallbackID, "question": captcha.FallbackQuestion}
	}
	return data
}
func apiFields() []apiField {
	fields := []apiField{fieldDescriptor("name", "text", true, 100), fieldDescriptor("email", "email", true, 254), fieldDescriptor("subject", "text", true, 200), fieldDescriptor("message", "textarea", true, 5000), fieldDescriptor("reported_url", "url", false, 2048), fieldDescriptor("reason", "select", false, 0), fieldDescriptor("copyrighted_work", "textarea", false, 2000), fieldDescriptor("good_faith", "checkbox", false, 0), fieldDescriptor("accuracy", "checkbox", false, 0), fieldDescriptor("signature", "text", false, 100), fieldDescriptor("request_kind", "select", false, 0)}
	fields[4].RequiredWhen = &requiredCondition{Field: "type", In: []string{"abuse", "dmca"}}
	fields[5].RequiredWhen = &requiredCondition{Field: "type", Equals: "abuse"}
	fields[5].Options = []string{"illegal_content", "terms_violation", "harassment", "malware_phishing", "other"}
	for _, index := range []int{6, 7, 8, 9} {
		fields[index].RequiredWhen = &requiredCondition{Field: "type", Equals: "dmca"}
	}
	fields[10].RequiredWhen = &requiredCondition{Field: "type", Equals: "privacy"}
	fields[10].Options = []string{"access", "export", "deletion", "correction", "opt_out", "other"}
	return fields
}
func nestedValue(values map[string]any, keys ...string) any {
	var current any = values
	for _, key := range keys {
		next, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = next[key]
	}
	return current
}

func (service *Service) htmlError(writer http.ResponseWriter, request *http.Request, _ int, field string) {
	values := formValues(request.PostForm)
	typeName := values["type"]
	securityID := values["security_id"]
	securityMode := service.validSecurityID(securityID)
	if securityMode {
		typeName = "security"
	} else if !validType(typeName) {
		typeName = ""
	}
	values["type"] = typeName
	flag := ""
	if values["website"] != "" {
		flag = "d"
	}
	if field == "review" && validFields(typeName, values) {
		freshReview, err := service.tokens.IssueReview(normalizedFields(values), flag)
		if err == nil {
			values["review_token"] = freshReview
			service.storePending(values, flag, "review")
			target := "/server/contact?type=" + url.QueryEscape(typeName) + "&review=" + url.QueryEscape(freshReview)
			http.Redirect(writer, request, target, http.StatusSeeOther)
			return
		}
	}
	delete(values, "captcha_answer")
	delete(values, "captcha_response")
	delete(values, "g-recaptcha-response")
	delete(values, "h-captcha-response")
	delete(values, "captcha_id")
	delete(values, "review_token")
	delete(values, "step")
	delete(values, "confirmed")
	delete(values, "form_token")
	freshForm, err := service.tokens.IssueForm()
	if err == nil {
		values["form_token"] = freshForm
	}
	var tokenBytes [16]byte
	if _, err = rand.Read(tokenBytes[:]); err == nil {
		token := hex.EncodeToString(tokenBytes[:])
		if service.storeError(token, values, field, request) {
			target := "/server/contact?type=" + url.QueryEscape(typeName) + "&error_token=" + token
			if securityMode {
				target += "&security_id=" + url.QueryEscape(securityID)
			}
			http.Redirect(writer, request, target, http.StatusSeeOther)
			return
		}
	}
	target := "/server/contact?type=" + url.QueryEscape(typeName) + "&error=" + url.QueryEscape(field)
	if securityMode {
		target += "&security_id=" + url.QueryEscape(securityID)
	}
	http.Redirect(writer, request, target, http.StatusSeeOther)
}

func (service *Service) storeError(token string, values map[string]string, field string, request *http.Request) bool {
	cookie, err := request.Cookie("csrf_token")
	if err != nil || cookie.Value == "" {
		return false
	}
	copyValues := make(map[string]string, len(values))
	for key, value := range values {
		copyValues[key] = value
	}
	digest := sha256.Sum256([]byte(cookie.Value))
	service.mu.Lock()
	defer service.mu.Unlock()
	service.prunePending(time.Now())
	if len(service.pending) >= 10000 {
		var oldest string
		var oldestTime time.Time
		for key, pending := range service.pending {
			if oldest == "" || pending.expires.Before(oldestTime) {
				oldest, oldestTime = key, pending.expires
			}
		}
		delete(service.pending, oldest)
	}
	service.pending[token] = pendingForm{values: copyValues, errorField: field, csrfDigest: hex.EncodeToString(digest[:]), expires: time.Now().Add(reviewMaximumAge)}
	return true
}

func (service *Service) takeError(token string, request *http.Request) (pendingForm, bool) {
	cookie, err := request.Cookie("csrf_token")
	if err != nil || cookie.Value == "" {
		return pendingForm{}, false
	}
	digest := sha256.Sum256([]byte(cookie.Value))
	actual := hex.EncodeToString(digest[:])
	service.mu.Lock()
	defer service.mu.Unlock()
	service.prunePending(time.Now())
	pending, ok := service.pending[token]
	if !ok || pending.errorField == "" || subtle.ConstantTimeCompare([]byte(pending.csrfDigest), []byte(actual)) != 1 {
		return pendingForm{}, false
	}
	delete(service.pending, token)
	return pending, true
}

func (service *Service) storePending(values map[string]string, flag string, errorFields ...string) {
	copyValues := make(map[string]string, len(values))
	for key, value := range values {
		copyValues[key] = value
	}
	token := values["review_token"]
	if token == "" {
		token, _ = service.tokens.IssueReview(normalizedFields(values), flag)
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	service.prunePending(time.Now())
	errorField := ""
	if len(errorFields) > 0 {
		errorField = errorFields[0]
	}
	service.pending[token] = pendingForm{values: copyValues, flag: flag, errorField: errorField, expires: time.Now().Add(reviewMaximumAge)}
	values["review_token"] = token
}

func (service *Service) getPending(token string) (pendingForm, bool) {
	service.mu.Lock()
	defer service.mu.Unlock()
	service.prunePending(time.Now())
	pending, ok := service.pending[token]
	return pending, ok
}

func (service *Service) prunePending(now time.Time) {
	for token, pending := range service.pending {
		if now.After(pending.expires) {
			delete(service.pending, token)
		}
	}
}

func (service *Service) strike(request *http.Request) {
	address := geoip.ClientAddress(request).String()
	now := time.Now()
	service.mu.Lock()
	defer service.mu.Unlock()
	service.strikes[address] = recent(service.strikes[address], now.Add(-time.Hour))
	service.strikes[address] = append(service.strikes[address], now)
	if len(service.strikes[address]) >= 3 {
		service.banned[address] = now.Add(24 * time.Hour)
	}
}

func (service *Service) rateCheck(request *http.Request, email string, count bool) (int, string) {
	address := geoip.ClientAddress(request).String()
	now := time.Now()
	window := now.Add(-time.Hour)
	service.mu.Lock()
	defer service.mu.Unlock()
	if until := service.banned[address]; until.After(now) {
		return max(1, int(time.Until(until).Seconds())), "banned"
	}
	if !service.banned[address].IsZero() {
		delete(service.banned, address)
	}
	byIP := recent(service.acceptedByIP[address], window)
	byEmail := recent(service.acceptedByEmail[strings.ToLower(email)], window)
	global := recent(service.acceptedGlobal, window)
	if len(byIP) >= 5 {
		return 60, "rate_ip"
	}
	if len(byEmail) >= 3 {
		return 60, "rate_email"
	}
	if len(global) >= 60 {
		return 60, "rate_global"
	}
	if count {
		service.acceptedByIP[address] = append(byIP, now)
		service.acceptedByEmail[strings.ToLower(email)] = append(byEmail, now)
		service.acceptedGlobal = append(global, now)
	}
	return 0, ""
}

func recent(values []time.Time, since time.Time) []time.Time {
	kept := values[:0]
	for _, value := range values {
		if !value.Before(since) {
			kept = append(kept, value)
		}
	}
	return kept
}

func (service *Service) duplicateKey(values map[string]string) string {
	parts := []string{strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(values["email"])), " ")), strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(values["subject"])), " ")), strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(values["message"])), " "))}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(parts, "\x00"))))
}

func (service *Service) isDuplicate(values map[string]string) bool {
	key := service.duplicateKey(values)
	now := time.Now()
	service.mu.Lock()
	defer service.mu.Unlock()
	for existing, expires := range service.duplicates {
		if !expires.After(now) {
			delete(service.duplicates, existing)
		}
	}
	expires, exists := service.duplicates[key]
	return exists && expires.After(now)
}

func (service *Service) rememberDuplicate(values map[string]string) {
	service.mu.Lock()
	defer service.mu.Unlock()
	if len(service.duplicates) >= 10000 {
		var oldest string
		var oldestTime time.Time
		for key, expires := range service.duplicates {
			if oldest == "" || expires.Before(oldestTime) {
				oldest, oldestTime = key, expires
			}
		}
		delete(service.duplicates, oldest)
	}
	service.duplicates[service.duplicateKey(values)] = time.Now().Add(24 * time.Hour)
}

func (service *Service) sendSMTP(ctx context.Context, recipient, replyTo, subject string, values map[string]string, reportType string) error {
	body := fmt.Sprintf("Type: %s\nName: %s\nEmail: %s\nReported URL: %s\nReason: %s\nCopyrighted work: %s\nGood-faith statement: %s\nAccuracy statement: %s\nSignature: %s\nRequest kind: %s\nSubject: %s\n\n%s\n", reportType, values["name"], values["email"], values["reported_url"], values["reason"], values["copyrighted_work"], values["good_faith"], values["accuracy"], values["signature"], values["request_kind"], values["subject"], values["message"])
	return service.sendSMTPText(ctx, recipient, replyTo, subject, body)
}

func (service *Service) sendSMTPText(ctx context.Context, recipient, replyTo, subject, body string) error {
	return sendSMTPTextWithRuntime(service.values(), ctx, recipient, replyTo, subject, body, service.options.SMTPRuntime)
}

func sendSMTPText(settings map[string]any, ctx context.Context, recipient, replyTo, subject, body string) error {
	return sendSMTPTextWithRuntime(settings, ctx, recipient, replyTo, subject, body, nil)
}

// SendTestNotice delivers a synchronous test message to the requested address.
func SendTestNotice(ctx context.Context, settings map[string]any, recipient, subject, body string, runtime *SMTPRuntime) error {
	replyTo, _ := nestedValue(settings, "notify", "email", "reply_to").(string)
	return sendSMTPTextWithRuntime(settings, ctx, recipient, strings.TrimSpace(replyTo), subject, body, runtime)
}

func sendSMTPTextWithRuntime(settings map[string]any, ctx context.Context, recipient, replyTo, subject, body string, runtime *SMTPRuntime) error {
	if runtime != nil && !runtime.AvailableFor(settings) {
		return errors.New("SMTP transport is unavailable")
	}
	host, port := smtpEndpoint(settings, runtime)
	from, _ := nestedValue(settings, "notify", "email", "from", "address").(string)
	fromName, _ := nestedValue(settings, "notify", "email", "from", "name").(string)
	username, _ := nestedValue(settings, "notify", "email", "smtp", "user").(string)
	password, _ := nestedValue(settings, "notify", "email", "smtp", "password").(string)
	if strings.TrimSpace(host) == "" || strings.TrimSpace(from) == "" || strings.ContainsAny(fromName, "\r\n") {
		return errors.New("SMTP sender is not configured")
	}
	fromAddress, err := mail.ParseAddress(strings.TrimSpace(from))
	if err != nil || fromAddress.Address != strings.TrimSpace(from) {
		return errors.New("SMTP sender is invalid")
	}
	recipientAddress, err := mail.ParseAddress(recipient)
	if err != nil || recipientAddress.Address != recipient || strings.ContainsAny(recipient, "\r\n") {
		return errors.New("contact recipient is invalid")
	}
	if replyTo != "" {
		replyAddress, err := mail.ParseAddress(replyTo)
		if err != nil || replyAddress.Address != replyTo || strings.ContainsAny(replyTo, "\r\n") {
			return errors.New("contact reply address is invalid")
		}
	}
	if strings.TrimSpace(subject) == "" || strings.ContainsAny(subject, "\r\n") || strings.TrimSpace(body) == "" {
		return errors.New("contact mail subject and plain-text body are required")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	message, err := buildSMTPMessage(settings, recipient, replyTo, subject, body, "", nil, from, fromName)
	if err != nil {
		return err
	}
	return sendSMTPMessage(settings, ctx, recipient, from, host, port, username, password, message)
}

func sendSMTPAttachmentWithRuntime(settings map[string]any, ctx context.Context, recipient, subject, notice, filename string, attachment []byte, runtime *SMTPRuntime) error {
	if runtime != nil && !runtime.AvailableFor(settings) {
		return errors.New("SMTP transport is unavailable")
	}
	if strings.TrimSpace(notice) == "" || strings.ContainsAny(subject, "\r\n") || strings.TrimSpace(subject) == "" {
		return errors.New("contact mail subject and plain-text body are required")
	}
	alternativeBoundary, alternativeBody, err := buildSMTPAlternativeBody(notice)
	if err != nil {
		return err
	}
	boundary := "casai-" + strconv.FormatInt(time.Now().UnixNano(), 16)
	var body strings.Builder
	writer := multipart.NewWriter(&body)
	if err := writer.SetBoundary(boundary); err != nil {
		return err
	}
	part, err := writer.CreatePart(map[string][]string{"Content-Type": {"multipart/alternative; boundary=\"" + alternativeBoundary + "\""}})
	if err != nil {
		return err
	}
	if _, err := io.WriteString(part, alternativeBody); err != nil {
		return err
	}
	part, err = writer.CreatePart(map[string][]string{"Content-Type": {"application/octet-stream"}, "Content-Disposition": {"attachment; filename=\"" + filename + "\""}, "Content-Transfer-Encoding": {"base64"}})
	if err != nil {
		return err
	}
	encoded := base64.StdEncoding.EncodeToString(attachment)
	for start := 0; start < len(encoded); start += 76 {
		end := min(start+76, len(encoded))
		if _, err := io.WriteString(part, encoded[start:end]+"\r\n"); err != nil {
			return err
		}
	}
	if err := writer.Close(); err != nil {
		return err
	}
	host, port := smtpEndpoint(settings, runtime)
	from, _ := nestedValue(settings, "notify", "email", "from", "address").(string)
	fromName, _ := nestedValue(settings, "notify", "email", "from", "name").(string)
	username, _ := nestedValue(settings, "notify", "email", "smtp", "user").(string)
	password, _ := nestedValue(settings, "notify", "email", "smtp", "password").(string)
	if strings.TrimSpace(host) == "" || strings.TrimSpace(from) == "" || strings.ContainsAny(fromName, "\r\n") {
		return errors.New("SMTP sender is not configured")
	}
	fromAddress, err := mail.ParseAddress(strings.TrimSpace(from))
	if err != nil || fromAddress.Address != strings.TrimSpace(from) {
		return errors.New("SMTP sender is invalid")
	}
	recipientAddress, err := mail.ParseAddress(recipient)
	if err != nil || recipientAddress.Address != recipient || strings.ContainsAny(recipient, "\r\n") {
		return errors.New("contact recipient is invalid")
	}
	message, err := buildSMTPMessage(settings, recipient, "", subject, notice, "multipart/mixed; boundary=\""+boundary+"\"", []byte(body.String()), from, fromName)
	if err != nil {
		return err
	}
	return sendSMTPMessage(settings, ctx, recipient, from, host, port, username, password, message)
}

func buildSMTPMessage(settings map[string]any, recipient, replyTo, subject, plainBody, contentType string, body []byte, from, fromName string) ([]byte, error) {
	if strings.TrimSpace(subject) == "" || strings.ContainsAny(subject, "\r\n") || strings.TrimSpace(plainBody) == "" || strings.ContainsAny(fromName, "\r\n") {
		return nil, errors.New("SMTP message headers and plain-text body are required")
	}
	fromAddress, err := mail.ParseAddress(strings.TrimSpace(from))
	if err != nil || fromAddress.Address != strings.TrimSpace(from) {
		return nil, errors.New("SMTP sender is invalid")
	}
	toAddress, err := mail.ParseAddress(recipient)
	if err != nil || toAddress.Address != recipient || strings.ContainsAny(recipient, "\r\n") {
		return nil, errors.New("SMTP recipient is invalid")
	}
	formattedFrom := (&mail.Address{Name: fromName, Address: from}).String()
	replyHeader := ""
	if replyTo != "" {
		address, parseErr := mail.ParseAddress(replyTo)
		if parseErr != nil || address.Address != replyTo || strings.ContainsAny(replyTo, "\r\n") {
			return nil, errors.New("SMTP reply address is invalid")
		}
		replyHeader = "Reply-To: " + address.String() + "\r\n"
	}
	fqdn := fromAddress.Address[strings.LastIndex(fromAddress.Address, "@")+1:]
	if !validSMTPDomain(fqdn) {
		return nil, errors.New("SMTP message FQDN is invalid")
	}
	var messageID [16]byte
	if _, err := rand.Read(messageID[:]); err != nil {
		return nil, errors.New("could not create SMTP message ID")
	}
	encodedSubject := encodeRFC2047Subject(subject)
	for _, header := range []string{formattedFrom, recipient, encodedSubject, fqdn} {
		if strings.ContainsAny(header, "\r\n") || len(header) > 900 {
			return nil, errors.New("SMTP message header is invalid or too long")
		}
	}
	if contentType == "" {
		boundary, alternativeBody, err := buildSMTPAlternativeBody(plainBody)
		if err != nil {
			return nil, err
		}
		contentType = "multipart/alternative; boundary=\"" + boundary + "\""
		body = []byte(alternativeBody)
	}
	if len(body) == 0 {
		return nil, errors.New("SMTP message body is empty")
	}
	date := time.Now().Format("Mon, 02 Jan 2006 15:04:05 -0700")
	var message strings.Builder
	message.WriteString("From: " + formattedFrom + "\r\n")
	message.WriteString("To: " + recipient + "\r\n")
	message.WriteString(replyHeader)
	message.WriteString(foldSMTPHeader("Subject", encodedSubject))
	message.WriteString("Date: " + date + "\r\n")
	message.WriteString("Message-ID: <" + hex.EncodeToString(messageID[:]) + "@" + fqdn + ">\r\n")
	message.WriteString("MIME-Version: 1.0\r\nAuto-Submitted: auto-generated\r\nContent-Type: " + contentType + "\r\n\r\n")
	message.Write(body)
	return []byte(message.String()), nil
}

func buildSMTPAlternativeBody(plainBody string) (string, string, error) {
	if strings.TrimSpace(plainBody) == "" {
		return "", "", errors.New("SMTP plain-text body is empty")
	}
	var randomBoundary [12]byte
	if _, err := rand.Read(randomBoundary[:]); err != nil {
		return "", "", errors.New("could not create SMTP MIME boundary")
	}
	boundary := "casai-alt-" + hex.EncodeToString(randomBoundary[:])
	var body strings.Builder
	writer := multipart.NewWriter(&body)
	if err := writer.SetBoundary(boundary); err != nil {
		return "", "", err
	}
	for _, part := range []struct {
		contentType string
		content     string
	}{
		{"text/plain; charset=UTF-8", plainBody},
		{"text/html; charset=UTF-8", "<!doctype html><html><body><pre>" + html.EscapeString(plainBody) + "</pre></body></html>"},
	} {
		encoded, err := writer.CreatePart(map[string][]string{"Content-Type": {part.contentType}, "Content-Transfer-Encoding": {"base64"}})
		if err != nil {
			return "", "", err
		}
		payload := base64.StdEncoding.EncodeToString([]byte(part.content))
		for start := 0; start < len(payload); start += 76 {
			end := min(start+76, len(payload))
			if _, err := io.WriteString(encoded, payload[start:end]+"\r\n"); err != nil {
				return "", "", err
			}
		}
	}
	if err := writer.Close(); err != nil {
		return "", "", err
	}
	return boundary, body.String(), nil
}

func validSMTPDomain(domain string) bool {
	if len(domain) < 1 || len(domain) > 253 || strings.ContainsAny(domain, " \t\r\n") {
		return false
	}
	for _, label := range strings.Split(domain, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, char := range label {
			validCharacter := char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '-'
			if !validCharacter {
				return false
			}
		}
	}
	return true
}

func encodeRFC2047Subject(subject string) string {
	if isASCII(subject) {
		return subject
	}
	var chunks []string
	var current strings.Builder
	for _, character := range subject {
		if current.Len()+len(string(character)) > 24 {
			chunks = append(chunks, mime.QEncoding.Encode("UTF-8", current.String()))
			current.Reset()
		}
		current.WriteRune(character)
	}
	if current.Len() > 0 {
		chunks = append(chunks, mime.QEncoding.Encode("UTF-8", current.String()))
	}
	return strings.Join(chunks, " ")
}

func isASCII(value string) bool {
	for _, character := range value {
		if character > 0x7e || character < 0x20 {
			return false
		}
	}
	return true
}

func foldSMTPHeader(name, value string) string {
	const lineLimit = 78
	var header strings.Builder
	line := name + ":"
	for _, word := range strings.Fields(value) {
		separator := " "
		if len(line)+len(separator)+len(word) > lineLimit && line != name+":" {
			header.WriteString(line + "\r\n")
			line = " " + word
			continue
		}
		line += separator + word
	}
	header.WriteString(line + "\r\n")
	return header.String()
}

func smtpEndpoint(settings map[string]any, runtime *SMTPRuntime) (string, string) {
	if runtime != nil {
		return runtime.endpoint(settings)
	}
	host, _ := nestedValue(settings, "notify", "email", "smtp", "host").(string)
	port := "587"
	if configured := nestedValue(settings, "notify", "email", "smtp", "port"); configured != nil && fmt.Sprint(configured) != "" {
		port = fmt.Sprint(configured)
	}
	return host, port
}

func sendSMTPMessage(settings map[string]any, ctx context.Context, recipient, from, host, port, username, password string, message []byte) error {
	var auth smtp.Auth
	if username != "" {
		auth = smtp.PlainAuth("", username, password, host)
	}
	address := net.JoinHostPort(host, port)
	mode, _ := nestedValue(settings, "notify", "email", "smtp", "tls", "mode").(string)
	mode = strings.ToLower(strings.TrimSpace(mode))
	configuredHost, _ := nestedValue(settings, "notify", "email", "smtp", "host").(string)
	configuredPrivateIP := strings.TrimSpace(configuredHost) != "" && strings.TrimSpace(configuredHost) == host
	if ctx == nil {
		return errors.New("contact mail context is required")
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	connection, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return errors.New("could not connect to contact mail server")
	}
	defer func() { _ = connection.Close() }()
	deadline := time.Now().Add(10 * time.Second)
	if contextDeadline, ok := ctx.Deadline(); ok && contextDeadline.Before(deadline) {
		deadline = contextDeadline
	}
	if err := connection.SetDeadline(deadline); err != nil {
		return errors.New("could not set contact mail session deadline")
	}
	stopOnCancel := context.AfterFunc(ctx, func() { _ = connection.Close() })
	defer stopOnCancel()
	implicitTLS := mode == "tls" || mode == "auto" && port == "465"
	if implicitTLS {
		tlsConnection := tls.Client(connection, smtpTLSConfig(host, configuredPrivateIP))
		if err := tlsConnection.HandshakeContext(ctx); err != nil {
			return errors.New("contact mail TLS negotiation failed")
		}
		connection = tlsConnection
	}
	client, err := smtp.NewClient(connection, host)
	if err != nil {
		return errors.New("could not start contact mail session")
	}
	defer func() { _ = client.Close() }()
	tlsEstablished := implicitTLS
	if mode == "starttls" || mode == "auto" && port != "465" {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(smtpTLSConfig(host, configuredPrivateIP)); err != nil {
				return errors.New("contact mail TLS negotiation failed")
			}
			tlsEstablished = true
		} else if mode == "starttls" {
			return errors.New("contact mail server does not support required TLS")
		}
	}
	if auth != nil {
		if mode == "auto" && !tlsEstablished {
			return errors.New("contact mail authentication requires TLS")
		}
		if ok, _ := client.Extension("AUTH"); !ok {
			return errors.New("contact mail server does not support configured authentication")
		}
		if err := client.Auth(auth); err != nil {
			return errors.New("contact mail authentication failed")
		}
	}
	if err := client.Mail(from); err != nil {
		return errors.New("contact mail sender was rejected")
	}
	if err := client.Rcpt(recipient); err != nil {
		return errors.New("contact mail recipient was rejected")
	}
	writer, err := client.Data()
	if err != nil {
		return errors.New("contact mail message was rejected")
	}
	if _, err := writer.Write(message); err != nil {
		_ = writer.Close()
		return errors.New("contact mail message delivery failed")
	}
	if err := writer.Close(); err != nil {
		return errors.New("contact mail message delivery failed")
	}
	return client.Quit()
}
