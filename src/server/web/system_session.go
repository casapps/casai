package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/casapps/casai/src/common/i18n"
	"github.com/casapps/casai/src/server/api"
	"github.com/casapps/casai/src/server/auth"
)

const (
	systemSessionCookieName = "casai_user_session"
	systemSessionSecretSize = 32
	maxSystemLoginBodyBytes = 16 << 10
)

var (
	ErrSystemSessionUnavailable = errors.New("system session service unavailable")
	ErrSystemSessionInvalid     = errors.New("system session is invalid")
)

// SystemSessionIdentity is the broker-derived identity bound to a browser
// session. RelayID is opaque and must not be accepted from a request field.
type SystemSessionIdentity struct {
	Username        string
	UID             string
	TokenGeneration uint64
	RelayID         string
}

// SystemSessionRecord contains only hashes and broker-derived identity data.
// Stores must key sessions by SessionHash and must never persist raw cookies or
// raw system-user tokens.
type SystemSessionRecord struct {
	SessionHash     []byte
	TokenHash       []byte
	Username        string
	UID             string
	TokenGeneration uint64
	RelayID         string
	CreatedAt       time.Time
	LastActivityAt  time.Time
	ExpiresAt       time.Time
}

// SystemSessionActivity is a coalesced last-activity update for the database
// store's normal hot-counter flush transaction.
type SystemSessionActivity struct {
	SessionHash    []byte
	LastActivityAt time.Time
}

// SystemSessionStore is the durable server-side session store. Implementations
// must make Create atomic and return an error for malformed or duplicate keys.
type SystemSessionStore interface {
	CreateSystemSession(context.Context, SystemSessionRecord) error
	FindSystemSession(context.Context, []byte) (SystemSessionRecord, bool, error)
	ReplaceSystemSessionIdentity(context.Context, []byte, SystemSessionIdentity, SystemSessionIdentity) (bool, error)
	// FlushSystemSessionActivities batches rows in one transaction and writes
	// only when the stored activity timestamp is at least 60 seconds old.
	FlushSystemSessionActivities(context.Context, []SystemSessionActivity) error
	DeleteSystemSession(context.Context, []byte) error
}

// SystemSessionResolver checks tokens against their authority and validates
// that a stored session still belongs to a live token generation.
type SystemSessionResolver interface {
	ResolveSystemToken(context.Context, []byte) (SystemSessionIdentity, bool, error)
	ValidateSystemSession(context.Context, SystemSessionIdentity) (bool, error)
	CloseSystemSession(context.Context, SystemSessionIdentity) error
}

type SystemSessionOptions struct {
	Store                          SystemSessionStore
	Resolver                       SystemSessionResolver
	IdleTimeout                    time.Duration
	AbsoluteTimeout                time.Duration
	Now                            func() time.Time
	Random                         io.Reader
	DisableExtension               bool
	OnFlushError                   func(error)
	AuthenticationResult           func(method, status string)
	AuthenticationAttempt          func(*http.Request, bool, string) (bool, int)
	CSRFSecretFor                  func() ([]byte, error)
	CSRFSecureFor                  func(*http.Request) bool
	OnCSRFFailure                  func(*http.Request)
	ClearSiteDataOnTokenRevocation func() bool
	ClearSiteDataExecutionContexts func() bool
}

// SystemSessions creates persistent HttpOnly browser sessions for sys_ tokens.
// API and MCP authentication remain Bearer-only and never consult this cookie.
type SystemSessions struct {
	store                          SystemSessionStore
	resolver                       SystemSessionResolver
	idleTimeout                    time.Duration
	absoluteTimeout                time.Duration
	extendOnUse                    bool
	now                            func() time.Time
	random                         io.Reader
	activityMu                     sync.Mutex
	flushMu                        sync.Mutex
	pendingActivity                map[string]SystemSessionActivity
	onFlushError                   func(error)
	authenticationResult           func(method, status string)
	authenticationAttempt          func(*http.Request, bool, string) (bool, int)
	onCSRFFailure                  func(*http.Request)
	csrfSecretFor                  func() ([]byte, error)
	csrfSecretValue                []byte
	csrfSecureFor                  func(*http.Request) bool
	clearSiteDataOnTokenRevocation func() bool
	clearSiteDataExecutionContexts func() bool
}

