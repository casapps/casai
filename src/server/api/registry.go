package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/casapps/casai/src/server/auth"
)

// Middleware is an HTTP middleware hook.
type Middleware func(http.Handler) http.Handler

// MiddlewareName fixes the application-wide execution order from AI.md PART 5.
type MiddlewareName string

const (
	MiddlewareRequestID       MiddlewareName = "request-id"
	MiddlewareLogging         MiddlewareName = "logging"
	MiddlewareNormalize       MiddlewareName = "url-normalization"
	MiddlewarePathSecurity    MiddlewareName = "path-security"
	MiddlewareSecurityHeaders MiddlewareName = "security-headers"
	MiddlewareAllowlist       MiddlewareName = "allowlist"
	MiddlewareBlocklist       MiddlewareName = "blocklist"
	MiddlewareRateLimit       MiddlewareName = "rate-limit"
	MiddlewareGeoIP           MiddlewareName = "geoip"
	MiddlewareAuthentication  MiddlewareName = "authentication"
)

var middlewareOrder = []MiddlewareName{
	MiddlewareRequestID,
	MiddlewareLogging,
	MiddlewareNormalize,
	MiddlewarePathSecurity,
	MiddlewareSecurityHeaders,
	MiddlewareAllowlist,
	MiddlewareBlocklist,
	MiddlewareRateLimit,
	MiddlewareGeoIP,
	MiddlewareAuthentication,
}

// Route is one explicit method in the canonical route inventory.
type Route struct {
	Path             string
	Method           string
	Handler          http.Handler
	HeadHandler      http.Handler
	Auth             AuthMode
	Binary           bool
	Internal         bool
	StateChangingGet bool
	Authorize        func(auth.Actor) bool
	AliasOf          string
	Description      string
	Contract         APIContract
}

// AuthMode describes route-level bearer policy.
type AuthMode uint8

const (
	AuthPublic AuthMode = iota
	AuthBearer
)

// Authenticator validates the sole supported native credential presentation.
type Authenticator interface {
	AuthenticateBearer(header string) (auth.Actor, error)
}

// HealthProvider owns the shared health snapshot and its canonical flat text
// representation. The API layer does not reconstruct health fields.
type HealthProvider interface {
	PublicHealth(*http.Request) (any, error)
	PublicHealthText(*http.Request) (string, error)
	PublicHealthSchema() DataSchema
}

// Options supplies integration seams owned by the application packages.
type Options struct {
	ProjectName           string
	Version               string
	APIVersion            string
	PublicURLs            func(*http.Request) []string
	MCPOrigins            []string
	Authenticator         Authenticator
	Middleware            map[MiddlewareName]Middleware
	Warnf                 func(string, ...any)
	AuthenticationAttempt func(*http.Request, bool) (bool, int)
	AuthenticationResult  func(method, status string)
	AuthenticationFailure func(*http.Request, string)
}

// RegisterTemplateRoutes mounts the public discovery endpoints whose payload
// contract is fully specified by AI.md PART 13.
func (registry *Registry) RegisterTemplateRoutes() error {
	version := registry.options.APIVersion
	if version == "" {
		version = "v1"
	}
	if strings.ContainsAny(version, "/{} \\?%#") {
		return fmt.Errorf("%w: invalid API version", ErrInvalidRoute)
	}
	discovery := http.HandlerFunc(registry.discoveryHandler)
	for _, route := range []Route{
		{Path: "/api/autodiscover", Method: http.MethodGet, Handler: discovery, HeadHandler: discovery, Description: "API discovery document", Contract: discoveryContract("getAutodiscover")},
		{Path: "/api/" + version, Method: http.MethodGet, Handler: discovery, HeadHandler: discovery, Description: "versioned API root", Contract: discoveryContract("getAPIRoot")},
	} {
		if err := registry.Register(route); err != nil {
			return err
		}
	}
	return nil
}

type discoveryDocument struct {
	Name    string   `json:"name"`
	Version string   `json:"version"`
	API     string   `json:"api"`
	URLs    []string `json:"urls"`
}

