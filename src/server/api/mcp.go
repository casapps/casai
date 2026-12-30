package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

// MCPProtocolVersion is the sole supported MCP transport protocol revision.
const MCPProtocolVersion = "2026-07-28"

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Meta    struct {
		ProtocolVersion string `json:"io.modelcontextprotocol/protocolVersion"`
	} `json:"_meta"`
}

type mcpToolCallParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

type mcpToolResult struct {
	Content []map[string]string `json:"content"`
	IsError bool                `json:"isError,omitempty"`
}

// RegisterMCPRoutes mounts the mandatory Streamable HTTP endpoint and its two
// direct aliases. Every request requires an API bearer token.
func (registry *Registry) RegisterMCPRoutes() error {
	version := registry.options.APIVersion
	if version == "" {
		version = "v1"
	}
	handler := http.HandlerFunc(registry.serveMCP)
	canonical := "/api/" + version + "/server/mcp"
	contract := APIContract{OperationID: "postMCP", Summary: "MCP Streamable HTTP transport", Tags: []string{"mcp"}, MCPExclude: true, RequestBody: mcpRequestSchema(), Responses: map[string]ResponseContract{"200": {Description: "MCP JSON-RPC response", ContentType: "application/json", Schema: mcpResponseSchema()}, "400": {Description: "Invalid MCP request", ContentType: "application/json", Schema: mcpResponseSchema()}, "401": {Description: "Bearer authentication required", ContentType: "application/json", Schema: mcpResponseSchema()}, "403": {Description: "Request origin or token scope is not allowed", ContentType: "application/json", Schema: mcpResponseSchema()}, "404": {Description: "Unknown MCP method", ContentType: "application/json", Schema: mcpResponseSchema()}, "405": {Description: "Only POST is allowed", ContentType: "application/json", Schema: mcpResponseSchema()}}}
	if err := registry.Register(Route{Path: canonical, Method: http.MethodPost, Handler: handler, Auth: AuthBearer, Description: "MCP Streamable HTTP transport", Contract: contract}); err != nil {
		return err
	}
	for _, alias := range []struct{ path, operationID string }{{"/api/mcp", "postMCPAPI"}, {"/mcp", "postMCPRootAlias"}} {
		if err := registry.Register(Route{Path: alias.path, Method: http.MethodPost, Handler: handler, Auth: AuthBearer, AliasOf: canonical, Description: "MCP endpoint alias", Contract: APIContract{OperationID: alias.operationID, Summary: "MCP endpoint alias", Tags: []string{"mcp"}, MCPExclude: true, Responses: contract.Responses}}); err != nil {
			return err
		}
	}
	return nil
}

func mcpRequestSchema() *DataSchema {
	anyValue := DataSchema{}
	return &DataSchema{
		Type:     "object",
		Required: []string{"jsonrpc", "method"},
		Properties: map[string]DataSchema{
			"jsonrpc": {Type: "string", Enum: []string{"2.0"}},
			"id":      anyValue,
			"method":  {Type: "string"},
			"params":  {Type: "object", AdditionalProperties: &anyValue},
			"_meta": {Type: "object", Properties: map[string]DataSchema{
				"io.modelcontextprotocol/protocolVersion": {Type: "string", Enum: []string{MCPProtocolVersion}},
			}},
		},
	}
}

func mcpResponseSchema() DataSchema {
	anyValue := DataSchema{}
	return DataSchema{
		Type:     "object",
		Required: []string{"jsonrpc", "id"},
		Properties: map[string]DataSchema{
			"jsonrpc": {Type: "string", Enum: []string{"2.0"}},
			"id":      anyValue,
			"result":  anyValue,
			"error":   {Type: "object", Required: []string{"code", "message"}, Properties: map[string]DataSchema{"code": {Type: "integer", Format: "int32"}, "message": {Type: "string"}}},
		},
	}
}

