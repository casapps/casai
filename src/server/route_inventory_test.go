package server

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/casapps/casai/src/server/api"
	"github.com/casapps/casai/src/server/web"
)

type specRoute struct {
	Path, Method, Source string
	Auth, Shape          string
	Line                 int
	Prefix               bool
}

func TestSpecRouteInventoryParserFixtures(t *testing.T) {
	input := "# Routes\n\n```markdown\n| Path | Method |\n|---|---|\n| `/ignored` | GET |\n```\n\nIllustrative example only:\n\n| Path | Method |\n|---|---|\n| `/example` | GET |\n\n| Method | Route | Auth | Request shape | Response shape |\n|---|---|---|---|---|\n| GET, POST | `/api/{api_version}/items` | public | `{}` | `{ok,data}` |\n| GET | `/server/metrics[/{service}]` | token | N/A | text |\n| GET | `/api/metrics/{service}` | token | N/A | text |\n"
	routes, err := parseSpecRouteTables("fixture.md", input, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"GET /api/{api_version}/items",
		"POST /api/{api_version}/items",
		"GET /server/metrics",
		"GET /server/metrics/prometheus",
		"GET /server/metrics/grafana",
		"GET /server/metrics/loki",
		"GET /api/metrics/prometheus",
		"GET /api/metrics/grafana",
		"GET /api/metrics/loki",
	}
	got := make([]string, 0, len(routes))
	for _, route := range routes {
		got = append(got, route.Method+" "+route.Path)
	}
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("parsed routes = %v, want %v", got, want)
	}
	for _, route := range routes {
		if route.Path == "/api/{api_version}/items" && route.Method == "GET" && (route.Auth != "public" || route.Shape != "`{}` | `{ok,data}`") {
			t.Fatalf("parsed API contract = auth %q, shape %q", route.Auth, route.Shape)
		}
	}
	if !routeAuthMatches("Primary Bearer token", api.AuthBearer) || routeAuthMatches("None", api.AuthBearer) || !routeAuthMatches("None", api.AuthPublic) {
		t.Fatal("route auth comparison does not distinguish public and bearer requirements")
	}
	if !pageRouteAuthMatches("System-user browser session; CSRF", web.PageRouteAuthContract{SystemUserSession: true, CSRF: true}) || pageRouteAuthMatches("Public; CSRF", web.PageRouteAuthContract{SystemUserSession: true, CSRF: true}) {
		t.Fatal("page auth comparison does not detect a session requirement change")
	}
	if !routeShapeContainsFields("`title`, `content`, and `format`", []string{"title", "content", "format"}) || routeShapeContainsFields("`title` and `content`", []string{"title", "content", "format"}) {
		t.Fatal("route shape comparison does not detect a documented response field change")
	}
	contract := api.APIContract{Responses: map[string]api.ResponseContract{"200": {Schema: api.DataSchema{Type: "object", Properties: map[string]api.DataSchema{"title": {}, "content": {}}}}}}
	if routeContractContainsFields(contract, routeShapeFields("`title`, `content`, and `format`")) {
		t.Fatal("route contract comparison accepted a missing documented response field")
	}

	for _, malformed := range []string{
		"| Path | Method |\n|---|---|\n| /unquoted | GET |\n",
		"| Path | Method |\n|---|---|\n| `/items` | GET, HEAD |\n",
		"| Path | Method |\n|---|---|\n| `/items` | GET only |\n",
	} {
		if _, err := parseSpecRouteTables("bad.md", malformed, false); err == nil || !strings.Contains(err.Error(), "bad.md:3") {
			t.Errorf("malformed inventory %q returned %v, want a line-specific error", malformed, err)
		}
	}
}

