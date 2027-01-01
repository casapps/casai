package server

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/casapps/casai/src/server/api"
	"github.com/casapps/casai/src/server/auth"
	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/web"
)

type databaseTokenStore struct {
	store  *database.Store
	driver string
}

func (store databaseTokenStore) FindTokenByHash(hash []byte) (auth.TokenRecord, error) {
	if store.store == nil {
		return auth.TokenRecord{}, auth.ErrInvalidCredential
	}
	tablePrefix := ""
	if store.driver == "libsql" {
		tablePrefix = "srv_"
	}
	digest := hex.EncodeToString(hash)
	var record auth.TokenRecord
	var storedHash, kind, scope string
	var expiresAt, revokedAt sql.NullInt64
	err := store.store.Read(context.Background(), func(query database.ReadQuerier) error {
		return query.QueryRowContext(context.Background(), "SELECT id, kind, owner_id, scope, token_hash, expires_at, revoked_at FROM "+tablePrefix+"api_tokens WHERE token_hash = ?", digest).Scan(&record.ID, &kind, &record.OwnerID, &scope, &storedHash, &expiresAt, &revokedAt)
	})
	if err != nil {
		return auth.TokenRecord{}, auth.ErrInvalidCredential
	}
	decoded, err := hex.DecodeString(storedHash)
	if err != nil {
		return auth.TokenRecord{}, auth.ErrInvalidCredential
	}
	if kind != "primary" && kind != "linked" {
		return auth.TokenRecord{}, auth.ErrInvalidCredential
	}
	record.Kind = auth.KindOwner
	record.Subject = record.OwnerID
	record.Scope = auth.Scope(scope)
	record.TokenHash = decoded
	record.Primary = kind == "primary"
	if expiresAt.Valid {
		expires := time.Unix(expiresAt.Int64, 0).UTC()
		record.ExpiresAt = &expires
	}
	record.Revoked = revokedAt.Valid
	return record, nil
}

// NewHandler builds the embedded web application and API routes.
func NewHandler() http.Handler {
	return NewHandlerWithRootHealthAlias(false)
}

// NewHandlerWithRootHealthAlias optionally mounts the configured health alias.
func NewHandlerWithRootHealthAlias(enabled bool) http.Handler {
	return NewHandlerWithOptions(enabled, nil, web.Options{})
}

// NewHandlerWithAuthenticator builds the public handler with the configured API identity.
func NewHandlerWithAuthenticator(enabled bool, authenticator api.Authenticator) http.Handler {
	return NewHandlerWithOptions(enabled, authenticator, web.Options{})
}

// NewHandlerWithOptions builds the public handler with runtime page configuration.
func NewHandlerWithOptions(enabled bool, authenticator api.Authenticator, pageOptions web.Options) http.Handler {
	handler, _ := newHandlerWithRouteInventory(enabled, authenticator, pageOptions)
	return handler
}

func suppressHeadBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodHead {
			next.ServeHTTP(writer, request)
			return
		}
		next.ServeHTTP(headResponseWriter{ResponseWriter: writer}, request)
	})
}

type headResponseWriter struct {
	http.ResponseWriter
}

func (writer headResponseWriter) Write([]byte) (int, error) {
	return 0, nil
}

