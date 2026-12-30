package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"unicode"
)

// DataSchema is the bounded JSON Schema subset used by route contracts.
// Object properties are allow-listed by Properties; an empty map means an
// empty object, while AdditionalProperties explicitly declares a dynamic map.
type DataSchema struct {
	Type                 string                `json:"type,omitempty"`
	Nullable             bool                  `json:"-"`
	Format               string                `json:"format,omitempty"`
	Description          string                `json:"description,omitempty"`
	Title                string                `json:"title,omitempty"`
	Properties           map[string]DataSchema `json:"properties,omitempty"`
	Required             []string              `json:"required,omitempty"`
	Items                *DataSchema           `json:"items,omitempty"`
	AdditionalProperties *DataSchema           `json:"additionalProperties,omitempty"`
	OneOf                []NamedSchema         `json:"oneOf,omitempty"`
	Discriminator        string                `json:"-"`
	Enum                 []string              `json:"enum,omitempty"`
}

func (schema DataSchema) MarshalJSON() ([]byte, error) {
	type schemaAlias DataSchema
	if !schema.Nullable || schema.Type == "" {
		return json.Marshal(schemaAlias(schema))
	}
	encoded, err := json.Marshal(schemaAlias(schema))
	if err != nil {
		return nil, err
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &document); err != nil {
		return nil, err
	}
	values, err := json.Marshal([]string{schema.Type, "null"})
	if err != nil {
		return nil, err
	}
	document["type"] = values
	return json.Marshal(document)
}

// NamedSchema is a named object alternative in a discriminated oneOf.
type NamedSchema struct {
	Name string `json:"title,omitempty"`
	DataSchema
}

// Parameter is an OpenAPI path or query parameter.
type Parameter struct {
	Name        string     `json:"name"`
	In          string     `json:"in"`
	Required    bool       `json:"required,omitempty"`
	Description string     `json:"description,omitempty"`
	Schema      DataSchema `json:"schema"`
}

// ResponseContract describes one HTTP response code.
type ResponseContract struct {
	Description string     `json:"description"`
	Schema      DataSchema `json:"schema,omitempty"`
	ContentType string     `json:"content_type,omitempty"`
}

// APIContract supplies generated-document metadata for a registered route.
type APIContract struct {
	OperationID         string
	Summary             string
	Description         string
	Tags                []string
	Parameters          []Parameter
	RequestBody         *DataSchema
	RequestContentTypes []string
	Responses           map[string]ResponseContract
	MountedWhen         string
	Unlisted            bool
	GraphQLField        string
	GraphQLSkip         string
	MCPName             string
	MCPDescription      string
	MCPExclude          bool
	ServiceAuth         bool
}

// OpenAPIOptions configures deterministic OpenAPI 3.1 JSON output.
type OpenAPIOptions struct {
	Title      string
	Version    string
	ServerURL  string
	APIVersion string
}

// OpenAPIDocument is an OpenAPI document generated from route contracts.
type OpenAPIDocument struct {
	OpenAPI string `json:"openapi"`
	Info    struct {
		Title   string `json:"title"`
		Version string `json:"version"`
	} `json:"info"`
	Servers []struct {
		URL string `json:"url"`
	} `json:"servers,omitempty"`
	Components map[string]any                         `json:"components,omitempty"`
	Paths      map[string]map[string]openAPIOperation `json:"paths"`
}

type openAPIOperation struct {
	OperationID string                     `json:"operationId"`
	Summary     string                     `json:"summary,omitempty"`
	Description string                     `json:"description,omitempty"`
	Tags        []string                   `json:"tags,omitempty"`
	Parameters  []Parameter                `json:"parameters,omitempty"`
	RequestBody *openAPIRequestBody        `json:"requestBody,omitempty"`
	Responses   map[string]openAPIResponse `json:"responses"`
	Security    []map[string][]string      `json:"security,omitempty"`
	MountedWhen string                     `json:"x-mounted-when,omitempty"`
	Listed      *bool                      `json:"x-listed,omitempty"`
}

type openAPIRequestBody struct {
	Required bool                        `json:"required"`
	Content  map[string]openAPIMediaType `json:"content"`
}

type openAPIResponse struct {
	Description string                      `json:"description"`
	Content     map[string]openAPIMediaType `json:"content,omitempty"`
}

type openAPIMediaType struct {
	Schema DataSchema `json:"schema"`
}