func (registry *Registry) discoveryHandler(w http.ResponseWriter, r *http.Request) {
	name := registry.options.ProjectName
	if name == "" {
		name = "casai"
	}
	version := registry.options.APIVersion
	if version == "" {
		version = "v1"
	}
	urls := []string{}
	if registry.options.PublicURLs != nil {
		urls = append(urls, registry.options.PublicURLs(r)...)
	}
	data := discoveryDocument{Name: name, Version: registry.options.Version, API: "/api/" + version, URLs: urls}
	_ = WriteSuccess(w, http.StatusOK, data)
}

// Registry owns explicit route registrations and dispatches HEAD for GET routes.
type Registry struct {
	options Options
	routes  []Route
	byKey   map[string]Route
	now     func() time.Time
	sleep   func(time.Duration)
}

var (
	ErrInvalidRoute   = errors.New("invalid API route")
	ErrDuplicateRoute = errors.New("duplicate API route")
)

// NewRegistry creates an empty route registry.
func NewRegistry(options Options) *Registry {
	return &Registry{options: options, byKey: make(map[string]Route), now: time.Now, sleep: time.Sleep}
}

// Register adds one explicit route. GET implicitly accepts HEAD at dispatch.
func (registry *Registry) Register(route Route) error {
	if route.Handler == nil || !validRoutePath(route.Path) || !validMethod(route.Method) || (route.Method == http.MethodGet && route.HeadHandler == nil) || (route.StateChangingGet && route.Method != http.MethodGet) {
		return ErrInvalidRoute
	}
	key := route.Method + " " + route.Path
	if _, exists := registry.byKey[key]; exists {
		return fmt.Errorf("%w: %s", ErrDuplicateRoute, key)
	}
	if route.AliasOf != "" {
		canonical, ok := registry.byKey[route.Method+" "+route.AliasOf]
		if !ok {
			return fmt.Errorf("%w: alias target %s %s is not registered", ErrInvalidRoute, route.Method, route.AliasOf)
		}
		route.Handler = canonical.Handler
		route.HeadHandler = canonical.HeadHandler
		route.Auth = canonical.Auth
		route.Binary = canonical.Binary
		route.Internal = canonical.Internal
		route.StateChangingGet = canonical.StateChangingGet
		route.Authorize = canonical.Authorize
	}
	registry.byKey[key] = route
	registry.routes = append(registry.routes, route)
	return nil
}

// RegisterHealthRoutes mounts the versioned public API health route, its `.txt`
// representation route, and the direct unversioned API alias.
func (registry *Registry) RegisterHealthRoutes(provider HealthProvider) error {
	if provider == nil {
		return errors.New("health provider is required")
	}
	version := registry.options.APIVersion
	if version == "" {
		version = "v1"
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if Negotiate(r, false) == FormatText {
			text, err := provider.PublicHealthText(r)
			if err != nil {
				_ = WriteError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Health information is temporarily unavailable", nil)
				return
			}
			_ = WriteText(w, http.StatusOK, text)
			return
		}
		data, err := provider.PublicHealth(r)
		if err != nil {
			_ = WriteError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Health information is temporarily unavailable", nil)
			return
		}
		_ = WriteJSON(w, http.StatusOK, data)
	})
	canonicalPath := "/api/" + version + "/server/healthz"
	baseContract := APIContract{
		OperationID: "getHealth",
		Summary:     "Health status",
		Tags:        []string{"server"},
		Responses: map[string]ResponseContract{
			"200": {Description: "Public health snapshot", Schema: provider.PublicHealthSchema()},
			"503": {Description: "Health information is temporarily unavailable", Schema: errorResponseSchema()},
		},
	}
	for _, route := range []Route{
		{Path: canonicalPath, Method: http.MethodGet, Handler: handler, HeadHandler: handler, Description: "Public health snapshot", Contract: baseContract},
		{Path: canonicalPath + ".txt", Method: http.MethodGet, Handler: handler, HeadHandler: handler, Description: "Public health snapshot as text", Contract: APIContract{OperationID: "getHealthText", Summary: "Health status as plain text", Tags: []string{"server"}, Responses: map[string]ResponseContract{"200": {Description: "Flat public health snapshot", ContentType: "text/plain", Schema: DataSchema{Type: "string"}}, "503": {Description: "Health information is temporarily unavailable", Schema: errorResponseSchema()}}}},
		{Path: "/api/healthz", Method: http.MethodGet, Handler: handler, HeadHandler: handler, AliasOf: canonicalPath, Description: "Direct API health alias", Contract: APIContract{OperationID: "getHealthAlias", Summary: "Health status alias", Tags: []string{"server"}, Responses: map[string]ResponseContract{"200": {Description: "Public health snapshot", Schema: provider.PublicHealthSchema()}, "503": {Description: "Health information is temporarily unavailable", Schema: errorResponseSchema()}}}},
	} {
		if err := registry.Register(route); err != nil {
			return err
		}
	}
	return nil
}