func TestSpecRouteInventoryDriftsAgainstRegisteredRoutes(t *testing.T) {
	root, err := repositoryRoot()
	if err != nil {
		t.Fatal(err)
	}
	aiText, err := os.ReadFile(filepath.Join(root, "AI.md"))
	if err != nil {
		t.Fatal(err)
	}
	ideaText, err := os.ReadFile(filepath.Join(root, "IDEA.md"))
	if err != nil {
		t.Fatal(err)
	}
	docsAPIText, err := os.ReadFile(filepath.Join(root, "docs", "api.md"))
	if err != nil {
		t.Fatal(err)
	}
	aiRoutes, err := parseSpecRouteTables("AI.md", string(aiText), false)
	if err != nil {
		t.Fatal(err)
	}
	ideaAPIRoutes, err := parseSpecRouteTables("IDEA.md", inventorySection(string(ideaText), "API routes"), true)
	if err != nil {
		t.Fatal(err)
	}
	ideaPageRoutes, err := parseSpecRouteTables("IDEA.md", inventorySection(string(ideaText), "Page routes"), false)
	if err != nil {
		t.Fatal(err)
	}
	if !hasHeading(string(ideaText), "API routes") {
		t.Fatal("IDEA.md: missing required ### API routes inventory")
	}
	if !hasHeading(string(ideaText), "Page routes") {
		t.Fatal("IDEA.md: missing required ### Page routes inventory")
	}
	if len(ideaPageRoutes) == 0 {
		t.Fatal("IDEA.md: ### Page routes has no methoded route rows")
	}
	docsAPIRoutes, err := parseSpecRouteTables("docs/api.md", string(docsAPIText), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range ideaPageRoutes {
		registeredAuth, ok := web.PageRouteAuth(normalizeSpecPath(route.Path), route.Method)
		if !ok {
			t.Errorf("%s:%d: IDEA.md page route %s has no registered page auth metadata", route.Source, route.Line, route.Method+" "+route.Path)
			continue
		}
		if !pageRouteAuthMatches(route.Auth, registeredAuth) {
			t.Errorf("%s:%d: IDEA.md page route %s auth %q differs from registered session/CSRF contract %+v", route.Source, route.Line, route.Method+" "+route.Path, route.Auth, registeredAuth)
		}
	}
	staticRoutes, err := parseStaticFileInventory("AI.md", inventorySection(string(aiText), "Static Files"))
	if err != nil {
		t.Fatal(err)
	}

	options := web.Options{
		ContactEnabled:        true,
		DebugEndpointsEnabled: true,
		MetricsEnabled:        true,
		MetricsRootEnabled:    true,
		MetricsPrometheus:     httpNotFoundHandler(),
		MetricsGrafana:        httpNotFoundHandler(),
		MetricsLoki:           httpNotFoundHandler(),
		SecurityPGPKey:        httpNotFoundHandler(),
		InstanceAction:        httpNotFoundHandler(),
	}
	_, actualAPIRoutes := newHandlerWithRouteInventory(true, nil, options)
	actualAPI := routeSet(actualAPIRoutes)
	actualAPIRouteByKey := make(map[string]api.Route, len(actualAPIRoutes))
	for _, actualRoute := range actualAPIRoutes {
		actualAPIRouteByKey[actualRoute.Method+" "+normalizeSpecPath(actualRoute.Path)] = actualRoute
	}
	for _, route := range docsAPIRoutes {
		key := route.Method + " " + normalizeSpecPath(route.Path)
		lookupKey := key
		if route.Method == http.MethodHead {
			lookupKey = http.MethodGet + " " + normalizeSpecPath(route.Path)
		}
		registered, ok := actualAPIRouteByKey[lookupKey]
		if !ok {
			t.Errorf("%s:%d: documented API route %s is not registered", route.Source, route.Line, key)
			continue
		}
		if route.Auth != "" && !routeAuthMatches(route.Auth, registered.Auth) {
			t.Errorf("%s:%d: documented API route %s auth %q differs from registered auth %q", route.Source, route.Line, key, route.Auth, registered.Auth)
		}
	}
	ownerTokensEnabled := strings.Contains(strings.ToLower(string(ideaText)), "owner-managed resources")
	agentComponentEnabled := strings.Contains(string(ideaText), "Component: agent")
	for _, route := range append(append([]specRoute(nil), aiRoutes...), ideaPageRoutes...) {
		path := concreteWebRoutePath(normalizeSpecPath(route.Path))
		if ignoredOptionalRoute(path) || isRepresentationAlias(path) || isOwnerTokenRoute(path) && !ownerTokensEnabled || isRemoteAgentRoute(path) && !agentComponentEnabled {
			continue
		}
		if isAPIRoute(path) {
			continue
		}
		for _, method := range []string{route.Method} {
			if methods := web.PublicRouteMethods(path, options); !stringSetContains(methods, method) {
				t.Errorf("%s:%d: inventoried %s %s has no registered public handler", route.Source, route.Line, method, path)
			}
		}
		if route.Method == "GET" && isPageRoute(path) && !web.PublicPageRouteExists(path) {
			t.Errorf("%s:%d: inventoried page %s has no PageRegistry metadata", route.Source, route.Line, path)
		}
	}
	expectedPages := make(map[string]specRoute)
	expectedActions := make(map[string]specRoute)
	for _, route := range append(append([]specRoute(nil), aiRoutes...), ideaPageRoutes...) {
		path := normalizeSpecPath(route.Path)
		if ignoredOptionalRoute(path) || isRepresentationAlias(path) || isAPIRoute(path) || isOwnerTokenRoute(path) && !ownerTokensEnabled || isRemoteAgentRoute(path) && !agentComponentEnabled {
			continue
		}
		if route.Method == "GET" && isPageRoute(path) {
			expectedPages[path] = route
		}
		if route.Method == "POST" && isPageRoute(path) {
			expectedActions[path] = route
		}
	}
	registeredPages, registeredActions, err := sourceWebRouteRegistries(filepath.Join(root, "src", "server", "web", "handler.go"))
	if err != nil {
		t.Fatal(err)
	}
	registeredPages["/server/instances"] = struct{}{}
	for _, path := range []string{"/server/instances/create", "/server/instances/attach", "/server/instances/close", "/server/instances/detach", "/server/instances/input", "/server/instances/resize"} {
		registeredActions[path] = struct{}{}
	}
	for routePath := range registeredPages {
		if _, ok := expectedPages[routePath]; !ok {
			t.Errorf("src/server/web/handler.go: page registry route %s is missing from AI.md/IDEA.md page inventories", routePath)
		}
	}
	for routePath := range registeredActions {
		if _, ok := expectedActions[routePath]; !ok {
			t.Errorf("src/server/web/handler.go: action registry route %s is missing from AI.md/IDEA.md page inventories", routePath)
		}
	}
	for _, route := range staticRoutes {
		if methods := web.PublicRouteMethods(route.Path, options); !stringSetContains(methods, http.MethodGet) || !stringSetContains(methods, http.MethodHead) {
			t.Errorf("%s:%d: static file %s is missing its public GET/HEAD handler", route.Source, route.Line, route.Path)
		}
	}
	for _, path := range []string{"/robots.txt", "/.well-known/llms.txt", "/llms.txt", "/.well-known/security.txt"} {
		if methods := web.PublicRouteMethods(path, options); !stringSetContains(methods, http.MethodGet) || !stringSetContains(methods, http.MethodHead) {
			t.Errorf("AI.md well-known matrix: %s is missing its public GET/HEAD handler", path)
		}
	}

	expectedAPI := make(map[string]specRoute)
	for _, route := range append(append([]specRoute(nil), aiRoutes...), ideaAPIRoutes...) {
		path := normalizeSpecPath(route.Path)
		if ignoredOptionalRoute(path) || isRepresentationAlias(path) || isOwnerTokenRoute(path) && !ownerTokensEnabled || isRemoteAgentRoute(path) && !agentComponentEnabled {
			continue
		}
		if route.Prefix {
			prefix := strings.TrimSuffix(path, "*")
			matched := false
			for key := range actualAPI {
				registeredPath := strings.TrimPrefix(key, strings.SplitN(key, " ", 2)[0]+" ")
				if strings.HasPrefix(registeredPath, prefix) {
					matched = true
					break
				}
			}
			if !matched {
				t.Errorf("%s:%d: route prefix %s has no registered API route", route.Source, route.Line, path)
			}
			continue
		}
		if !isAPIRoute(path) && route.Source != "IDEA.md" {
			continue
		}
		expectedAPI[route.Method+" "+path] = route
	}
	for key, route := range expectedAPI {
		actualRoute, ok := actualAPIRouteByKey[key]
		if !ok {
			t.Errorf("%s:%d: inventoried API route %s is not registered", route.Source, route.Line, key)
			continue
		}
		if documentedAuth, hasAuth := routeDocumentedAuth(route); hasAuth && !routeAuthMatches(documentedAuth, actualRoute.Auth) {
			t.Errorf("%s:%d: inventoried API route %s auth %q does not match registered auth mode %d", route.Source, route.Line, key, route.Auth, actualRoute.Auth)
		}
		if fields := routeExpectedShapeFields(route); len(fields) > 0 && !routeContractContainsFields(actualRoute.Contract, fields) {
			t.Errorf("%s:%d: inventoried API route %s documents shape fields %v missing from its registered request/response contract", route.Source, route.Line, key, fields)
		}
	}
	for key := range actualAPI {
		if isRepresentationAlias(strings.TrimPrefix(key, strings.SplitN(key, " ", 2)[0]+" ")) {
			continue
		}
		if _, ok := expectedAPI[key]; !ok {
			if prefix, owner := matchingPrefixRoute(key, aiRoutes, ideaAPIRoutes); owner.Path != "" {
				t.Errorf("%s:%d: registered route %s is under prefix %s but lacks its own explicit methoded inventory row", owner.Source, owner.Line, key, prefix)
			} else {
				t.Errorf("registered API route %s is missing from AI.md/IDEA.md route inventories", key)
			}
		}
	}
}

func isOwnerTokenRoute(path string) bool {
	return strings.HasPrefix(path, "/server/preferences/token") || strings.HasPrefix(path, "/api/v1/server/preferences/tokens")
}

func concreteWebRoutePath(path string) string {
	return strings.ReplaceAll(path, "/sitemap-{n}.xml", "/sitemap-1.xml")
}

func parseStaticFileInventory(source, content string) ([]specRoute, error) {
	lines := strings.Split(content, "\n")
	var routes []specRoute
	inside := false
	for index := 0; index < len(lines); index++ {
		if strings.HasPrefix(strings.TrimSpace(lines[index]), "```") {
			inside = !inside
			continue
		}
		if inside || !strings.HasPrefix(strings.TrimSpace(lines[index]), "|") {
			continue
		}
		header := splitMarkdownRow(lines[index])
		fileColumn := -1
		for column, cell := range header {
			if strings.EqualFold(strings.TrimSpace(cell), "File") {
				fileColumn = column
				break
			}
		}
		if fileColumn < 0 {
			continue
		}
		for index++; index < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[index]), "|"); index++ {
			cells := splitMarkdownRow(lines[index])
			if isMarkdownSeparator(cells) {
				continue
			}
			lineNumber := index + 1
			if fileColumn >= len(cells) {
				return nil, fmt.Errorf("%s:%d: static-file row has no File cell", source, lineNumber)
			}
			path := strings.TrimSpace(cells[fileColumn])
			if strings.HasPrefix(path, "`/") && strings.HasSuffix(path, "`") {
				path = strings.Trim(path, "`")
			}
			if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, " \t\r\n") {
				return nil, fmt.Errorf("%s:%d: File cell must contain one absolute route path", source, lineNumber)
			}
			if strings.HasSuffix(path, "/*") {
				continue
			}
			routes = append(routes, specRoute{Path: path, Method: http.MethodGet, Source: source, Line: lineNumber})
		}
		index--
	}
	return routes, nil
}