var (
	ErrMissingOperationID   = errors.New("API operation is missing its operationId")
	ErrDuplicateOperationID = errors.New("duplicate API operationId")
	ErrInvalidSchema        = errors.New("invalid API response schema")
)

func discoveryContract(operationID string) APIContract {
	stringSchema := DataSchema{Type: "string"}
	data := DataSchema{
		Type:  "object",
		Title: "DiscoveryData",
		Properties: map[string]DataSchema{
			"name":    stringSchema,
			"version": stringSchema,
			"api":     stringSchema,
			"urls":    {Type: "array", Items: &stringSchema},
		},
		Required: []string{"name", "version", "api", "urls"},
	}
	return APIContract{
		OperationID: operationID,
		Summary:     "API discovery",
		Tags:        []string{"server"},
		Responses: map[string]ResponseContract{
			"200": {Description: "API discovery document", Schema: DataSchema{
				Type:       "object",
				Title:      "DiscoveryResponse",
				Properties: map[string]DataSchema{"ok": {Type: "boolean"}, "data": data},
				Required:   []string{"ok", "data"},
			}},
		},
	}
}

func errorResponseSchema() DataSchema {
	return DataSchema{
		Type:  "object",
		Title: "ErrorResponse",
		Properties: map[string]DataSchema{
			"ok":      {Type: "boolean"},
			"error":   {Type: "string"},
			"message": {Type: "string"},
			"details": {Type: "object", AdditionalProperties: &DataSchema{Type: "string"}},
		},
		Required: []string{"ok", "error", "message"},
	}
}

// SuccessResponseSchema wraps one API payload in the required {ok,data}
// envelope. The payload schema is also the GraphQL result source.
func SuccessResponseSchema(data DataSchema) DataSchema {
	return DataSchema{
		Type:       "object",
		Title:      "SuccessResponse",
		Properties: map[string]DataSchema{"ok": {Type: "boolean"}, "data": data},
		Required:   []string{"ok", "data"},
	}
}

// PaginatedResponseSchema adds the canonical sibling pagination object.
func PaginatedResponseSchema(item DataSchema) DataSchema {
	items := DataSchema{Type: "array", Items: &item}
	pagination := DataSchema{
		Type:  "object",
		Title: "Pagination",
		Properties: map[string]DataSchema{
			"page":  {Type: "integer", Format: "int32"},
			"limit": {Type: "integer", Format: "int32"},
			"total": {Type: "integer", Format: "int64"},
			"pages": {Type: "integer", Format: "int64"},
		},
		Required: []string{"page", "limit", "total", "pages"},
	}
	return DataSchema{
		Type:       "object",
		Title:      "PaginatedResponse",
		Properties: map[string]DataSchema{"ok": {Type: "boolean"}, "data": items, "pagination": pagination},
		Required:   []string{"ok", "data", "pagination"},
	}
}