// Routes returns a stable copy of the registered route inventory.
func (registry *Registry) Routes() []Route {
	out := append([]Route(nil), registry.routes...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path == out[j].Path {
			return out[i].Method < out[j].Method
		}
		return out[i].Path < out[j].Path
	})
	return out
}

// Handler returns the router wrapped in the canonical PART 5 middleware order.
func (registry *Registry) Handler() http.Handler {
	var handler http.Handler = http.HandlerFunc(registry.serveHTTP)
	for i := len(middlewareOrder) - 1; i >= 0; i-- {
		middleware := registry.options.Middleware[middlewareOrder[i]]
		if middlewareOrder[i] == MiddlewareRequestID {
			middleware = RequestIDMiddleware(registry.options.Warnf)
		}
		if middleware != nil {
			handler = middleware(handler)
		}
	}
	return handler
}

func (registry *Registry) serveHTTP(w http.ResponseWriter, r *http.Request) {
	requestStarted := registry.now()
	method := r.Method
	route, ok := registry.find(method, r.URL.Path)
	if !ok && method == http.MethodHead {
		route, ok = registry.find(http.MethodGet, r.URL.Path)
	}
	if !ok {
		allowed := registry.allowedMethods(r.URL.Path)
		if len(allowed) == 0 {
			_ = WriteError(w, http.StatusNotFound, "NOT_FOUND", "Resource not found", nil)
			return
		}
		if hasMethod(allowed, http.MethodGet) {
			allowed = append(allowed, http.MethodHead)
			sort.Strings(allowed)
		}
		w.Header().Set("Allow", strings.Join(allowed, ", "))
		_ = WriteError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "Method not allowed", nil)
		return
	}
	mcpEndpoint := containsString(route.Contract.Tags, "mcp") && route.Contract.MCPExclude
	if mcpEndpoint && !registry.mcpOriginAllowed(r) {
		writeMCPError(w, http.StatusForbidden, nil, -32003, "Origin is not allowed")
		return
	}
	if route.Auth == AuthBearer {
		baseWriter := w
		if registry.options.AuthenticationAttempt != nil {
			if limited, retry := registry.options.AuthenticationAttempt(r, false); limited {
				writeAuthenticationRateLimit(w, r, mcpEndpoint, retry)
				return
			}
		}
		w = newResponseTimeFloorWriter(baseWriter, requestStarted, registry.now, registry.sleep)
		if registry.options.Authenticator == nil {
			if registry.options.AuthenticationFailure != nil {
				registry.options.AuthenticationFailure(r, "authenticator_unavailable")
			}
			if registry.options.AuthenticationAttempt != nil {
				if limited, retry := registry.options.AuthenticationAttempt(r, true); limited {
					writeAuthenticationRateLimit(baseWriter, r, mcpEndpoint, retry)
					return
				}
			}
			if mcpEndpoint {
				w.Header().Set("WWW-Authenticate", `Bearer realm="casai"`)
				writeMCPError(w, http.StatusUnauthorized, nil, -32001, "Unauthorized")
				return
			}
			registry.writeUnauthorized(w, r.Header.Get("Authorization") != "")
			return
		}
		actor, err := registry.options.Authenticator.AuthenticateBearer(r.Header.Get("Authorization"))
		if err != nil {
			if registry.options.AuthenticationFailure != nil {
				registry.options.AuthenticationFailure(r, "invalid_or_unrecognized_credential")
			}
			if registry.options.AuthenticationResult != nil {
				registry.options.AuthenticationResult("bearer", "failure")
			}
			if registry.options.AuthenticationAttempt != nil {
				if limited, retry := registry.options.AuthenticationAttempt(r, true); limited {
					writeAuthenticationRateLimit(baseWriter, r, mcpEndpoint, retry)
					return
				}
			}
			if mcpEndpoint {
				w.Header().Set("WWW-Authenticate", `Bearer realm="casai", error="invalid_token"`)
				writeMCPError(w, http.StatusUnauthorized, nil, -32001, "Unauthorized")
				return
			}
			registry.writeUnauthorized(w, r.Header.Get("Authorization") != "")
			return
		}
		if registry.options.AuthenticationResult != nil {
			registry.options.AuthenticationResult("bearer", "success")
		}
		if route.Authorize != nil && !route.Authorize(actor) {
			w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
			_ = WriteError(w, http.StatusForbidden, "FORBIDDEN", "Insufficient permissions", nil)
			return
		}
		r = r.WithContext(WithActor(r.Context(), actor))
	}
	floorWriter, _ := w.(*responseTimeFloorWriter)
	if method == http.MethodHead {
		route.HeadHandler.ServeHTTP(headResponseWriter{ResponseWriter: w}, r)
		if floorWriter != nil {
			floorWriter.finish()
		}
		return
	}
	route.Handler.ServeHTTP(w, r)
	if floorWriter != nil {
		floorWriter.finish()
	}
}