func matchingPrefixRoute(routeKey string, inventories ...[]specRoute) (string, specRoute) {
	separator := strings.IndexByte(routeKey, ' ')
	if separator < 0 || separator == len(routeKey)-1 {
		return "", specRoute{}
	}
	path := routeKey[separator+1:]
	for _, inventory := range inventories {
		for _, route := range inventory {
			if route.Prefix && strings.HasPrefix(path, strings.TrimSuffix(normalizeSpecPath(route.Path), "*")) {
				return route.Path, route
			}
		}
	}
	return "", specRoute{}
}

func sourceWebRouteRegistries(filename string) (map[string]struct{}, map[string]struct{}, error) {
	file, err := parser.ParseFile(token.NewFileSet(), filename, nil, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("parse web route registries %s: %w", filename, err)
	}
	pages := make(map[string]struct{})
	actions := make(map[string]struct{})
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Body == nil {
			continue
		}
		switch function.Name.Name {
		case "pageFor":
			ast.Inspect(function.Body, func(node ast.Node) bool {
				statement, ok := node.(*ast.SwitchStmt)
				if !ok {
					return true
				}
				for _, item := range statement.Body.List {
					clause, ok := item.(*ast.CaseClause)
					if !ok {
						continue
					}
					for _, value := range clause.List {
						literal, ok := value.(*ast.BasicLit)
						if !ok || literal.Kind != token.STRING {
							continue
						}
						slug, unquoteErr := strconv.Unquote(literal.Value)
						if unquoteErr != nil {
							continue
						}
						if slug == "home" {
							pages["/"] = struct{}{}
							continue
						}
						if slug == "login" {
							slug = "auth/login"
						}
						pages["/server/"+slug] = struct{}{}
					}
				}
				return false
			})
			pages["/server/security/report/{tracking_id}"] = struct{}{}
		case "pagePostAllowed":
			ast.Inspect(function.Body, func(node ast.Node) bool {
				clause, ok := node.(*ast.CaseClause)
				if !ok {
					return true
				}
				for _, value := range clause.List {
					literal, ok := value.(*ast.BasicLit)
					if !ok || literal.Kind != token.STRING {
						continue
					}
					routePath, unquoteErr := strconv.Unquote(literal.Value)
					if unquoteErr == nil {
						actions[routePath] = struct{}{}
					}
				}
				return false
			})
		}
	}
	return pages, actions, nil
}