func NewSystemSessions(options SystemSessionOptions) (*SystemSessions, error) {
	if options.Store == nil || options.Resolver == nil {
		return nil, errors.New("system session store and resolver are required")
	}
	if options.IdleTimeout <= 0 {
		options.IdleTimeout = 24 * time.Hour
	}
	if options.AbsoluteTimeout <= 0 {
		options.AbsoluteTimeout = 30 * 24 * time.Hour
	}
	if options.AbsoluteTimeout < options.IdleTimeout {
		return nil, errors.New("system session absolute timeout must be at least its idle timeout")
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.Random == nil {
		options.Random = rand.Reader
	}
	csrfSecret := []byte(nil)
	if options.CSRFSecretFor == nil {
		var err error
		csrfSecret, err = randomCSRFSecret()
		if err != nil {
			return nil, err
		}
	}
	return &SystemSessions{
		store:                          options.Store,
		resolver:                       options.Resolver,
		idleTimeout:                    options.IdleTimeout,
		absoluteTimeout:                options.AbsoluteTimeout,
		extendOnUse:                    !options.DisableExtension,
		now:                            options.Now,
		random:                         options.Random,
		pendingActivity:                make(map[string]SystemSessionActivity),
		onFlushError:                   options.OnFlushError,
		authenticationResult:           options.AuthenticationResult,
		authenticationAttempt:          options.AuthenticationAttempt,
		onCSRFFailure:                  options.OnCSRFFailure,
		csrfSecretFor:                  options.CSRFSecretFor,
		csrfSecretValue:                csrfSecret,
		csrfSecureFor:                  options.CSRFSecureFor,
		clearSiteDataOnTokenRevocation: options.ClearSiteDataOnTokenRevocation,
		clearSiteDataExecutionContexts: options.ClearSiteDataExecutionContexts,
	}, nil
}

// LoginHandler implements the server-rendered token form POST.
func (sessions *SystemSessions) LoginHandler() http.Handler {
	return http.HandlerFunc(sessions.login)
}

// LogoutHandler implements the server-rendered session logout POST.
func (sessions *SystemSessions) LogoutHandler() http.Handler {
	return http.HandlerFunc(sessions.logout)
}

func (sessions *SystemSessions) login(writer http.ResponseWriter, request *http.Request) {
	requestStarted := time.Now()
	if request.Method != http.MethodPost {
		writer.Header().Set("Allow", http.MethodPost)
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	request.Body = http.MaxBytesReader(writer, request.Body, maxSystemLoginBodyBytes)
	if err := request.ParseForm(); err != nil {
		http.Error(writer, "invalid login request", http.StatusBadRequest)
		return
	}
	if !sessions.validCSRF(request) {
		if sessions.onCSRFFailure != nil {
			sessions.onCSRFFailure(request)
		}
		http.Error(writer, "request rejected", http.StatusForbidden)
		return
	}
	rateLimited := false
	defer func() {
		if !rateLimited {
			if remaining := 100*time.Millisecond - time.Since(requestStarted); remaining > 0 {
				time.Sleep(remaining)
			}
		}
	}()
	status := "failure"
	if sessions.authenticationResult != nil {
		defer func() { sessions.authenticationResult("bearer", status) }()
	}
	if sessions.authenticationAttempt != nil {
		if limited, retry := sessions.authenticationAttempt(request, false, ""); limited {
			rateLimited = true
			writeSystemLoginRateLimit(writer, retry)
			return
		}
	}
	rejectCredentials := func() {
		if sessions.authenticationAttempt != nil {
			if limited, retry := sessions.authenticationAttempt(request, true, systemLoginTokenPrefixHash(request.Form.Get("token"))); limited {
				rateLimited = true
				writeSystemLoginRateLimit(writer, retry)
				return
			}
		}
		redirectInvalidLogin(writer, request)
	}
	if !validSystemLoginForm(request.Form) {
		rejectCredentials()
		return
	}
	token := request.Form.Get("token")
	kind, _, err := auth.ParseToken(token)
	if err != nil || kind != auth.KindSystem {
		rejectCredentials()
		return
	}
	tokenHash := auth.Hash(token)
	identity, valid, err := sessions.resolver.ResolveSystemToken(request.Context(), tokenHash)
	if err != nil {
		http.Error(writer, "authentication service unavailable", http.StatusServiceUnavailable)
		return
	}
	if !valid || !validSystemSessionIdentity(identity) {
		rejectCredentials()
		return
	}
	secret := make([]byte, systemSessionSecretSize)
	if _, err := io.ReadFull(sessions.random, secret); err != nil {
		http.Error(writer, "authentication service unavailable", http.StatusServiceUnavailable)
		return
	}
	now := sessions.now().UTC()
	record := SystemSessionRecord{
		SessionHash:     hashSessionSecret(secret),
		TokenHash:       append([]byte(nil), tokenHash...),
		Username:        identity.Username,
		UID:             identity.UID,
		TokenGeneration: identity.TokenGeneration,
		RelayID:         identity.RelayID,
		CreatedAt:       now,
		LastActivityAt:  now,
		ExpiresAt:       now.Add(sessions.absoluteTimeout),
	}
	if err := sessions.store.CreateSystemSession(request.Context(), record); err != nil {
		_ = sessions.resolver.CloseSystemSession(request.Context(), identity)
		http.Error(writer, "authentication service unavailable", http.StatusServiceUnavailable)
		return
	}
	setSystemSessionCookie(writer, secret, record.ExpiresAt, sessions.now().UTC())
	if !sessions.rotateCSRFToken(writer, request) {
		_ = sessions.store.DeleteSystemSession(request.Context(), record.SessionHash)
		expireSystemSessionCookie(writer)
		http.Error(writer, "authentication service unavailable", http.StatusServiceUnavailable)
		return
	}
	status = "success"
	writer.Header().Set("Cache-Control", "no-store")
	http.Redirect(writer, request, safeSystemSessionReturnTo(request.Form.Get("return_to")), http.StatusSeeOther)
}

func (sessions *SystemSessions) logout(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		writer.Header().Set("Allow", http.MethodPost)
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	request.Body = http.MaxBytesReader(writer, request.Body, maxSystemLoginBodyBytes)
	if err := request.ParseForm(); err != nil {
		http.Error(writer, "request rejected", http.StatusBadRequest)
		return
	}
	if !sessions.validCSRF(request) {
		if sessions.onCSRFFailure != nil {
			sessions.onCSRFFailure(request)
		}
		http.Error(writer, "request rejected", http.StatusForbidden)
		return
	}
	if cookie, err := request.Cookie(systemSessionCookieName); err == nil {
		if sessionHash, ok := parseSystemSessionSecret(cookie.Value); ok {
			record, found, loadErr := sessions.store.FindSystemSession(request.Context(), sessionHash)
			if loadErr != nil {
				http.Error(writer, "authentication service unavailable", http.StatusServiceUnavailable)
				return
			}
			if found {
				identity := identityFromSystemSession(record)
				if err := sessions.store.DeleteSystemSession(request.Context(), sessionHash); err != nil {
					http.Error(writer, "authentication service unavailable", http.StatusServiceUnavailable)
					return
				}
				sessions.setTokenRevocationClearSiteData(writer)
				_ = sessions.resolver.CloseSystemSession(request.Context(), identity)
			}
		}
	}
	expireSystemSessionCookie(writer)
	if !sessions.rotateCSRFToken(writer, request) {
		http.Error(writer, "authentication service unavailable", http.StatusServiceUnavailable)
		return
	}
	writer.Header().Set("Cache-Control", "no-store")
	http.Redirect(writer, request, "/", http.StatusSeeOther)
}

func (sessions *SystemSessions) setTokenRevocationClearSiteData(writer http.ResponseWriter) {
	if sessions.clearSiteDataOnTokenRevocation != nil && !sessions.clearSiteDataOnTokenRevocation() {
		return
	}
	value := `"cache", "storage"`
	if sessions.clearSiteDataExecutionContexts != nil && sessions.clearSiteDataExecutionContexts() {
		value += `, "executionContexts"`
	}
	writer.Header().Set("Clear-Site-Data", value)
}

func (sessions *SystemSessions) csrfSecret() ([]byte, error) {
	if sessions.csrfSecretFor != nil {
		secret, err := sessions.csrfSecretFor()
		if err != nil || len(secret) != 32 {
			return nil, ErrCSRFSecret
		}
		return secret, nil
	}
	if len(sessions.csrfSecretValue) != 32 {
		return nil, ErrCSRFSecret
	}
	return sessions.csrfSecretValue, nil
}

func (sessions *SystemSessions) validCSRF(request *http.Request) bool {
	secret, err := sessions.csrfSecret()
	return err == nil && validCSRF(request, secret)
}

func (sessions *SystemSessions) rotateCSRFToken(writer http.ResponseWriter, request *http.Request) bool {
	secret, err := sessions.csrfSecret()
	secure := request.TLS != nil
	if sessions.csrfSecureFor != nil {
		secure = sessions.csrfSecureFor(request)
	}
	return err == nil && setCSRFTokenCookie(writer, secret, secure) != ""
}

// Identity resolves and validates the opaque cookie for one request.
func (sessions *SystemSessions) Identity(request *http.Request) (SystemSessionIdentity, bool) {
	if request == nil {
		return SystemSessionIdentity{}, false
	}
	if request.Method == http.MethodHead {
		return sessions.identityReadOnly(request)
	}
	cookie, err := request.Cookie(systemSessionCookieName)
	if err != nil {
		return SystemSessionIdentity{}, false
	}
	sessionHash, ok := parseSystemSessionSecret(cookie.Value)
	if !ok {
		return SystemSessionIdentity{}, false
	}
	record, found, err := sessions.store.FindSystemSession(request.Context(), sessionHash)
	if err != nil || !found || !validSystemSessionRecord(record) {
		return SystemSessionIdentity{}, false
	}
	now := sessions.now().UTC()
	if !now.Before(record.ExpiresAt) || now.Sub(record.LastActivityAt) >= sessions.idleTimeout {
		sessions.expire(request.Context(), sessionHash, record)
		return SystemSessionIdentity{}, false
	}
	identity := identityFromSystemSession(record)
	valid, err := sessions.resolver.ValidateSystemSession(request.Context(), identity)
	if err != nil || !valid {
		identity, valid, err = sessions.refreshRelay(request.Context(), sessionHash, record)
		if err != nil {
			return SystemSessionIdentity{}, false
		}
	}
	if !valid {
		sessions.expire(request.Context(), sessionHash, record)
		return SystemSessionIdentity{}, false
	}
	if sessions.extendOnUse && now.Sub(record.LastActivityAt) >= time.Minute {
		sessions.queueActivity(sessionHash, now)
	}
	return identity, true
}

func (sessions *SystemSessions) identityReadOnly(request *http.Request) (SystemSessionIdentity, bool) {
	cookie, err := request.Cookie(systemSessionCookieName)
	if err != nil {
		return SystemSessionIdentity{}, false
	}
	sessionHash, ok := parseSystemSessionSecret(cookie.Value)
	if !ok {
		return SystemSessionIdentity{}, false
	}
	record, found, err := sessions.store.FindSystemSession(request.Context(), sessionHash)
	if err != nil || !found || !validSystemSessionRecord(record) {
		return SystemSessionIdentity{}, false
	}
	now := sessions.now().UTC()
	if !now.Before(record.ExpiresAt) || now.Sub(record.LastActivityAt) >= sessions.idleTimeout {
		return SystemSessionIdentity{}, false
	}
	identity := identityFromSystemSession(record)
	valid, err := sessions.resolver.ValidateSystemSession(request.Context(), identity)
	if err != nil || !valid {
		return SystemSessionIdentity{}, false
	}
	return identity, true
}

func (sessions *SystemSessions) refreshRelay(ctx context.Context, sessionHash []byte, record SystemSessionRecord) (SystemSessionIdentity, bool, error) {
	oldIdentity := identityFromSystemSession(record)
	refreshed, valid, err := sessions.resolver.ResolveSystemToken(ctx, append([]byte(nil), record.TokenHash...))
	if err != nil {
		return SystemSessionIdentity{}, false, err
	}
	if !valid || !validSystemSessionIdentity(refreshed) || refreshed.Username != oldIdentity.Username || refreshed.UID != oldIdentity.UID || refreshed.TokenGeneration != oldIdentity.TokenGeneration {
		if valid && validSystemSessionIdentity(refreshed) {
			_ = sessions.resolver.CloseSystemSession(ctx, refreshed)
		}
		return SystemSessionIdentity{}, false, nil
	}
	if refreshed.RelayID == oldIdentity.RelayID {
		stillValid, err := sessions.resolver.ValidateSystemSession(ctx, refreshed)
		return refreshed, stillValid, err
	}
	replaced, err := sessions.store.ReplaceSystemSessionIdentity(ctx, sessionHash, oldIdentity, refreshed)
	if err != nil {
		_ = sessions.resolver.CloseSystemSession(ctx, refreshed)
		return SystemSessionIdentity{}, false, err
	}
	if replaced {
		return refreshed, true, nil
	}
	_ = sessions.resolver.CloseSystemSession(ctx, refreshed)
	current, found, err := sessions.store.FindSystemSession(ctx, sessionHash)
	if err != nil || !found || !validSystemSessionRecord(current) {
		return SystemSessionIdentity{}, false, err
	}
	currentIdentity := identityFromSystemSession(current)
	currentValid, err := sessions.resolver.ValidateSystemSession(ctx, currentIdentity)
	return currentIdentity, currentValid, err
}

func (sessions *SystemSessions) queueActivity(sessionHash []byte, at time.Time) {
	activity := SystemSessionActivity{SessionHash: append([]byte(nil), sessionHash...), LastActivityAt: at}
	sessions.activityMu.Lock()
	sessions.pendingActivity[string(sessionHash)] = activity
	sessions.activityMu.Unlock()
}

// FlushActivities sends coalesced last-activity rows through the store's one
// transaction hot-counter flush. Failed flushes remain queued for retry.
func (sessions *SystemSessions) FlushActivities(ctx context.Context) error {
	sessions.flushMu.Lock()
	defer sessions.flushMu.Unlock()
	sessions.activityMu.Lock()
	activities := make([]SystemSessionActivity, 0, len(sessions.pendingActivity))
	for _, activity := range sessions.pendingActivity {
		activity.SessionHash = append([]byte(nil), activity.SessionHash...)
		activities = append(activities, activity)
	}
	sessions.activityMu.Unlock()
	if len(activities) == 0 {
		return nil
	}
	if err := sessions.store.FlushSystemSessionActivities(ctx, activities); err != nil {
		return err
	}
	sessions.activityMu.Lock()
	for _, activity := range activities {
		key := string(activity.SessionHash)
		current, found := sessions.pendingActivity[key]
		if found && current.LastActivityAt.Equal(activity.LastActivityAt) {
			delete(sessions.pendingActivity, key)
		}
	}
	sessions.activityMu.Unlock()
	return nil
}

// RunActivityFlusher batches session activity every 30 seconds and attempts a
// bounded final flush on shutdown.
func (sessions *SystemSessions) RunActivityFlusher(ctx context.Context) error {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			shutdownContext, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return sessions.FlushActivities(shutdownContext)
		case <-ticker.C:
			flushContext, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := sessions.FlushActivities(flushContext)
			cancel()
			if err != nil {
				if sessions.onFlushError != nil {
					sessions.onFlushError(err)
				}
				if ctx.Err() != nil {
					shutdownContext, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer shutdownCancel()
					return sessions.FlushActivities(shutdownContext)
				}
			}
		}
	}
}