func (registry *Registry) serveMCP(writer http.ResponseWriter, request *http.Request) {
	actor, _ := ActorFromContext(request.Context())
	request.Body = http.MaxBytesReader(writer, request.Body, 1<<20)
	var input mcpRequest
	decoder := json.NewDecoder(request.Body)
	decoder.UseNumber()
	if err := decoder.Decode(&input); err != nil {
		var sizeError *http.MaxBytesError
		if errors.As(err, &sizeError) {
			writeMCPError(writer, http.StatusRequestEntityTooLarge, nil, -32700, "Request body is too large")
			return
		}
		writeMCPError(writer, http.StatusBadRequest, nil, -32700, "Parse error")
		return
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		writeMCPError(writer, http.StatusBadRequest, input.ID, -32700, "Parse error")
		return
	}
	if input.JSONRPC != "2.0" || input.Method == "" {
		writeMCPError(writer, http.StatusBadRequest, input.ID, -32600, "Invalid Request")
		return
	}
	if input.Method == "initialize" || request.Header.Get("MCP-Protocol-Version") != MCPProtocolVersion || input.Meta.ProtocolVersion != MCPProtocolVersion {
		writeMCPError(writer, http.StatusBadRequest, input.ID, -32000, "UnsupportedProtocolVersionError: supported version is "+MCPProtocolVersion)
		return
	}
	if len(input.ID) == 0 || string(input.ID) == "null" {
		writeMCPError(writer, http.StatusBadRequest, nil, -32600, "Invalid Request")
		return
	}
	requestID := bytes.TrimSpace(input.ID)
	if len(requestID) == 0 || requestID[0] != '"' && requestID[0] != '-' && (requestID[0] < '0' || requestID[0] > '9') {
		writeMCPError(writer, http.StatusBadRequest, nil, -32600, "Invalid Request")
		return
	}
	if request.Header.Get("Mcp-Method") != input.Method {
		writeMCPError(writer, http.StatusBadRequest, input.ID, -32020, "HeaderMismatch")
		return
	}
	switch input.Method {
	case "tools/list":
		tools, err := BuildMCPTools(registry.Routes())
		if err != nil {
			writeMCPError(writer, http.StatusInternalServerError, input.ID, -32603, "Internal error")
			return
		}
		visible := make([]map[string]any, 0, len(tools))
		for _, tool := range tools {
			route, ok := registry.byKey[tool.Method+" "+tool.Path]
			if !ok || route.Contract.ServiceAuth || route.Authorize != nil && !route.Authorize(actor) {
				continue
			}
			visible = append(visible, mcpToolDocument(tool, route.Contract))
		}
		writeMCPResult(writer, input.ID, map[string]any{"tools": visible})
	case "tools/call":
		var params mcpToolCallParams
		if json.Unmarshal(input.Params, &params) != nil || params.Name == "" {
			writeMCPError(writer, http.StatusBadRequest, input.ID, -32602, "Invalid params")
			return
		}
		headerName, nameOK := decodeMCPName(request.Header.Get("Mcp-Name"))
		if !nameOK || headerName != params.Name {
			writeMCPError(writer, http.StatusBadRequest, input.ID, -32020, "HeaderMismatch")
			return
		}
		tool, route, ok := registry.findMCPTool(params.Name)
		if !ok {
			writeMCPError(writer, http.StatusNotFound, input.ID, -32601, "Tool not found")
			return
		}
		if route.Contract.ServiceAuth || route.Authorize != nil && !route.Authorize(actor) {
			writeMCPError(writer, http.StatusForbidden, input.ID, -32003, "Insufficient permissions")
			return
		}
		result, status, err := registry.callMCPTool(request, tool, route, params.Arguments)
		if err != nil || status >= 400 {
			message := "Tool call failed"
			if err == nil && len(result) > 0 {
				message = string(result)
			}
			writeMCPResult(writer, input.ID, mcpToolResult{Content: []map[string]string{{"type": "text", "text": message}}, IsError: true})
			return
		}
		writeMCPResult(writer, input.ID, mcpToolResult{Content: []map[string]string{{"type": "text", "text": string(result)}}})
	default:
		writeMCPError(writer, http.StatusNotFound, input.ID, -32601, "Method not found")
	}
}

func decodeMCPName(value string) (string, bool) {
	if strings.HasPrefix(value, "=?base64?") && strings.HasSuffix(value, "?=") {
		encoded := strings.TrimSuffix(strings.TrimPrefix(value, "=?base64?"), "?=")
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return "", false
		}
		return string(decoded), true
	}
	for _, character := range value {
		if character > 0x7f {
			return "", false
		}
	}
	return value, value != ""
}

func (registry *Registry) mcpOriginAllowed(request *http.Request) bool {
	origin := request.Header.Get("Origin")
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme != "http" && parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	candidates := append([]string(nil), registry.options.MCPOrigins...)
	if registry.options.PublicURLs != nil {
		candidates = append(candidates, registry.options.PublicURLs(request)...)
	}
	for _, candidate := range candidates {
		resolved, parseErr := url.Parse(candidate)
		if parseErr == nil && resolved.Path == "" && resolved.RawQuery == "" && resolved.Fragment == "" && strings.EqualFold(parsed.Scheme, resolved.Scheme) && strings.EqualFold(parsed.Host, resolved.Host) {
			return true
		}
	}
	return false
}