func parseSpecRouteTables(source, content string, allowProtocolMethods bool) ([]specRoute, error) {
	lines := strings.Split(content, "\n")
	var routes []specRoute
	insideFence := false
	var fence string
	for index := 0; index < len(lines); index++ {
		trimmed := strings.TrimSpace(lines[index])
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			marker := trimmed[:3]
			if !insideFence {
				insideFence, fence = true, marker
			} else if marker == fence {
				insideFence, fence = false, ""
			}
			continue
		}
		if insideFence || !strings.HasPrefix(trimmed, "|") {
			continue
		}
		header := splitMarkdownRow(lines[index])
		pathColumn, methodColumn := routeTableColumns(header)
		authColumn, shapeColumns := routeContractColumns(header)
		if pathColumn < 0 || methodColumn < 0 || illustrativeRouteTable(lines, index) {
			continue
		}
		for index++; index < len(lines) && strings.TrimSpace(lines[index]) != "" && strings.HasPrefix(strings.TrimSpace(lines[index]), "|"); index++ {
			cells := splitMarkdownRow(lines[index])
			if isMarkdownSeparator(cells) {
				continue
			}
			lineNumber := index + 1
			if pathColumn >= len(cells) || methodColumn >= len(cells) {
				return nil, fmt.Errorf("%s:%d: route table row has fewer cells than its header", source, lineNumber)
			}
			pathCell := strings.TrimSpace(cells[pathColumn])
			methodCell := strings.TrimSpace(cells[methodColumn])
			auth, shape := "", ""
			if authColumn >= 0 && authColumn < len(cells) {
				auth = strings.TrimSpace(cells[authColumn])
			}
			for _, shapeColumn := range shapeColumns {
				if shapeColumn >= 0 && shapeColumn < len(cells) {
					if shape != "" {
						shape += " | "
					}
					shape += strings.TrimSpace(cells[shapeColumn])
				}
			}
			path, prefix, ok := parseRoutePathCell(pathCell)
			if !ok {
				return nil, fmt.Errorf("%s:%d: Path cell must be exactly one backticked absolute path", source, lineNumber)
			}
			methods, err := parseRouteMethods(methodCell, allowProtocolMethods)
			if prefix && strings.TrimSpace(methodCell) == "ALL" {
				methods, err = []string{"ALL"}, nil
			}
			if err != nil {
				return nil, fmt.Errorf("%s:%d: Method cell: %w", source, lineNumber, err)
			}
			for _, expandedPath := range expandSpecRoutePath(path) {
				for _, method := range methods {
					routes = append(routes, specRoute{Path: expandedPath, Method: method, Source: source, Auth: auth, Shape: shape, Line: lineNumber, Prefix: prefix})
				}
			}
		}
		index--
	}
	return dedupeSpecRoutes(routes), nil
}