// IsAuthenticated adapts Identity to web page visibility checks.
func (sessions *SystemSessions) IsAuthenticated(request *http.Request) bool {
	_, ok := sessions.Identity(request)
	return ok
}

// CurrentUser adapts Identity to instance handlers. Request values are ignored.
func (sessions *SystemSessions) CurrentUser(request *http.Request) (string, bool) {
	identity, ok := sessions.Identity(request)
	return identity.Username, ok
}

// PageData returns the shared signed-in header model for the current request.
func (sessions *SystemSessions) PageData(request *http.Request, language string) AuthPageData {
	identity, ok := sessions.Identity(request)
	if !ok {
		data := AuthPageData{LoginEnabled: true, LoginURL: "/server/auth/login"}
		if request != nil && request.URL.Query().Get("error") == "invalid" {
			locale, err := i18n.Load(language)
			if err == nil {
				data.LoginError = locale.Text("auth.login_error")
			}
		}
		return data
	}
	return AuthPageData{
		Authenticated: true,
		LoginEnabled:  true,
		DisplayName:   identity.Username,
		UserName:      identity.Username,
		ProfileURL:    "/server/preferences",
		LogoutURL:     "/server/auth/logout",
	}
}

func (sessions *SystemSessions) expire(ctx context.Context, sessionHash []byte, record SystemSessionRecord) {
	if err := sessions.store.DeleteSystemSession(ctx, sessionHash); err != nil {
		return
	}
	_ = sessions.resolver.CloseSystemSession(ctx, identityFromSystemSession(record))
}

