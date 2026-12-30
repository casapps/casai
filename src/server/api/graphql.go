package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

const graphQLMaxBodyBytes int64 = 1 << 20

// GraphQLRequest is the JSON transport request supported by the GraphQL API.
type GraphQLRequest struct {
	Query         string         `json:"query"`
	Variables     map[string]any `json:"variables,omitempty"`
	OperationName string         `json:"operationName,omitempty"`
}

// GraphQLExecutor executes a validated query against the generated read-only
// GraphQL schema. Implementations must reject any operation that is not query.
type GraphQLExecutor interface {
	ExecuteQuery(*http.Request, GraphQLRequest) (any, error)
}

// GraphQLExecutionError carries a safe public code and HTTP status from the
// executor. Internal errors are converted to a generic SERVER_ERROR response.
type GraphQLExecutionError struct {
	Code    string
	Message string
	Status  int
}

func (err GraphQLExecutionError) Error() string { return err.Message }

// RegisterGraphQLRoutes mounts the versioned GraphQL transport and its direct
// /api/graphql alias with one shared handler.
func (registry *Registry) RegisterGraphQLRoutes(executor GraphQLExecutor) error {
	if executor == nil {
		return errors.New("GraphQL executor is required")
	}
	version := registry.options.APIVersion
	if version == "" {
		version = "v1"
	}
	canonical := "/api/" + version + "/server/graphql"
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request, err := decodeGraphQLRequest(w, r)
		if err != nil {
			writeGraphQLError(w, err)
			return
		}
		if strings.TrimSpace(request.Query) == "" {
			writeGraphQLError(w, GraphQLExecutionError{Code: "BAD_REQUEST", Message: "Provide a GraphQL query in the query parameter or JSON request body.", Status: http.StatusBadRequest})
			return
		}
		if containsGraphQLMutation(request.Query) {
			writeGraphQLError(w, GraphQLExecutionError{Code: "BAD_REQUEST", Message: "GraphQL mutations are not supported.", Status: http.StatusBadRequest})
			return
		}
		result, execErr := executor.ExecuteQuery(r, request)
		if execErr != nil {
			var executionError GraphQLExecutionError
			if !errors.As(execErr, &executionError) {
				execErr = GraphQLExecutionError{Code: "INTERNAL_ERROR", Message: "GraphQL execution failed", Status: http.StatusInternalServerError}
			}
			writeGraphQLError(w, execErr)
			return
		}
		cacheable := (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.Header.Get("Authorization") == "" && len(r.Cookies()) == 0
		if resultWithErrors, ok := result.(interface{ HasGraphQLErrors() bool }); ok && resultWithErrors.HasGraphQLErrors() {
			cacheable = false
		}
		if cacheable {
			w.Header().Set("Cache-Control", "public, max-age=30")
		} else {
			w.Header().Set("Cache-Control", "no-store")
		}
		_ = WriteJSON(w, http.StatusOK, result)
	})
	contract := APIContract{
		OperationID: "postGraphQL",
		Summary:     "Execute a read-only GraphQL query",
		Tags:        []string{"server"},
		RequestBody: graphQLRequestSchema(),
		Responses: map[string]ResponseContract{
			"200": {Description: "GraphQL response", Schema: graphQLResponseSchema()},
			"400": {Description: "Invalid or unsupported GraphQL request", Schema: graphQLErrorResponseSchema()},
			"413": {Description: "GraphQL request body is too large", Schema: graphQLErrorResponseSchema()},
			"500": {Description: "GraphQL execution failed", Schema: graphQLErrorResponseSchema()},
		},
		GraphQLSkip: "Transport",
		MCPExclude:  true,
	}
	if err := registry.Register(Route{Path: canonical, Method: http.MethodPost, Handler: handler, Contract: contract, Description: "Read-only GraphQL transport"}); err != nil {
		return err
	}
	getContract := contract
	getContract.OperationID = "getGraphQL"
	getContract.RequestBody = nil
	getContract.Parameters = []Parameter{
		{Name: "query", In: "query", Required: false, Schema: DataSchema{Type: "string"}},
		{Name: "variables", In: "query", Required: false, Schema: DataSchema{Type: "string"}},
		{Name: "operationName", In: "query", Required: false, Schema: DataSchema{Type: "string"}},
	}
	getContract.Responses["200"] = ResponseContract{Description: "GraphQL query response", Schema: graphQLResponseSchema()}
	if err := registry.Register(Route{Path: canonical, Method: http.MethodGet, Handler: handler, HeadHandler: handler, Contract: getContract, Description: "Read-only GraphQL query transport"}); err != nil {
		return err
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		aliasContract := getContract
		if method == http.MethodPost {
			aliasContract = contract
		}
		aliasContract.OperationID = strings.ToLower(method) + "GraphQLAlias"
		if err := registry.Register(Route{Path: "/api/graphql", Method: method, Handler: handler, HeadHandler: handler, AliasOf: canonical, Contract: aliasContract, Description: "Direct GraphQL transport alias"}); err != nil {
			return err
		}
	}
	return nil
}