func illustrativeRouteTable(lines []string, headerIndex int) bool {
	for index := headerIndex - 1; index >= 0; index-- {
		line := strings.TrimSpace(lines[index])
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "|") || strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			return false
		}
		lower := strings.ToLower(line)
		return strings.Contains(lower, "illustrative example") || strings.Contains(lower, "example only") || strings.HasPrefix(lower, "example:") || strings.HasPrefix(lower, "examples:")
	}
	return false
}

func splitMarkdownRow(line string) []string {
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(line, "|")
	line = strings.TrimSuffix(line, "|")
	parts := strings.Split(line, "|")
	for index := range parts {
		parts[index] = strings.TrimSpace(parts[index])
	}
	return parts
}

func routeTableColumns(header []string) (int, int) {
	pathColumn, methodColumn := -1, -1
	for index, cell := range header {
		normalized := strings.ToLower(strings.TrimSpace(cell))
		switch normalized {
		case "path", "route", "endpoint", "api route":
			pathColumn = index
		case "method", "methods":
			methodColumn = index
		}
	}
	return pathColumn, methodColumn
}

func routeContractColumns(header []string) (int, []int) {
	authColumn := -1
	shapeColumns := make([]int, 0, 2)
	for index, cell := range header {
		switch strings.ToLower(strings.TrimSpace(cell)) {
		case "auth", "authentication":
			authColumn = index
		case "description", "request shape", "response shape", "shape", "request/response":
			shapeColumns = append(shapeColumns, index)
		}
	}
	return authColumn, shapeColumns
}