func (registry *Registry) findMCPTool(name string) (MCPTool, Route, bool) {
	tools, err := BuildMCPTools(registry.Routes())
	if err != nil {
		return MCPTool{}, Route{}, false
	}
	for _, tool := range tools {
		if tool.Name == name {
			route, ok := registry.byKey[tool.Method+" "+tool.Path]
			return tool, route, ok
		}
	}
	return MCPTool{}, Route{}, false
}

func (registry *Registry) callMCPTool(parent *http.Request, tool MCPTool, route Route, arguments map[string]any) ([]byte, int, error) {
	values := make(url.Values)
	path := route.Path
	for _, parameter := range route.Contract.Parameters {
		value, exists := arguments[parameter.Name]
		if !exists && parameter.Required {
			return nil, http.StatusBadRequest, errors.New("missing required argument")
		}
		if !exists {
			continue
		}
		text, err := jsonScalar(value)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		switch parameter.In {
		case "path":
			path = strings.ReplaceAll(path, "{"+parameter.Name+"}", url.PathEscape(text))
		case "query":
			values.Set(parameter.Name, text)
		default:
			return nil, http.StatusBadRequest, errors.New("unsupported tool parameter")
		}
	}
	if strings.Contains(path, "{") {
		return nil, http.StatusBadRequest, errors.New("missing path argument")
	}
	var body io.Reader
	if route.Contract.RequestBody != nil {
		bodyArguments := make(map[string]any, len(arguments))
		for name, value := range arguments {
			bodyArguments[name] = value
		}
		for _, parameter := range route.Contract.Parameters {
			delete(bodyArguments, parameter.Name)
		}
		encoded, err := json.Marshal(bodyArguments)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		body = bytes.NewReader(encoded)
	}
	target := &url.URL{Path: path, RawQuery: values.Encode()}
	req := parent.Clone(parent.Context())
	req.Method = tool.Method
	req.URL = target
	req.RequestURI = target.RequestURI()
	req.Body = io.NopCloser(body)
	if body == nil {
		req.Body = http.NoBody
	}
	req.Header = parent.Header.Clone()
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	recorder := newMCPRecorder()
	registry.Handler().ServeHTTP(recorder, req)
	return recorder.body.Bytes(), recorder.status, nil
}

func jsonScalar(value any) (string, error) {
	switch typed := value.(type) {
	case string:
		return typed, nil
	case bool, float64, json.Number:
		return toJSON(typed), nil
	default:
		return "", errors.New("tool argument must be scalar")
	}
}

func toJSON(value any) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func mcpToolDocument(tool MCPTool, contract APIContract) map[string]any {
	description := contract.MCPDescription
	if description == "" {
		description = contract.Summary
	}
	properties := make(map[string]any)
	required := make([]string, 0)
	for _, parameter := range contract.Parameters {
		properties[parameter.Name] = parameter.Schema
		if parameter.Required {
			required = append(required, parameter.Name)
		}
	}
	if contract.RequestBody != nil {
		for name, schema := range contract.RequestBody.Properties {
			properties[name] = schema
		}
		required = append(required, contract.RequestBody.Required...)
	}
	sort.Strings(required)
	return map[string]any{"name": tool.Name, "description": description, "inputSchema": map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}, "annotations": map[string]any{"readOnlyHint": tool.ReadOnly, "destructiveHint": tool.Destructive, "idempotentHint": tool.Idempotent}}
}

func writeMCPError(writer http.ResponseWriter, status int, id json.RawMessage, code int, message string) {
	var parsedID any
	if len(id) != 0 && string(id) != "null" {
		_ = json.Unmarshal(id, &parsedID)
	}
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(map[string]any{"jsonrpc": "2.0", "id": parsedID, "error": map[string]any{"code": code, "message": message}})
}

func writeMCPResult(writer http.ResponseWriter, id json.RawMessage, result any) {
	var parsedID any
	if len(id) != 0 && string(id) != "null" {
		_ = json.Unmarshal(id, &parsedID)
	}
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(writer).Encode(map[string]any{"jsonrpc": "2.0", "id": parsedID, "result": result})
}

type mcpRecorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newMCPRecorder() *mcpRecorder { return &mcpRecorder{header: make(http.Header)} }

func (recorder *mcpRecorder) Header() http.Header { return recorder.header }

func (recorder *mcpRecorder) WriteHeader(status int) {
	if recorder.status == 0 {
		recorder.status = status
	}
}

func (recorder *mcpRecorder) Write(data []byte) (int, error) {
	if recorder.status == 0 {
		recorder.status = http.StatusOK
	}
	return recorder.body.Write(data)
}
