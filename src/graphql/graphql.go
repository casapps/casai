package graphql

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"

	gql "github.com/graphql-go/graphql"
	"github.com/graphql-go/graphql/gqlerrors"
	"github.com/graphql-go/graphql/language/ast"
	"github.com/graphql-go/graphql/language/parser"
	"github.com/graphql-go/graphql/language/source"

	"github.com/casapps/casai/src/server/api"
)

type Executor struct {
	registry *api.Registry
	schema   gql.Schema
	fields   []api.GraphQLField
}

// ExecutionResult preserves the standard GraphQL response shape and reports
// whether execution produced errors so transports can disable caching.
type ExecutionResult struct {
	*gql.Result
}

// HasGraphQLErrors reports whether the GraphQL response contains errors.
func (result ExecutionResult) HasGraphQLErrors() bool {
	return result.Result != nil && len(result.Errors) > 0
}

type requestContextKey struct{}

type fieldError struct {
	code    string
	status  int
	message string
}

func (err fieldError) Error() string { return err.message }

func (err fieldError) Extensions() map[string]interface{} {
	return map[string]interface{}{"code": err.code, "status": err.status}
}

// NewExecutor builds the executable query-only schema from public API route
// contracts. Every resolver dispatches to the matching registered API route.
func NewExecutor(registry *api.Registry) (*Executor, error) {
	if registry == nil {
		return nil, errors.New("GraphQL route registry is required")
	}
	fields, err := api.BuildGraphQLFields(registry.Routes())
	if err != nil {
		return nil, err
	}
	types := newTypeBuilder()
	queryFields := make(gql.Fields, len(fields))
	for _, field := range fields {
		schema, err := fieldDataSchema(field)
		if err != nil {
			return nil, err
		}
		resultType, err := types.output(schema, field.Name)
		if err != nil {
			return nil, err
		}
		arguments := make(gql.FieldConfigArgument, len(field.Route.Contract.Parameters))
		for _, parameter := range field.Route.Contract.Parameters {
			argumentType, typeErr := types.input(parameter.Schema, parameter.Name)
			if typeErr != nil {
				return nil, typeErr
			}
			if parameter.Required {
				argumentType = gql.NewNonNull(argumentType.(gql.Type))
			}
			arguments[graphQLName(parameter.Name)] = &gql.ArgumentConfig{Type: argumentType, Description: parameter.Description}
		}
		currentField := field
		currentSchema := schema
		queryFields[field.Name] = &gql.Field{
			Type:        resultType,
			Args:        arguments,
			Description: field.Route.Contract.Description,
			Resolve: func(params gql.ResolveParams) (interface{}, error) {
				request, _ := params.Context.Value(requestContextKey{}).(*http.Request)
				data, resolveErr := resolveRoute(registry, request, currentField, params.Args)
				if resolveErr != nil {
					return nil, resolveErr
				}
				return normalizeOutput(data, currentSchema), nil
			},
		}
	}
	query := gql.NewObject(gql.ObjectConfig{Name: "Query", Fields: queryFields})
	schema, err := gql.NewSchema(gql.SchemaConfig{Query: query})
	if err != nil {
		return nil, err
	}
	return &Executor{registry: registry, schema: schema, fields: fields}, nil
}

// ExecuteQuery parses and validates a request against the generated schema.
func (executor *Executor) ExecuteQuery(request *http.Request, input api.GraphQLRequest) (interface{}, error) {
	if executor == nil || executor.registry == nil {
		return nil, errors.New("GraphQL executor is unavailable")
	}
	parsed, parseErr := parser.Parse(parser.ParseParams{Source: source.NewSource(&source.Source{Body: []byte(input.Query), Name: "GraphQL request"})})
	if parseErr == nil {
		for _, definition := range parsed.Definitions {
			operation, ok := definition.(*ast.OperationDefinition)
			if ok && operation.GetOperation() != ast.OperationTypeQuery {
				result := &gql.Result{Errors: []gqlerrors.FormattedError{{Message: "GraphQL supports query operations only", Extensions: map[string]interface{}{"code": "BAD_REQUEST", "status": http.StatusBadRequest}}}}
				return ExecutionResult{Result: result}, nil
			}
		}
	}
	ctx := context.Background()
	if request != nil {
		ctx = request.Context()
		ctx = context.WithValue(ctx, requestContextKey{}, request)
	}
	result := gql.Do(gql.Params{
		Schema:         executor.schema,
		RequestString:  input.Query,
		VariableValues: normalizeVariables(input.Variables),
		OperationName:  input.OperationName,
		Context:        ctx,
	})
	for index := range result.Errors {
		if result.Errors[index].Extensions == nil {
			result.Errors[index].Extensions = map[string]interface{}{"code": "BAD_REQUEST", "status": http.StatusBadRequest}
		}
	}
	return ExecutionResult{Result: result}, nil
}

func normalizeVariables(values map[string]interface{}) map[string]interface{} {
	if values == nil {
		return nil
	}
	result := make(map[string]interface{}, len(values))
	for name, value := range values {
		result[name] = normalizeVariable(value)
	}
	return result
}

func normalizeVariable(value interface{}) interface{} {
	switch typed := value.(type) {
	case json.Number:
		if strings.ContainsAny(typed.String(), ".eE") {
			if parsed, err := typed.Float64(); err == nil && !math.IsInf(parsed, 0) && !math.IsNaN(parsed) {
				return parsed
			}
			return typed
		}
		if parsed, err := typed.Int64(); err == nil {
			return parsed
		}
		if parsed, err := strconv.ParseUint(typed.String(), 10, 64); err == nil {
			return parsed
		}
		return typed
	case []interface{}:
		result := make([]interface{}, len(typed))
		for index, item := range typed {
			result[index] = normalizeVariable(item)
		}
		return result
	case map[string]interface{}:
		return normalizeVariables(typed)
	default:
		return value
	}
}