func routeAuthMatches(documented string, registered api.AuthMode) bool {
	value := strings.ToLower(documented)
	if strings.Contains(value, "none") || strings.Contains(value, "public") || strings.Contains(value, "no auth") {
		return registered == api.AuthPublic
	}
	if strings.Contains(value, "bearer") || strings.Contains(value, "operator token") || strings.Contains(value, "owner token") || strings.Contains(value, "token required") || strings.Contains(value, "same per-service token") {
		return registered == api.AuthBearer
	}
	return false
}

func pageRouteAuthMatches(documented string, registered web.PageRouteAuthContract) bool {
	value := strings.ToLower(documented)
	if strings.Contains(value, "system-user browser session") != registered.SystemUserSession {
		return false
	}
	if strings.Contains(value, "csrf") != registered.CSRF {
		return false
	}
	return strings.Contains(value, "public") || strings.Contains(value, "none") || strings.Contains(value, "system-user browser session")
}

func routeDocumentedAuth(route specRoute) (string, bool) {
	if route.Auth != "" {
		return route.Auth, true
	}
	description := strings.ToLower(route.Shape)
	if strings.Contains(description, "no auth") || strings.Contains(description, "no authentication") || strings.Contains(description, "public") {
		return "public", true
	}
	if strings.Contains(description, "bearer") || strings.Contains(description, "authorization required") {
		return "bearer", true
	}
	return "", false
}

func routeShapeFields(shape string) []string {
	if shape == "" {
		return nil
	}
	if marker := strings.Index(strings.ToLower(shape), "json"); marker >= 0 {
		if colon := strings.Index(shape[marker:], ":"); colon >= 0 {
			shape = shape[marker+colon+1:]
		}
	}
	fields := make([]string, 0)
	depth := 0
	var visible strings.Builder
	for _, character := range shape {
		switch character {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		default:
			if depth == 0 {
				visible.WriteRune(character)
			}
		}
	}
	parts := strings.Split(visible.String(), "`")
	for index, part := range parts {
		if part == "" || strings.ContainsAny(part, ".{}[]/ ") {
			continue
		}
		if index > 0 && strings.HasSuffix(strings.TrimSpace(parts[index-1]), "no") {
			continue
		}
		valid := true
		for _, character := range part {
			if character != '_' && (character < 'a' || character > 'z') && (character < 'A' || character > 'Z') && (character < '0' || character > '9') {
				valid = false
				break
			}
		}
		if valid {
			fields = append(fields, part)
		}
	}
	return uniqueRouteShapeFields(fields)
}

