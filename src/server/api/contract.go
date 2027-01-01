package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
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

type Parameter struct {
	Name        string
	In          string
	Required    bool
	Description string
	Schema      DataSchema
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
	MCPName             string
	MCPDescription      string
	MCPExclude          bool
	ServiceAuth         bool
}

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
// envelope. The payload schema is used by API response contracts.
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