func decodeGraphQLRequest(w http.ResponseWriter, r *http.Request) (GraphQLRequest, error) {
	switch r.Method {
	case http.MethodGet:
		variables, err := decodeVariables(r.URL.Query().Get("variables"))
		if err != nil {
			return GraphQLRequest{}, err
		}
		return GraphQLRequest{
			Query:         r.URL.Query().Get("query"),
			Variables:     variables,
			OperationName: r.URL.Query().Get("operationName"),
		}, nil
	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, graphQLMaxBodyBytes)
		var request GraphQLRequest
		decoder := json.NewDecoder(r.Body)
		decoder.UseNumber()
		if err := decoder.Decode(&request); err != nil {
			return GraphQLRequest{}, err
		}
		var trailing any
		if err := decoder.Decode(&trailing); err != io.EOF {
			if err != nil {
				return GraphQLRequest{}, err
			}
			return GraphQLRequest{}, errors.New("request body must contain one JSON object")
		}
		return request, nil
	default:
		return GraphQLRequest{}, errors.New("method not allowed")
	}
}

func decodeVariables(raw string) (map[string]any, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var variables map[string]any
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&variables); err != nil {
		return nil, err
	}
	if variables == nil {
		return nil, errors.New("GraphQL variables must be a JSON object")
	}
	return variables, nil
}

func containsGraphQLMutation(query string) bool {
	trimmed := strings.TrimSpace(query)
	if strings.HasPrefix(trimmed, "mutation") {
		return true
	}
	for strings.HasPrefix(trimmed, "#") {
		_, rest, ok := strings.Cut(trimmed, "\n")
		if !ok {
			return false
		}
		trimmed = strings.TrimSpace(rest)
	}
	return strings.HasPrefix(trimmed, "mutation")
}

func writeGraphQLError(w http.ResponseWriter, err error) {
	var executionError GraphQLExecutionError
	status := http.StatusBadRequest
	code := "BAD_REQUEST"
	message := "Invalid GraphQL request"
	if errors.As(err, &executionError) {
		if executionError.Status >= 400 && executionError.Status <= 599 {
			status = executionError.Status
		}
		if executionError.Code != "" {
			code = executionError.Code
		}
		if executionError.Message != "" {
			message = executionError.Message
		} else {
			message = "GraphQL request failed"
		}
	} else {
		var sizeError *http.MaxBytesError
		if errors.As(err, &sizeError) {
			status = http.StatusRequestEntityTooLarge
			code = "CONTENT_TOO_LARGE"
			message = "GraphQL request body is too large"
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"errors": []any{map[string]any{"message": message, "extensions": map[string]any{"code": code, "status": status}}}})
}

func graphQLRequestSchema() *DataSchema {
	return &DataSchema{Type: "object", Title: "GraphQLRequest", Required: []string{"query"}, Properties: map[string]DataSchema{
		"query":         {Type: "string"},
		"variables":     {Type: "object", AdditionalProperties: &DataSchema{}},
		"operationName": {Type: "string"},
	}}
}

func graphQLResponseSchema() DataSchema {
	return DataSchema{Type: "object", Title: "GraphQLResponse", Properties: map[string]DataSchema{
		"data":   {Type: "object", AdditionalProperties: &DataSchema{}},
		"errors": {Type: "array", Items: &DataSchema{Type: "object", AdditionalProperties: &DataSchema{}}},
	}, Required: []string{"data"}}
}

func graphQLErrorResponseSchema() DataSchema {
	return DataSchema{Type: "object", Title: "GraphQLErrorResponse", Properties: map[string]DataSchema{
		"errors": {Type: "array", Items: &DataSchema{Type: "object", Required: []string{"message", "extensions"}, Properties: map[string]DataSchema{
			"message": {Type: "string"},
			"extensions": {Type: "object", Required: []string{"code", "status"}, Properties: map[string]DataSchema{
				"code": {Type: "string"}, "status": {Type: "integer", Format: "int32"},
			}},
		}}},
	}, Required: []string{"errors"}}
}