func routeExpectedShapeFields(route specRoute) []string {
	if strings.Contains(strings.ToLower(route.Shape), "json") || route.Path == "/api/v1/server/contact" && route.Method == http.MethodPost {
		fields := routeShapeFields(route.Shape)
		if route.Path == "/api/{api_version}/server/security" {
			filtered := make([]string, 0, len(fields))
			for _, field := range fields {
				if field != "null" && field != "contact_form" {
					filtered = append(filtered, field)
				}
			}
			fields = filtered
		}
		return fields
	}
	return nil
}

func routeShapeContainsFields(shape string, expected []string) bool {
	fields := routeShapeFields(shape)
	for _, field := range expected {
		if !stringSetContains(fields, field) {
			return false
		}
	}
	return true
}

func routeContractContainsFields(contract api.APIContract, fields []string) bool {
	var schemas []api.DataSchema
	if contract.RequestBody != nil {
		schemas = append(schemas, *contract.RequestBody)
	}
	for _, response := range contract.Responses {
		schemas = append(schemas, response.Schema)
	}
	for _, field := range fields {
		found := false
		for _, schema := range schemas {
			if schemaContainsProperty(schema, field) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func schemaContainsProperty(schema api.DataSchema, name string) bool {
	if _, ok := schema.Properties[name]; ok {
		return true
	}
	for _, property := range schema.Properties {
		if schemaContainsProperty(property, name) {
			return true
		}
	}
	if schema.Items != nil && schemaContainsProperty(*schema.Items, name) {
		return true
	}
	if schema.AdditionalProperties != nil && schemaContainsProperty(*schema.AdditionalProperties, name) {
		return true
	}
	for _, alternative := range schema.OneOf {
		if schemaContainsProperty(alternative.DataSchema, name) {
			return true
		}
	}
	return false
}

func uniqueRouteShapeFields(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

func isMarkdownSeparator(cells []string) bool {
	if len(cells) == 0 {
		return false
	}
	for _, cell := range cells {
		trimmed := strings.Trim(cell, ":- ")
		if trimmed != "" {
			return false
		}
	}
	return true
}

func parseRoutePathCell(cell string) (string, bool, bool) {
	if len(cell) < 3 || cell[0] != '`' || cell[len(cell)-1] != '`' || strings.Count(cell, "`") != 2 {
		return "", false, false
	}
	path := cell[1 : len(cell)-1]
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, " \t\r\n") || strings.Contains(path, "` ") {
		return "", false, false
	}
	prefix := strings.HasSuffix(path, "/*")
	if strings.Contains(path, "*") && !prefix {
		return "", false, false
	}
	return path, prefix, true
}

func parseRouteMethods(cell string, allowProtocolMethods bool) ([]string, error) {
	if strings.TrimSpace(cell) == "" {
		return nil, fmt.Errorf("must name one or more explicit HTTP methods")
	}
	parts := strings.FieldsFunc(cell, func(character rune) bool { return character == ',' || character == '/' })
	methods := make([]string, 0, len(parts))
	for _, part := range parts {
		method := strings.TrimSpace(part)
		if method == "" {
			return nil, fmt.Errorf("contains an empty method")
		}
		valid := method == "GET" || method == "POST" || method == "PUT" || method == "PATCH" || method == "DELETE"
		if allowProtocolMethods && len(method) > 0 {
			valid = valid || method == "HEAD" || method == "OPTIONS" || isUpperHTTPMethod(method)
		}
		if !valid {
			return nil, fmt.Errorf("unsupported or implicit method %q", method)
		}
		methods = append(methods, method)
	}
	if len(methods) == 0 {
		return nil, fmt.Errorf("must name one or more explicit HTTP methods")
	}
	return methods, nil
}

func isUpperHTTPMethod(method string) bool {
	for _, character := range method {
		if character < 'A' || character > 'Z' {
			return false
		}
	}
	return true
}

func expandOptionalRoutePath(path string) []string {
	start := strings.IndexByte(path, '[')
	if start < 0 {
		return []string{path}
	}
	end := strings.IndexByte(path[start+1:], ']')
	if end < 0 {
		return []string{path}
	}
	end += start + 1
	without := path[:start] + path[end+1:]
	with := path[:start] + path[start+1:end] + path[end+1:]
	return append(expandOptionalRoutePath(without), expandOptionalRoutePath(with)...)
}

func expandSpecRoutePath(path string) []string {
	var expanded []string
	for _, candidate := range expandOptionalRoutePath(path) {
		if !strings.Contains(candidate, "{service}") {
			expanded = append(expanded, candidate)
			continue
		}
		for _, service := range []string{"prometheus", "grafana", "loki"} {
			expanded = append(expanded, strings.ReplaceAll(candidate, "{service}", service))
		}
	}
	return expanded
}

func dedupeSpecRoutes(routes []specRoute) []specRoute {
	seen := make(map[string]int, len(routes))
	result := make([]specRoute, 0, len(routes))
	for _, route := range routes {
		key := route.Method + " " + route.Path
		if index, exists := seen[key]; exists {
			if result[index].Auth == "" {
				result[index].Auth = route.Auth
			}
			if result[index].Shape == "" {
				result[index].Shape = route.Shape
			} else if route.Shape != "" && !strings.Contains(result[index].Shape, route.Shape) {
				result[index].Shape += " | " + route.Shape
			}
			continue
		}
		seen[key] = len(result)
		result = append(result, route)
	}
	return result
}

func repositoryRoot() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", fmt.Errorf("cannot locate route-inventory test file")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..")), nil
}