// BuildOpenAPI generates an OpenAPI 3.1 document from the canonical route
// inventory. Internal paths are omitted; operator/service operations remain in
// the embedded superset with x-listed=false.
func BuildOpenAPI(routes []Route, options OpenAPIOptions) ([]byte, error) {
	doc := OpenAPIDocument{OpenAPI: "3.1.0", Paths: make(map[string]map[string]openAPIOperation)}
	doc.Info.Title, doc.Info.Version = options.Title, options.Version
	if options.ServerURL != "" {
		doc.Servers = append(doc.Servers, struct {
			URL string `json:"url"`
		}{URL: options.ServerURL})
	}
	ids := make(map[string]string)
	sorted := append([]Route(nil), routes...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Path == sorted[j].Path {
			return sorted[i].Method < sorted[j].Method
		}
		return sorted[i].Path < sorted[j].Path
	})
	for _, route := range sorted {
		if route.Internal {
			continue
		}
		contract := route.Contract
		if contract.OperationID == "" {
			return nil, fmt.Errorf("%w: %s %s", ErrMissingOperationID, route.Method, route.Path)
		}
		if prior, exists := ids[contract.OperationID]; exists {
			return nil, fmt.Errorf("%w %q: %s and %s %s", ErrDuplicateOperationID, contract.OperationID, prior, route.Method, route.Path)
		}
		ids[contract.OperationID] = route.Method + " " + route.Path
		for _, parameter := range contract.Parameters {
			if parameter.In != "path" && parameter.In != "query" {
				return nil, fmt.Errorf("%w: %s %s parameter %q has unsupported location %q", ErrInvalidSchema, route.Method, route.Path, parameter.Name, parameter.In)
			}
			if parameter.In == "path" && !parameter.Required {
				return nil, fmt.Errorf("%w: path parameter %q must be required", ErrInvalidSchema, parameter.Name)
			}
		}
		responses := make(map[string]openAPIResponse, len(contract.Responses))
		for code, response := range contract.Responses {
			item := openAPIResponse{Description: response.Description}
			if response.Schema.Type != "" {
				mediaType := response.ContentType
				if mediaType == "" {
					mediaType = "application/json"
				}
				item.Content = map[string]openAPIMediaType{mediaType: {Schema: response.Schema}}
			}
			responses[code] = item
		}
		if len(responses) == 0 {
			return nil, fmt.Errorf("%w: %s %s has no documented response", ErrInvalidSchema, route.Method, route.Path)
		}
		operation := openAPIOperation{
			OperationID: contract.OperationID,
			Summary:     contract.Summary,
			Description: contract.Description,
			Tags:        append([]string(nil), contract.Tags...),
			Parameters:  append([]Parameter(nil), contract.Parameters...),
			Responses:   responses,
			MountedWhen: contract.MountedWhen,
		}
		if contract.Unlisted || contract.ServiceAuth {
			listed := false
			operation.Listed = &listed
		}
		if route.Auth == AuthBearer {
			operation.Security = []map[string][]string{{"BearerAuth": {}}}
			doc.Components = map[string]any{"securitySchemes": map[string]any{"BearerAuth": map[string]any{"type": "http", "scheme": "bearer"}}}
		}
		if contract.RequestBody != nil {
			contentTypes := contract.RequestContentTypes
			if len(contentTypes) == 0 {
				contentTypes = []string{"application/json"}
			}
			content := make(map[string]openAPIMediaType, len(contentTypes))
			for _, contentType := range contentTypes {
				content[contentType] = openAPIMediaType{Schema: *contract.RequestBody}
			}
			operation.RequestBody = &openAPIRequestBody{Required: true, Content: content}
		}
		pathItem := doc.Paths[route.Path]
		if pathItem == nil {
			pathItem = make(map[string]openAPIOperation)
			doc.Paths[route.Path] = pathItem
		}
		pathItem[strings.ToLower(route.Method)] = operation
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// FilterServedOpenAPI removes operations disabled by runtime conditions and
// operations marked x-listed=false. The committed superset remains untouched.
func FilterServedOpenAPI(source []byte, enabled map[string]bool) ([]byte, error) {
	var document map[string]any
	if err := json.Unmarshal(source, &document); err != nil {
		return nil, err
	}
	paths, ok := document["paths"].(map[string]any)
	if !ok {
		return nil, errors.New("OpenAPI document has no paths object")
	}
	for path, rawItem := range paths {
		item, ok := rawItem.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("OpenAPI path %q is not an object", path)
		}
		for method, rawOperation := range item {
			operation, ok := rawOperation.(map[string]any)
			if !ok {
				continue
			}
			if condition, exists := operation["x-mounted-when"].(string); exists && !enabled[condition] {
				delete(item, method)
				continue
			}
			if listed, exists := operation["x-listed"].(bool); exists && !listed {
				delete(item, method)
			}
		}
		if len(item) == 0 {
			delete(paths, path)
		}
	}
	data, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// EqualOpenAPIRoutes compares the method/path legs in two OpenAPI documents.
func EqualOpenAPIRoutes(left, right []byte) error {
	leftRoutes, err := openAPIRouteKeys(left)
	if err != nil {
		return err
	}
	rightRoutes, err := openAPIRouteKeys(right)
	if err != nil {
		return err
	}
	if !equalStrings(leftRoutes, rightRoutes) {
		return fmt.Errorf("OpenAPI route inventory mismatch: %v != %v", leftRoutes, rightRoutes)
	}
	return nil
}

func openAPIRouteKeys(source []byte) ([]string, error) {
	var document struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(source, &document); err != nil {
		return nil, err
	}
	var routes []string
	for path, methods := range document.Paths {
		for method := range methods {
			routes = append(routes, strings.ToUpper(method)+" "+path)
		}
	}
	sort.Strings(routes)
	return routes, nil
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

// GraphQLField is the public, read-only GraphQL projection of one API route.
type GraphQLField struct {
	Name        string
	OperationID string
	Route       Route
	Arguments   []GraphQLArgument
	Result      GraphQLType
}

// GraphQLArgument is an argument derived from an OpenAPI parameter.
type GraphQLArgument struct {
	Name     string
	Type     GraphQLType
	Required bool
}

// GraphQLType represents a generated GraphQL type expression or declaration.
type GraphQLType struct {
	Expression string
	Definition string
}

// BuildGraphQLFields derives one query field for each eligible public read.
func BuildGraphQLFields(routes []Route) ([]GraphQLField, error) {
	fields := make([]GraphQLField, 0)
	used := make(map[string]string)
	for _, route := range routes {
		contract := route.Contract
		if route.Method != http.MethodGet || route.Internal || route.Binary || route.AliasOf != "" || contract.GraphQLSkip != "" || route.StateChangingGet || route.Auth != AuthPublic || contract.ServiceAuth {
			continue
		}
		if contract.OperationID == "" {
			return nil, fmt.Errorf("%w: %s %s", ErrMissingOperationID, route.Method, route.Path)
		}
		fieldName := contract.GraphQLField
		if fieldName == "" {
			fieldName = graphQLFieldName(contract.OperationID)
		}
		if previous, exists := used[fieldName]; exists {
			return nil, fmt.Errorf("GraphQL field collision %q between %s and %s %s", fieldName, previous, route.Method, route.Path)
		}
		result, err := routeGraphQLResult(route, strings.EqualFold(fieldName, "health"), fieldName)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", route.Method, route.Path, err)
		}
		args := make([]GraphQLArgument, 0, len(contract.Parameters))
		for _, parameter := range contract.Parameters {
			args = append(args, GraphQLArgument{Name: lowerCamel(parameter.Name), Type: graphQLType(parameter.Schema), Required: parameter.Required})
		}
		sort.Slice(args, func(i, j int) bool { return args[i].Name < args[j].Name })
		fields = append(fields, GraphQLField{Name: fieldName, OperationID: contract.OperationID, Route: route, Arguments: args, Result: result})
		used[fieldName] = route.Method + " " + route.Path
	}
	sort.Slice(fields, func(i, j int) bool { return fields[i].Name < fields[j].Name })
	return fields, nil
}

// RenderGraphQLSchema emits the query-only schema projection deterministically.
func RenderGraphQLSchema(fields []GraphQLField) (string, error) {
	if len(fields) == 0 {
		return "", errors.New("GraphQL schema requires at least one public read field")
	}
	var output strings.Builder
	definitions := make(map[string]struct{})
	var definitionList []string
	for _, field := range fields {
		definition := strings.TrimSpace(field.Result.Definition)
		if definition != "" {
			if _, exists := definitions[definition]; !exists {
				definitions[definition] = struct{}{}
				definitionList = append(definitionList, definition)
			}
		}
	}
	sort.Strings(definitionList)
	if err := validateGraphQLDefinitions(definitionList); err != nil {
		return "", err
	}
	output.WriteString("scalar Int64\nscalar UInt64\n\n")
	for _, definition := range definitionList {
		output.WriteString(definition + "\n\n")
	}
	output.WriteString("type Query {\n")
	for _, field := range fields {
		output.WriteString("  " + field.Name)
		if len(field.Arguments) > 0 {
			output.WriteString("(")
			for index, arg := range field.Arguments {
				if index > 0 {
					output.WriteString(", ")
				}
				argType := arg.Type.Expression
				if arg.Required {
					argType += "!"
				}
				output.WriteString(arg.Name + ": " + argType)
			}
			output.WriteString(")")
		}
		output.WriteString(": " + field.Result.Expression + "\n")
	}
	output.WriteString("}\n")
	return output.String(), nil
}

func validateGraphQLDefinitions(definitions []string) error {
	seen := make(map[string]string)
	for _, bundle := range definitions {
		for _, definition := range strings.Split(bundle, "\n\n") {
			fields := strings.Fields(strings.TrimSpace(definition))
			if len(fields) < 2 || fields[0] != "type" && fields[0] != "union" && fields[0] != "scalar" {
				continue
			}
			name := fields[1]
			if previous, exists := seen[name]; exists && previous != definition {
				return fmt.Errorf("GraphQL type name collision %q", name)
			}
			seen[name] = definition
		}
	}
	return nil
}

func routeGraphQLResult(route Route, health bool, fieldName string) (GraphQLType, error) {
	status := route.Contract.Responses["200"]
	schema := status.Schema
	if status.ContentType != "" && status.ContentType != "application/json" {
		return GraphQLType{}, fmt.Errorf("read response is not JSON")
	}
	if !health {
		if schema.Type != "object" {
			return GraphQLType{}, fmt.Errorf("read response must be a fixed object envelope")
		}
		data, ok := schema.Properties["data"]
		if !ok {
			return GraphQLType{}, fmt.Errorf("read response is missing the data envelope")
		}
		schema = data
	}
	if schema.Type == "" || (schema.Type == "object" && len(schema.Properties) == 0 && schema.AdditionalProperties == nil) {
		return GraphQLType{}, ErrInvalidSchema
	}
	return graphQLTypeNamed(schema, typeName(fieldName)), nil
}

func graphQLType(schema DataSchema) GraphQLType {
	return graphQLTypeNamed(schema, "")
}

func graphQLTypeNamed(schema DataSchema, hint string) GraphQLType {
	switch schema.Type {
	case "string":
		return GraphQLType{Expression: "String"}
	case "boolean":
		return GraphQLType{Expression: "Boolean"}
	case "integer":
		switch schema.Format {
		case "int64":
			return GraphQLType{Expression: "Int64"}
		case "uint64":
			return GraphQLType{Expression: "UInt64"}
		default:
			return GraphQLType{Expression: "Int"}
		}
	case "number":
		return GraphQLType{Expression: "Float"}
	case "array":
		if schema.Items == nil {
			return GraphQLType{}
		}
		item := graphQLTypeNamed(*schema.Items, hint+"Item")
		if item.Expression == "" {
			return GraphQLType{}
		}
		return GraphQLType{Expression: "[" + item.Expression + "]", Definition: item.Definition}
	case "object":
		if schema.AdditionalProperties != nil {
			value := graphQLTypeNamed(*schema.AdditionalProperties, hint+"Value")
			if value.Expression == "" {
				return GraphQLType{}
			}
			entryName := "KeyValue_" + schemaTypeSuffix(*schema.AdditionalProperties)
			if hint != "" {
				entryName = "KeyValue_" + typeName(hint)
			}
			definition := "type " + entryName + " { key: String! value: " + value.Expression + " }"
			return GraphQLType{Expression: "[" + entryName + "]", Definition: joinDefinitions(value.Definition, definition)}
		}
		return graphQLObjectTypeNamed(schema, hint)
	default:
		if len(schema.OneOf) > 0 && schema.Discriminator != "" {
			parts := make([]string, 0, len(schema.OneOf))
			var definitions []string
			for _, alternative := range schema.OneOf {
				if alternative.Name == "" || alternative.Type != "object" {
					return GraphQLType{}
				}
				typeInfo := graphQLTypeNamed(alternative.DataSchema, hint+typeName(alternative.Name))
				if typeInfo.Expression == "" {
					return GraphQLType{}
				}
				parts = append(parts, typeInfo.Expression)
				definitions = append(definitions, typeInfo.Definition)
			}
			definitions = append(definitions, "union Union_"+schema.Discriminator+" = "+strings.Join(parts, " | "))
			return GraphQLType{Expression: "Union_" + schema.Discriminator, Definition: joinDefinitions(definitions...)}
		}
		return GraphQLType{}
	}
}

func graphQLObjectTypeNamed(schema DataSchema, hint string) GraphQLType {
	keys := make([]string, 0, len(schema.Properties))
	for key := range schema.Properties {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	name := "Object"
	if schema.Title != "" {
		name = typeName(schema.Title)
	} else if schema.Description != "" {
		name = typeName(schema.Description)
	} else if hint != "" {
		name = typeName(hint)
	}
	var definition strings.Builder
	var definitions []string
	definition.WriteString("type " + name + " {\n")
	for _, key := range keys {
		property := graphQLTypeNamed(schema.Properties[key], name+typeName(key))
		fieldType := property.Expression
		if fieldType == "" {
			return GraphQLType{}
		}
		definitions = append(definitions, property.Definition)
		if contains(schema.Required, key) && !schema.Properties[key].Nullable {
			fieldType += "!"
		}
		definition.WriteString("  " + lowerCamel(key) + ": " + fieldType + "\n")
	}
	definition.WriteString("}")
	definitions = append(definitions, definition.String())
	return GraphQLType{Expression: name, Definition: joinDefinitions(definitions...)}
}

func joinDefinitions(definitions ...string) string {
	result := make([]string, 0, len(definitions))
	seen := make(map[string]struct{})
	for _, definition := range definitions {
		definition = strings.TrimSpace(definition)
		if definition == "" {
			continue
		}
		if _, exists := seen[definition]; exists {
			continue
		}
		seen[definition] = struct{}{}
		result = append(result, definition)
	}
	return strings.Join(result, "\n\n")
}

func graphQLFieldName(operationID string) string {
	for _, prefix := range []string{"get", "list", "read", "fetch"} {
		if strings.HasPrefix(operationID, prefix) && len(operationID) > len(prefix) {
			return lowerCamel(operationID[len(prefix):])
		}
	}
	return lowerCamel(operationID)
}

func lowerCamel(value string) string {
	parts := strings.FieldsFunc(value, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	if len(parts) == 0 {
		return ""
	}
	var result strings.Builder
	for index, part := range parts {
		if index == 0 {
			result.WriteString(lowerCamelInitialism(part))
		} else {
			first, size := utf8First(part)
			result.WriteString(strings.ToUpper(first) + part[size:])
		}
	}
	return result.String()
}

func lowerCamelInitialism(value string) string {
	runes := []rune(value)
	if len(runes) == 0 || !unicode.IsUpper(runes[0]) {
		return value
	}
	upperEnd := 0
	for index, character := range runes {
		if !unicode.IsUpper(character) {
			break
		}
		if index+1 < len(runes) && unicode.IsLower(runes[index+1]) {
			if index == 0 {
				upperEnd = 1
			}
			break
		}
		upperEnd = index + 1
	}
	return strings.ToLower(string(runes[:upperEnd])) + string(runes[upperEnd:])
}

func utf8First(value string) (string, int) {
	for index := range value {
		return value[:index+len(string(value[index]))], len(string(value[index]))
	}
	return "", 0
}

func schemaTypeSuffix(schema DataSchema) string {
	if schema.Type == "" {
		return "Document"
	}
	return typeName(schema.Type + schema.Format)
}

func typeName(value string) string {
	value = lowerCamel(value)
	if value == "" {
		return "Object"
	}
	first, size := utf8First(value)
	return strings.ToUpper(first) + value[size:]
}

func contains(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

// MCPTool is the machine-tool projection of one API operation.
type MCPTool struct {
	Name         string
	Description  string
	Method       string
	Path         string
	ReadOnly     bool
	Destructive  bool
	Idempotent   bool
	RequiresAuth bool
}

// BuildMCPTools derives MCP tool metadata from route contracts. Authentication
// is never removed from tool operations; it is reported as a required gate.
func BuildMCPTools(routes []Route) ([]MCPTool, error) {
	tools := make([]MCPTool, 0)
	used := make(map[string]string)
	for _, route := range routes {
		contract := route.Contract
		if route.Internal || contract.MCPExclude || route.StateChangingGet || contract.OperationID == "" || strings.HasSuffix(route.Path, "/server/mcp") || route.Path == "/api/mcp" || route.Path == "/mcp" {
			continue
		}
		name := contract.MCPName
		if name == "" {
			name = contract.OperationID
		}
		if name == "" {
			return nil, fmt.Errorf("invalid MCP tool name for %s %s", route.Method, route.Path)
		}
		if prior, exists := used[name]; exists {
			return nil, fmt.Errorf("MCP tool collision %q between %s and %s %s", name, prior, route.Method, route.Path)
		}
		tool := MCPTool{Name: name, Description: contract.MCPDescription, Method: route.Method, Path: route.Path, RequiresAuth: route.Auth == AuthBearer || contract.ServiceAuth}
		switch route.Method {
		case http.MethodGet:
			tool.ReadOnly = !route.StateChangingGet
		case http.MethodDelete:
			tool.Destructive, tool.Idempotent = true, true
		case http.MethodPut:
			tool.Idempotent = true
		case http.MethodPost, http.MethodPatch:
			tool.ReadOnly = false
		default:
			return nil, fmt.Errorf("unsupported MCP method %q", route.Method)
		}
		tools = append(tools, tool)
		used[name] = route.Method + " " + route.Path
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	return tools, nil
}

// CanonicalJSON formats an API document with two-space indentation and one
// trailing newline for snapshot comparisons and embedded response bodies.
func CanonicalJSON(value any) ([]byte, error) {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// CompareSnapshot checks generated bytes against an immutable committed file.
func CompareSnapshot(candidate, committed []byte) error {
	if !bytes.Equal(candidate, committed) {
		return errors.New("generated API snapshot differs from the committed snapshot")
	}
	return nil
}