func newHandlerWithRouteInventory(enabled bool, authenticator api.Authenticator, pageOptions web.Options) (http.Handler, []api.Route) {
	if !pageOptions.CORSConfigured && pageOptions.CORSPolicy == "" {
		pageOptions.CORSPolicy = "*"
	}
	version := pageOptions.Version
	if version == "" {
		version = "devel"
	}
	if authenticator != nil && pageOptions.OperatorAuthenticated == nil {
		pageOptions.OperatorAuthenticated = func(request *http.Request) bool {
			actor, err := authenticator.AuthenticateBearer(request.Header.Get("Authorization"))
			return err == nil && actor.Kind == auth.KindOperator && actor.Scope == auth.ScopeGlobal
		}
	}
	registry := api.NewRegistry(api.Options{ProjectName: "casai", Version: version, APIVersion: "v1", Authenticator: authenticator, PublicURLs: pageOptions.PublicURLs, MCPOrigins: append([]string(nil), pageOptions.MCPOrigins...), AuthenticationAttempt: pageOptions.AuthenticationAttempt, AuthenticationResult: pageOptions.AuthenticationResult, AuthenticationFailure: pageOptions.AuthenticationFailure})
	if err := registry.RegisterTemplateRoutes(); err != nil {
		panic(err)
	}
	if err := registry.RegisterMCPRoutes(); err != nil {
		panic(err)
	}
	if err := registerIdentityAndReportRoutes(registry, pageOptions); err != nil {
		panic(err)
	}
	if err := registerMetricsRoutes(registry, pageOptions, authenticator); err != nil {
		panic(err)
	}
	if pageOptions.MetricsEnabled {
		pageOptions.MetricsPrometheus = protectMetricsHandler(pageOptions.MetricsPrometheus, "prometheus", authenticator, pageOptions.MetricsAllowUnauthenticated)
		pageOptions.MetricsGrafana = protectMetricsHandler(pageOptions.MetricsGrafana, "grafana", authenticator, pageOptions.MetricsAllowUnauthenticated)
		pageOptions.MetricsLoki = protectMetricsHandler(pageOptions.MetricsLoki, "loki", authenticator, pageOptions.MetricsAllowUnauthenticated)
	}
	var public http.Handler
	health := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if pageOptions.HealthJSONFor == nil {
			status := pageOptions.Health.Status
			if status == "" || status == "unknown" {
				status = "ok"
			}
			if api.Negotiate(request, false) == api.FormatText {
				if request.Method == http.MethodHead {
					writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
					return
				}
				_ = api.WriteText(writer, http.StatusOK, "status: "+status)
			} else {
				writeHealth(writer, request, status)
			}
			return
		}
		if request.URL.Path == "/api/healthz" {
			clone := request.Clone(request.Context())
			clone.URL = request.URL.Clone()
			clone.URL.Path = "/api/v1/server/healthz"
			request = clone
		}
		public.ServeHTTP(writer, request)
	})
	publicRoute := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if public == nil {
			http.Error(writer, "public pages are unavailable", http.StatusServiceUnavailable)
			return
		}
		public.ServeHTTP(writer, request)
	})
	for _, route := range []api.Route{
		{Path: "/api/v1/server/healthz", Method: http.MethodGet, Handler: health, HeadHandler: health, Description: "server health", Contract: healthRouteContract("getHealth", false)},
		{Path: "/api/v1/server/healthz.txt", Method: http.MethodGet, Handler: health, HeadHandler: health, Description: "server health text", Contract: healthRouteContract("getHealthText", true)},
		{Path: "/api/healthz", Method: http.MethodGet, Handler: health, HeadHandler: health, Description: "health alias", Contract: healthRouteContract("getHealthAlias", false)},
	} {
		if err := registry.Register(route); err != nil {
			panic(err)
		}
	}
	pageSlugs := web.PublicPageAPISlugs()
	if pageOptions.ContactEnabled || pageOptions.ContactPageFor != nil || pageOptions.ContactAPI != nil {
		pageSlugs = append(pageSlugs, "contact")
	}
	for _, slug := range pageSlugs {
		for _, suffix := range []string{"", ".txt"} {
			path := "/api/v1/server/" + slug + suffix
			if err := registry.Register(api.Route{Path: path, Method: http.MethodGet, Handler: publicRoute, HeadHandler: publicRoute, Description: "public " + slug + " page", Contract: pageRouteContract(slug, suffix != ".txt")}); err != nil {
				panic(err)
			}
		}
		if slug == "contact" {
			requestSchema := &api.DataSchema{Type: "object", Required: []string{"type", "name", "email", "form_token"}, Properties: map[string]api.DataSchema{
				"type": {Type: "string"}, "name": {Type: "string"}, "email": {Type: "string"}, "subject": {Type: "string"}, "message": {Type: "string"},
				"form_token": {Type: "string"}, "review_token": {Type: "string"}, "confirmed": {Type: "boolean"},
				"captcha_response": {Type: "string"}, "captcha_id": {Type: "string"}, "captcha_answer": {Type: "string"},
			}, AdditionalProperties: &api.DataSchema{Type: "string"}}
			responseSchema := api.DataSchema{Type: "object", Required: []string{"ok", "data"}, Properties: map[string]api.DataSchema{"ok": {Type: "boolean"}, "data": {Type: "object", Properties: map[string]api.DataSchema{"review": {Type: "object"}, "review_token": {Type: "string"}, "confirm_after_seconds": {Type: "integer"}, "message": {Type: "string"}}}}}
			if err := registry.Register(api.Route{Path: "/api/v1/server/contact", Method: http.MethodPost, Handler: publicRoute, Description: "submit a contact report", Contract: api.APIContract{OperationID: "submitContactReport", Summary: "Submit a report for review and confirmation", Tags: []string{"public", "contact"}, RequestBody: requestSchema, RequestContentTypes: []string{"application/json"}, Responses: map[string]api.ResponseContract{"200": {Description: "Review or submission result", ContentType: "application/json", Schema: responseSchema}, "422": {Description: "The report failed validation", ContentType: "application/json"}, "429": {Description: "Contact rate limit exceeded", ContentType: "application/json"}, "503": {Description: "Contact delivery unavailable", ContentType: "application/json"}}}}); err != nil {
				panic(err)
			}
		}
	}
	preferenceData := api.DataSchema{Type: "object", Required: []string{"theme", "lang", "prefs"}, Properties: map[string]api.DataSchema{
		"theme":            {Type: "string", Enum: []string{"dark", "light", "auto"}},
		"lang":             {Type: "string"},
		"prefs":            {Type: "object", AdditionalProperties: &api.DataSchema{Type: "string"}},
		"url":              {Type: "string"},
		"code":             {Type: "string"},
		"applied":          {Type: "array", Items: &api.DataSchema{Type: "string"}},
		"ignored":          {Type: "array", Items: &api.DataSchema{Type: "string"}},
		"consent_required": {Type: "boolean"},
	}}
	preferenceResponse := api.DataSchema{Type: "object", Required: []string{"ok", "data"}, Properties: map[string]api.DataSchema{
		"ok": {Type: "boolean"}, "data": preferenceData,
	}}
	preferenceRequest := &api.DataSchema{Type: "object", AdditionalProperties: &api.DataSchema{Type: "string"}}
	for _, route := range []api.Route{
		{Path: "/api/v1/server/preferences", Method: http.MethodGet, Handler: publicRoute, HeadHandler: publicRoute, Description: "current guest preferences", Contract: api.APIContract{OperationID: "getPreferences", Summary: "Read guest preferences", Tags: []string{"server", "preferences"}, Responses: map[string]api.ResponseContract{"200": {Description: "Effective preference values", Schema: preferenceResponse}}}},
		{Path: "/api/v1/server/preferences", Method: http.MethodPost, Handler: publicRoute, Description: "update guest preferences", Contract: api.APIContract{OperationID: "updatePreferences", Summary: "Update guest preferences", Tags: []string{"server", "preferences"}, RequestBody: preferenceRequest, RequestContentTypes: []string{"application/json", "application/x-www-form-urlencoded"}, Responses: map[string]api.ResponseContract{"200": {Description: "Preference update result", Schema: preferenceResponse}, "400": {Description: "Invalid request", Schema: api.DataSchema{Type: "object"}}, "422": {Description: "No valid preferences were supplied", Schema: api.DataSchema{Type: "object"}}}}},
		{Path: "/api/v1/server/preferences/sync", Method: http.MethodGet, Handler: publicRoute, HeadHandler: publicRoute, Description: "export guest preferences", Contract: api.APIContract{OperationID: "getPreferencesSync", Summary: "Export guest preferences", Tags: []string{"server", "preferences"}, Responses: map[string]api.ResponseContract{"200": {Description: "Preferences and portable export values", Schema: preferenceResponse}}}},
		{Path: "/api/v1/server/preferences/sync/import", Method: http.MethodGet, Handler: publicRoute, HeadHandler: publicRoute, StateChangingGet: true, Description: "import guest preferences", Contract: api.APIContract{OperationID: "importPreferences", Summary: "Import guest preferences", Tags: []string{"server", "preferences"}, Responses: map[string]api.ResponseContract{"200": {Description: "Applied and ignored preference values", Schema: preferenceResponse}}}},
	} {
		if err := registry.Register(route); err != nil {
			panic(err)
		}
	}
	if pageOptions.MCPURL == "" {
		pageOptions.MCPURL = "/api/v1/server/mcp"
	}
	if pageOptions.MCPAliases == nil {
		pageOptions.MCPAliases = []string{"/api/mcp", "/mcp"}
	}
	if pageOptions.MCPTools == nil {
		routes := registry.Routes()
		tools, err := api.BuildMCPTools(routes)
		if err != nil {
			panic(err)
		}
		pageOptions.MCPTools = make([]web.Tool, 0, len(tools))
		for _, tool := range tools {
			route := findRoute(routes, tool.Method, tool.Path)
			if route == nil {
				continue
			}
			description := route.Contract.MCPDescription
			if description == "" {
				description = route.Contract.Summary
			}
			pageOptions.MCPTools = append(pageOptions.MCPTools, web.Tool{Name: tool.Name, Summary: description})
		}
	}
	if pageOptions.MCPFor == nil {
		pageOptions.MCPFor = func(request *http.Request, _ string) web.MCPPageData {
			base := pageOptions.MCPURL
			aliases := append([]string(nil), pageOptions.MCPAliases...)
			if pageOptions.PublicURLs != nil {
				origins := pageOptions.PublicURLs(request)
				if len(origins) > 0 {
					base = origins[0] + base
					for index := range aliases {
						aliases[index] = origins[0] + aliases[index]
					}
				}
			}
			return web.MCPPageData{Enabled: true, URL: base, Aliases: aliases, Tools: append([]web.Tool(nil), pageOptions.MCPTools...)}
		}
	}
	if pageOptions.SecurityHeadersFor == nil {
		pageOptions.SecurityHeadersFor = func(request *http.Request) http.Header {
			return securityHeadersFor(request, pageOptions.PublicURLs, nil)
		}
	}
	if pageOptions.ReportingHeadersFor == nil {
		pageOptions.ReportingHeadersFor = func(request *http.Request) http.Header {
			return reportingHeadersFor(request, pageOptions.PublicURLs, nil)
		}
	}
	pageOptions.LLMSRoutes = registry.Routes()
	public = web.NewHandler(pageOptions)
	apiHandler := registry.Handler()
	registeredRoutes := registry.Routes()
	mux := http.NewServeMux()
	mux.Handle("/api/", apiHandler)
	mux.Handle("/mcp", apiHandler)
	mux.Handle("/", public)
	if enabled {
		mux.HandleFunc("/healthz", func(writer http.ResponseWriter, request *http.Request) {
			clone := request.Clone(request.Context())
			clone.URL = request.URL.Clone()
			clone.URL.Path = "/server/healthz"
			public.ServeHTTP(writer, clone)
		})
	}
	var handler http.Handler = mux
	if pageOptions.DatabaseSyncing != nil {
		next := handler
		handler = http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			if request.Method != http.MethodGet && request.Method != http.MethodHead && request.Method != http.MethodOptions && pageOptions.DatabaseSyncing() {
				writer.Header().Set("Retry-After", "5")
				if strings.HasPrefix(request.URL.Path, "/api/") {
					_ = api.WriteError(writer, http.StatusServiceUnavailable, "MAINTENANCE", "Service unavailable", map[string]any{"reason": "database_sync"})
					return
				}
				writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
				writer.WriteHeader(http.StatusServiceUnavailable)
				_, _ = writer.Write([]byte("The service is temporarily unavailable.\n"))
				return
			}
			next.ServeHTTP(writer, request)
		})
	}
	if pageOptions.GeoIPMiddleware != nil {
		handler = pageOptions.GeoIPMiddleware(handler)
	}
	if pageOptions.RateLimitMiddleware != nil {
		handler = pageOptions.RateLimitMiddleware(handler)
	}
	if pageOptions.BlocklistMiddleware != nil {
		handler = pageOptions.BlocklistMiddleware(handler)
	}
	if pageOptions.AllowlistMiddleware != nil {
		handler = pageOptions.AllowlistMiddleware(handler)
	}
	handler = corsMiddleware(pageOptions.CORSPolicyFor, pageOptions.CORSPolicy, registeredRoutes, pageOptions, enabled)(handler)
	handler = responseHeadersMiddleware(pageOptions.SecurityHeadersFor, pageOptions.ReportingHeadersFor)(handler)
	headersFor := []func(*http.Request) http.Header{pageOptions.SecurityHeadersFor, pageOptions.ReportingHeadersFor}
	handler = PathSecurityMiddleware(handler, headersFor...)
	handler = URLNormalizeMiddleware(handler, headersFor...)
	if pageOptions.MetricsMiddleware != nil {
		handler = pageOptions.MetricsMiddleware(handler)
	}
	handler = auditUserAgentMiddleware(handler)
	handler = api.RequestIDMiddleware(nil)(handler)
	return suppressHeadBody(handler), registeredRoutes
}

func auditUserAgentMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		source := "web"
		if request.URL.Path == "/mcp" {
			source = "mcp"
		} else if strings.HasPrefix(request.URL.Path, "/api/") {
			source = "api"
		}
		ctx := database.WithAuditRequest(request.Context(), source, request.UserAgent())
		next.ServeHTTP(writer, request.WithContext(ctx))
	})
}

func responseHeadersMiddleware(configured ...func(*http.Request) http.Header) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			applyConfiguredResponseHeaders(writer, request, configured)
			next.ServeHTTP(writer, request)
		})
	}
}

func applyConfiguredResponseHeaders(writer http.ResponseWriter, request *http.Request, configured []func(*http.Request) http.Header) {
	for _, headersFor := range configured {
		if headersFor == nil {
			continue
		}
		for name, values := range headersFor(request) {
			for _, value := range values {
				writer.Header().Set(name, value)
			}
		}
	}
}

func registerMetricsRoutes(registry *api.Registry, options web.Options, authenticator api.Authenticator) error {
	if !options.MetricsEnabled {
		return nil
	}
	services := []struct {
		name    string
		handler http.Handler
		path    string
	}{
		{name: "prometheus", handler: options.MetricsPrometheus, path: "/api/v1/server/metrics/prometheus"},
		{name: "grafana", handler: options.MetricsGrafana, path: "/api/v1/server/metrics/grafana"},
		{name: "loki", handler: options.MetricsLoki, path: "/api/v1/server/metrics/loki"},
	}
	for _, service := range services {
		if service.handler == nil {
			continue
		}
		mode := api.AuthBearer
		authorize := func(actor auth.Actor) bool { return auth.AuthorizeMetrics(actor, service.name) == nil }
		if options.MetricsAllowUnauthenticated {
			mode = api.AuthPublic
			authorize = nil
		}
		contract := api.APIContract{OperationID: "getMetrics" + strings.ToUpper(service.name[:1]) + service.name[1:], Summary: "Internal " + service.name + " metrics service", Tags: []string{"monitoring"}}
		canonical := api.Route{Path: service.path, Method: http.MethodGet, Handler: service.handler, HeadHandler: service.handler, Auth: mode, Internal: true, Authorize: authorize, Description: contract.Summary, Contract: contract}
		if err := registry.Register(canonical); err != nil {
			return err
		}
		aliases := []string{}
		if service.name == "prometheus" {
			aliases = append(aliases, "/api/v1/server/metrics", "/api/metrics", "/api/metrics/prometheus")
		} else {
			aliases = append(aliases, "/api/metrics/"+service.name)
		}
		for _, path := range aliases {
			aliasContract := contract
			aliasContract.OperationID += "Alias" + strconv.Itoa(len(path))
			if err := registry.Register(api.Route{Path: path, Method: http.MethodGet, Handler: service.handler, HeadHandler: service.handler, AliasOf: service.path, Internal: true, Description: contract.Summary, Contract: aliasContract}); err != nil {
				return err
			}
		}
	}
	return nil
}