// RenderSchema returns the deterministic SDL projection used by snapshot gates.
func RenderSchema(routes []api.Route) (string, error) {
	fields, err := api.BuildGraphQLFields(routes)
	if err != nil {
		return "", err
	}
	return api.RenderGraphQLSchema(fields)
}

func fieldDataSchema(field api.GraphQLField) (api.DataSchema, error) {
	response, exists := field.Route.Contract.Responses["200"]
	if !exists {
		return api.DataSchema{}, errors.New("GraphQL route is missing its 200 response schema")
	}
	schema := response.Schema
	if field.Name == "health" {
		schema = healthDataSchema(schema)
	} else {
		data, exists := schema.Properties["data"]
		if !exists {
			return api.DataSchema{}, errors.New("GraphQL route is missing the data response envelope")
		}
		schema = data
	}
	return schema, nil
}

func healthDataSchema(schema api.DataSchema) api.DataSchema {
	stringType := api.DataSchema{Type: "string"}
	integer64 := api.DataSchema{Type: "integer", Format: "int64"}
	check := api.DataSchema{Type: "object", Title: "HealthCheck", Required: []string{"name", "status"}, Properties: map[string]api.DataSchema{
		"name": stringType, "status": stringType, "message": stringType,
	}}
	stat := api.DataSchema{Type: "object", Title: "HealthStat", Required: []string{"name", "value"}, Properties: map[string]api.DataSchema{
		"name": stringType, "value": integer64,
	}}
	properties := make(map[string]api.DataSchema, len(schema.Properties))
	for name, property := range schema.Properties {
		switch name {
		case "checks":
			properties[name] = api.DataSchema{Type: "array", Items: &check}
		case "stats":
			properties[name] = api.DataSchema{Type: "array", Items: &stat}
		default:
			properties[name] = property
		}
	}
	schema.Properties = properties
	return schema
}

func resolveRoute(registry *api.Registry, parent *http.Request, field api.GraphQLField, arguments map[string]interface{}) (interface{}, error) {
	path := field.Route.Path
	escapedPath := field.Route.Path
	query := make(map[string][]string)
	for _, parameter := range field.Route.Contract.Parameters {
		value, exists := arguments[graphQLName(parameter.Name)]
		if !exists {
			continue
		}
		text, err := scalarText(value)
		if err != nil {
			return nil, fieldError{code: "BAD_REQUEST", status: http.StatusBadRequest, message: "Invalid GraphQL argument"}
		}
		switch parameter.In {
		case "path":
			if strings.Contains(text, "/") {
				return nil, fieldError{code: "BAD_REQUEST", status: http.StatusBadRequest, message: "Invalid GraphQL route arguments"}
			}
			path = strings.ReplaceAll(path, "{"+parameter.Name+"}", text)
			escapedPath = strings.ReplaceAll(escapedPath, "{"+parameter.Name+"}", url.PathEscape(text))
		case "query":
			query[parameter.Name] = []string{text}
		default:
			return nil, fieldError{code: "BAD_REQUEST", status: http.StatusBadRequest, message: "Unsupported GraphQL argument location"}
		}
	}
	if strings.Contains(path, "{") {
		return nil, fieldError{code: "BAD_REQUEST", status: http.StatusBadRequest, message: "A required GraphQL route argument is missing"}
	}
	rawURL := (&url.URL{Path: path, RawPath: escapedPath, RawQuery: url.Values(query).Encode()}).String()
	ctx := context.Background()
	if parent != nil {
		ctx = parent.Context()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fieldError{code: "BAD_REQUEST", status: http.StatusBadRequest, message: "Invalid GraphQL route arguments"}
	}
	request.Header.Set("Accept", "application/json")
	if parent != nil {
		if language := parent.Header.Get("Accept-Language"); language != "" {
			request.Header.Set("Accept-Language", language)
		}
		if requestID := parent.Header.Get("X-Request-ID"); requestID != "" {
			request.Header.Set("X-Request-ID", requestID)
		}
	}
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, request)
	if response.Code < 200 || response.Code >= 300 {
		var failure api.ErrorEnvelope
		if json.Unmarshal(response.Body.Bytes(), &failure) != nil || failure.Error == "" {
			return nil, fieldError{code: "SERVER_ERROR", status: response.Code, message: "GraphQL field request failed"}
		}
		return nil, fieldError{code: failure.Error, status: response.Code, message: failure.Message}
	}
	decoder := json.NewDecoder(response.Body)
	decoder.UseNumber()
	var body map[string]interface{}
	if decoder.Decode(&body) != nil {
		return nil, fieldError{code: "SERVER_ERROR", status: http.StatusInternalServerError, message: "GraphQL field response was invalid"}
	}
	if field.Name == "health" {
		return body, nil
	}
	data, ok := body["data"]
	if !ok {
		return nil, fieldError{code: "SERVER_ERROR", status: http.StatusInternalServerError, message: "GraphQL field response was invalid"}
	}
	return data, nil
}

func scalarText(value interface{}) (string, error) {
	switch typed := value.(type) {
	case string:
		return typed, nil
	case json.Number:
		return typed.String(), nil
	case bool:
		return strconv.FormatBool(typed), nil
	case int:
		return strconv.Itoa(typed), nil
	case int32:
		return strconv.FormatInt(int64(typed), 10), nil
	case int64:
		return strconv.FormatInt(typed, 10), nil
	case uint64:
		return strconv.FormatUint(typed, 10), nil
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64), nil
	default:
		return "", errors.New("argument is not a scalar")
	}
}