func identityFromSystemSession(record SystemSessionRecord) SystemSessionIdentity {
	return SystemSessionIdentity{
		Username:        record.Username,
		UID:             record.UID,
		TokenGeneration: record.TokenGeneration,
		RelayID:         record.RelayID,
	}
}

func validSystemSessionIdentity(identity SystemSessionIdentity) bool {
	return strings.TrimSpace(identity.Username) != "" && strings.TrimSpace(identity.UID) != "" && identity.TokenGeneration > 0 && strings.TrimSpace(identity.RelayID) != ""
}

func validSystemSessionRecord(record SystemSessionRecord) bool {
	return len(record.SessionHash) == sha256.Size && len(record.TokenHash) == sha256.Size && record.Username != "" && record.UID != "" && record.TokenGeneration > 0 && record.RelayID != "" && !record.CreatedAt.IsZero() && !record.LastActivityAt.IsZero() && record.ExpiresAt.After(record.CreatedAt)
}

func hashSessionSecret(secret []byte) []byte {
	digest := sha256.Sum256(secret)
	return append([]byte(nil), digest[:]...)
}

func parseSystemSessionSecret(value string) ([]byte, bool) {
	if len(value) != systemSessionSecretSize*2 {
		return nil, false
	}
	secret, err := hex.DecodeString(value)
	if err != nil || len(secret) != systemSessionSecretSize {
		return nil, false
	}
	return hashSessionSecret(secret), true
}