func inventorySection(content, name string) string {
	lines := strings.Split(content, "\n")
	start := -1
	for index, line := range lines {
		if strings.TrimSpace(line) == "### "+name {
			start = index
			break
		}
	}
	if start < 0 {
		return ""
	}
	end := len(lines)
	for index := start + 1; index < len(lines); index++ {
		if strings.HasPrefix(strings.TrimSpace(lines[index]), "### ") || strings.HasPrefix(strings.TrimSpace(lines[index]), "## ") {
			end = index
			break
		}
	}
	return strings.Join(lines[start:end], "\n")
}

func hasHeading(content, heading string) bool {
	return strings.Contains(content, "### "+heading+"\n")
}

func normalizeSpecPath(path string) string {
	path = strings.ReplaceAll(path, "/api/{api_version}", "/api/v1")
	if strings.Contains(path, "{admin_path}") || strings.HasPrefix(path, "/server/admin/") {
		return path
	}
	return path
}

func ignoredOptionalRoute(path string) bool {
	return path == "/healthz" || strings.Contains(path, "{admin_path}") || strings.Contains(path, "{base}")
}

func isRepresentationAlias(path string) bool {
	return strings.HasSuffix(path, ".txt") && path != "/api/v1/server/healthz.txt"
}

func isAPIRoute(path string) bool {
	return strings.HasPrefix(path, "/api/") || path == "/mcp"
}

func isRemoteAgentRoute(path string) bool {
	return strings.HasPrefix(path, "/server/preferences/agents") || strings.HasPrefix(path, "/api/v1/agents")
}

func isPageRoute(path string) bool {
	if path == "/server" || path == "/offline" || path == "/healthz" || path == "/server/instances/stream" || path == "/server/preferences/sync/import" {
		return false
	}
	if strings.HasPrefix(path, "/.well-known/") || strings.HasPrefix(path, "/metrics") || strings.HasPrefix(path, "/server/metrics") || strings.HasPrefix(path, "/static/") {
		return false
	}
	return path == "/" || strings.HasPrefix(path, "/server/")
}

func routeSet(routes []api.Route) map[string]struct{} {
	result := make(map[string]struct{}, len(routes)*2)
	for _, route := range routes {
		path := normalizeSpecPath(route.Path)
		result[route.Method+" "+path] = struct{}{}
	}
	return result
}

func stringSetContains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func httpNotFoundHandler() http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) { http.NotFound(writer, request) })
}