type responseTimeFloorWriter struct {
	http.ResponseWriter
	started   time.Time
	committed bool
	now       func() time.Time
	sleep     func(time.Duration)
}

func newResponseTimeFloorWriter(writer http.ResponseWriter, started time.Time, now func() time.Time, sleep func(time.Duration)) *responseTimeFloorWriter {
	return &responseTimeFloorWriter{ResponseWriter: writer, started: started, now: now, sleep: sleep}
}

func (writer *responseTimeFloorWriter) WriteHeader(status int) {
	if writer.committed {
		return
	}
	if remaining := 100*time.Millisecond - writer.now().Sub(writer.started); remaining > 0 {
		writer.sleep(remaining)
	}
	writer.committed = true
	writer.ResponseWriter.WriteHeader(status)
}

func (writer *responseTimeFloorWriter) Write(body []byte) (int, error) {
	if !writer.committed {
		writer.WriteHeader(http.StatusOK)
	}
	return writer.ResponseWriter.Write(body)
}

func (writer *responseTimeFloorWriter) Flush() {
	if !writer.committed {
		writer.WriteHeader(http.StatusOK)
	}
	if flusher, ok := writer.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (writer *responseTimeFloorWriter) Unwrap() http.ResponseWriter {
	return writer.ResponseWriter
}

func (writer *responseTimeFloorWriter) finish() {
	if !writer.committed {
		writer.WriteHeader(http.StatusOK)
	}
}

func writeAuthenticationRateLimit(writer http.ResponseWriter, request *http.Request, mcpEndpoint bool, retry int) {
	if retry < 1 {
		retry = 1
	}
	writer.Header().Set("Retry-After", strconv.Itoa(retry))
	if mcpEndpoint {
		writeMCPError(writer, http.StatusTooManyRequests, nil, -32029, "Too many requests")
		return
	}
	_ = WriteError(writer, http.StatusTooManyRequests, "RATE_LIMITED", "Too many requests", nil)
}

func (registry *Registry) writeUnauthorized(w http.ResponseWriter, attempted bool) {
	project := registry.options.ProjectName
	if project == "" {
		project = "casai"
	}
	challenge := fmt.Sprintf(`Bearer realm="%s"`, project)
	if attempted {
		challenge = fmt.Sprintf(`Bearer realm="%s", error="invalid_token"`, project)
	}
	w.Header().Set("WWW-Authenticate", challenge)
	_ = WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Invalid credentials", nil)
}

type actorContextKey struct{}

// WithActor stores the authenticated identity in a request context.
func WithActor(ctx context.Context, actor auth.Actor) context.Context {
	return context.WithValue(ctx, actorContextKey{}, actor)
}

// ActorFromContext returns the identity attached by bearer route enforcement.
func ActorFromContext(ctx context.Context) (auth.Actor, bool) {
	actor, ok := ctx.Value(actorContextKey{}).(auth.Actor)
	return actor, ok
}

func (registry *Registry) find(method, path string) (Route, bool) {
	if route, ok := registry.byKey[method+" "+path]; ok {
		return route, true
	}
	for _, route := range registry.routes {
		if route.Method == method && matchPath(route.Path, path) {
			return route, true
		}
	}
	return Route{}, false
}

func (registry *Registry) allowedMethods(path string) []string {
	set := make(map[string]struct{})
	for _, route := range registry.routes {
		if route.Path == path || matchPath(route.Path, path) {
			set[route.Method] = struct{}{}
			if route.Method == http.MethodGet {
				set[http.MethodHead] = struct{}{}
			}
		}
	}
	methods := make([]string, 0, len(set))
	for method := range set {
		methods = append(methods, method)
	}
	sort.Strings(methods)
	return methods
}

func validRoutePath(path string) bool {
	return strings.HasPrefix(path, "/") && path != "/" && !strings.HasSuffix(path, "/") && !strings.Contains(path, "//")
}

func validMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func matchPath(pattern, actual string) bool {
	left, right := strings.Split(strings.Trim(pattern, "/"), "/"), strings.Split(strings.Trim(actual, "/"), "/")
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if strings.HasPrefix(left[i], "{") && strings.HasSuffix(left[i], "}") {
			if right[i] == "" {
				return false
			}
			continue
		}
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func hasMethod(methods []string, method string) bool {
	for _, candidate := range methods {
		if candidate == method {
			return true
		}
	}
	return false
}

func containsString(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

type headResponseWriter struct{ http.ResponseWriter }

func (headResponseWriter) Write([]byte) (int, error) { return 0, nil }

// RequestID returns the ID attached by RequestIDMiddleware.
func RequestID(ctx context.Context) string {
	value, _ := ctx.Value(requestIDContextKey{}).(string)
	return value
}

type requestIDContextKey struct{}

// RequestIDMiddleware validates or creates a UUID v4 and returns it in the
// X-Request-ID response header and request context.
func RequestIDMiddleware(warnf func(string, ...any)) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := ""
			for _, header := range []string{"X-Request-ID", "X-Correlation-ID", "X-Trace-ID"} {
				if candidate := r.Header.Get(header); candidate != "" {
					if validUUID(candidate) {
						id = candidate
					}
					break
				}
			}
			if id == "" {
				if r.Header.Get("X-Request-ID") != "" || r.Header.Get("X-Correlation-ID") != "" || r.Header.Get("X-Trace-ID") != "" {
					if warnf != nil {
						warnf("invalid request ID header; generated a new request ID")
					}
				}
				id = newUUID()
			}
			w.Header().Set("X-Request-ID", id)
			r.Header.Set("X-Request-ID", id)
			ctx := context.WithValue(r.Context(), requestIDContextKey{}, id)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func validUUID(value string) bool {
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
		return false
	}
	compact := strings.ReplaceAll(value, "-", "")
	decoded, err := hex.DecodeString(compact)
	return err == nil && len(decoded) == 16
}

func newUUID() string {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		panic("secure request ID generation failed")
	}
	value[6] = (value[6] & 0x0f) | 0x40
	value[8] = (value[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(value[:])
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:]
}