func setSystemSessionCookie(writer http.ResponseWriter, secret []byte, expiresAt, now time.Time) {
	maxAge := int(expiresAt.Sub(now).Seconds())
	if maxAge < 1 {
		maxAge = 1
	}
	http.SetCookie(writer, &http.Cookie{
		Name:     systemSessionCookieName,
		Value:    hex.EncodeToString(secret),
		Path:     "/",
		Expires:  expiresAt,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
}

func validSystemLoginForm(form map[string][]string) bool {
	if len(form) < 2 || len(form) > 3 || len(form["csrf_token"]) != 1 || len(form["token"]) != 1 {
		return false
	}
	for key, values := range form {
		if len(values) != 1 {
			return false
		}
		if key != "csrf_token" && key != "token" && key != "return_to" {
			return false
		}
	}
	return true
}

func systemLoginTokenPrefixHash(token string) string {
	kind, _, err := auth.ParseToken(token)
	if err != nil || kind != auth.KindSystem || len(token) < 8 {
		return ""
	}
	digest := sha256.Sum256([]byte(token[:8]))
	return hex.EncodeToString(digest[:4])
}

func expireSystemSessionCookie(writer http.ResponseWriter) {
	http.SetCookie(writer, &http.Cookie{
		Name:     systemSessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(1, 0).UTC(),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
}

func redirectInvalidLogin(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	http.Redirect(writer, request, "/server/auth/login?error=invalid", http.StatusSeeOther)
}

func writeSystemLoginRateLimit(writer http.ResponseWriter, retry int) {
	if retry < 1 {
		retry = 1
	}
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Retry-After", strconv.Itoa(retry))
	_ = api.WriteError(writer, http.StatusTooManyRequests, "RATE_LIMITED", "Too many requests", nil)
}

func safeSystemSessionReturnTo(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") || strings.ContainsAny(value, "\\\r\n") {
		return "/"
	}
	parsed, err := url.ParseRequestURI(value)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || parsed.User != nil || !strings.HasPrefix(parsed.Path, "/") {
		return "/"
	}
	decodedPath, err := url.PathUnescape(parsed.Path)
	if err != nil || strings.HasPrefix(decodedPath, "//") || strings.Contains(decodedPath, "\\") {
		return "/"
	}
	return value
}