func protectMetricsHandler(handler http.Handler, service string, authenticator api.Authenticator, allowUnauthenticated bool) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if handler == nil {
			http.Error(writer, "metrics service unavailable", http.StatusServiceUnavailable)
			return
		}
		if request.Method != http.MethodGet && request.Method != http.MethodHead {
			writer.Header().Set("Allow", "GET, HEAD")
			http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !allowUnauthenticated {
			if authenticator == nil {
				writer.Header().Set("WWW-Authenticate", `Bearer realm="casai"`)
				http.Error(writer, "unauthorized", http.StatusUnauthorized)
				return
			}
			actor, err := authenticator.AuthenticateBearer(request.Header.Get("Authorization"))
			if err != nil {
				writer.Header().Set("WWW-Authenticate", `Bearer realm="casai", error="invalid_token"`)
				http.Error(writer, "unauthorized", http.StatusUnauthorized)
				return
			}
			if auth.AuthorizeMetrics(actor, service) != nil {
				writer.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
				http.Error(writer, "forbidden", http.StatusForbidden)
				return
			}
		}
		handler.ServeHTTP(writer, request)
	})
}

func findRoute(routes []api.Route, method, path string) *api.Route {
	for index := range routes {
		if routes[index].Method == method && routes[index].Path == path {
			return &routes[index]
		}
	}
	return nil
}

func writeHealth(writer http.ResponseWriter, request *http.Request, status string) {
	writeHealthPayload(writer, request, http.StatusOK, map[string]string{"status": status})
}

func writeHealthPayload(writer http.ResponseWriter, request *http.Request, statusCode int, payload any) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		writer.Header().Set("Allow", "GET, HEAD")
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(statusCode)
	if request.Method == http.MethodHead {
		return
	}
	_ = json.NewEncoder(writer).Encode(payload)
}
