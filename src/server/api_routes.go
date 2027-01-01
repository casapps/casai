package server

import (
	"strings"
	"unicode"

	"github.com/casapps/casai/src/server/api"
)

func healthRouteContract(operationID string, textResponse bool) api.APIContract {
	contentType := "application/json"
	schema := healthResponseSchema()
	if textResponse {
		contentType = "text/plain"
		schema = api.DataSchema{Type: "string"}
	}
	contract := api.APIContract{
		OperationID: operationID,
		Summary:     "Public health status",
		Tags:        []string{"server"},
		Responses: map[string]api.ResponseContract{
			"200": {Description: "Public health snapshot", ContentType: contentType, Schema: schema},
			"503": {Description: "Health information is temporarily unavailable", ContentType: contentType, Schema: schema},
		},
	}
	if textResponse {
		contract.MCPExclude = true
	} else if operationID == "getHealthAlias" {
		contract.MCPExclude = true
	}
	return contract
}

func healthResponseSchema() api.DataSchema {
	stringValue := api.DataSchema{Type: "string"}
	stringList := api.DataSchema{Type: "array", Items: &stringValue}
	return api.DataSchema{
		Type:     "object",
		Title:    "HealthResponse",
		Required: []string{"project", "status", "version", "go_version", "build", "uptime", "mode", "timestamp", "features", "checks", "stats"},
		Properties: map[string]api.DataSchema{
			"project":          {Type: "object", Required: []string{"name", "tagline", "description"}, Properties: map[string]api.DataSchema{"name": stringValue, "tagline": stringValue, "description": stringValue}},
			"status":           {Type: "string", Enum: []string{"healthy", "degraded", "unhealthy", "restart_required", "maintenance", "shutting_down"}},
			"pending_restart":  {Type: "boolean"},
			"restart_reason":   stringList,
			"degraded_reasons": stringList,
			"maintenance": {Type: "object", Required: []string{"reason", "message", "since", "self_healing"}, Properties: map[string]api.DataSchema{
				"reason": stringValue, "message": stringValue, "since": {Type: "string", Format: "date-time"},
				"self_healing": {Type: "object", Required: []string{"enabled", "exhausted", "attempts", "last_attempt", "next_attempt"}, Properties: map[string]api.DataSchema{
					"enabled": {Type: "boolean"}, "exhausted": {Type: "boolean"}, "attempts": {Type: "integer"},
					"last_attempt": {Type: "string", Format: "date-time"}, "next_attempt": {Type: "string", Format: "date-time"},
				}},
			}},
			"version": stringValue, "go_version": stringValue,
			"build":  {Type: "object", Required: []string{"commit", "date"}, Properties: map[string]api.DataSchema{"commit": stringValue, "date": {Type: "string", Format: "date-time"}}},
			"uptime": stringValue, "mode": stringValue, "timestamp": {Type: "string", Format: "date-time"},
			"features": {Type: "object", Required: []string{"geoip", "cache"}, Properties: map[string]api.DataSchema{"geoip": stringValue, "cache": {Type: "object", Required: []string{"fallback"}, Properties: map[string]api.DataSchema{"fallback": {Type: "boolean"}}}}},
			"checks":   {Type: "object", Required: []string{"database", "cache", "disk", "scheduler"}, Properties: map[string]api.DataSchema{"database": stringValue, "cache": stringValue, "disk": stringValue, "scheduler": stringValue}, AdditionalProperties: &stringValue},
			"stats":    {Type: "object", Required: []string{"requests_total", "requests_24h", "active_connections"}, Properties: map[string]api.DataSchema{"requests_total": {Type: "integer", Format: "int64"}, "requests_24h": {Type: "integer", Format: "int64"}, "active_connections": {Type: "integer"}}},
		},
	}
}

func pageRouteContract(slug string, jsonResponse bool) api.APIContract {
	operationID := "get" + exportedRouteName(slug)
	schema := pageResponseEnvelopeSchema(slug)
	contentType := "application/json"
	contract := api.APIContract{OperationID: operationID, Summary: "Read the " + strings.ReplaceAll(slug, "/", " ") + " page", Tags: []string{"public-pages"}}
	if !jsonResponse {
		operationID += "Text"
		contract.OperationID = operationID
		contract.Summary += " as plain text"
		contentType = "text/plain"
		schema = api.DataSchema{Type: "string"}
	}
	contract.Responses = map[string]api.ResponseContract{"200": {Description: contract.Summary, ContentType: contentType, Schema: schema}, "404": {Description: "Page not found", ContentType: "application/json", Schema: api.DataSchema{Type: "object", Properties: map[string]api.DataSchema{"error": {Type: "string"}, "message": {Type: "string"}}}}}
	return contract
}

func pageResponseEnvelopeSchema(slug string) api.DataSchema {
	return api.DataSchema{
		Type:     "object",
		Title:    exportedRouteName(slug) + "PageResponse",
		Required: []string{"ok", "data"},
		Properties: map[string]api.DataSchema{
			"ok":   {Type: "boolean"},
			"data": pageResponseSchema(slug),
		},
	}
}

func exportedRouteName(slug string) string {
	var output strings.Builder
	upper := true
	for _, character := range slug {
		if !unicode.IsLetter(character) && !unicode.IsDigit(character) {
			upper = true
			continue
		}
		if upper {
			output.WriteRune(unicode.ToUpper(character))
			upper = false
		} else {
			output.WriteRune(character)
		}
	}
	return output.String()
}

func pageResponseSchema(slug string) api.DataSchema {
	stringValue := api.DataSchema{Type: "string"}
	schema := api.DataSchema{Type: "object", Title: exportedRouteName(slug) + "PageData", Required: []string{"title", "content", "format", "language"}, Properties: map[string]api.DataSchema{
		"title": stringValue, "content": stringValue, "format": stringValue, "language": stringValue,
	}}
	if slug == "help" {
		schema.Required = append(schema.Required, "pages")
		schema.Properties["pages"] = api.DataSchema{Type: "array", Items: &api.DataSchema{Type: "object", Required: []string{"title", "path"}, Properties: map[string]api.DataSchema{"title": stringValue, "path": stringValue}}}
	}
	if slug == "contact" {
		requiredCondition := api.DataSchema{Type: "object", Required: []string{"field"}, Properties: map[string]api.DataSchema{
			"field": {Type: "string"}, "equals": {Type: "string"}, "in": {Type: "array", Items: &stringValue},
		}}
		maxLengthCondition := api.DataSchema{Type: "object", Required: []string{"prefix", "max_length"}, Properties: map[string]api.DataSchema{
			"prefix": {Type: "string"}, "max_length": {Type: "integer"},
		}}
		field := api.DataSchema{Type: "object", Required: []string{"name", "type", "required", "max_length", "required_when", "max_length_when"}, Properties: map[string]api.DataSchema{
			"name": {Type: "string"}, "type": {Type: "string"}, "required": {Type: "boolean"},
			"max_length": {Type: "integer", Nullable: true}, "required_when": {Type: "object", Nullable: true, Properties: requiredCondition.Properties},
			"max_length_when": {Type: "array", Items: &maxLengthCondition}, "options": {Type: "array", Items: &stringValue},
		}}
		fallback := api.DataSchema{Type: "object", Required: []string{"provider", "captcha_id", "question"}, Properties: map[string]api.DataSchema{
			"provider": {Type: "string"}, "captcha_id": {Type: "string"}, "question": {Type: "string"},
		}}
		schema.Required = []string{"fields", "captcha", "form_token", "types", "security_url", "abuse_email"}
		schema.Properties = map[string]api.DataSchema{
			"fields": {Type: "array", Items: &field},
			"captcha": {Type: "object", Required: []string{"provider"}, Properties: map[string]api.DataSchema{
				"provider": {Type: "string"}, "captcha_id": {Type: "string"}, "question": {Type: "string"},
				"site_key": {Type: "string"}, "fallback": fallback,
			}},
			"form_token": {Type: "string"}, "types": {Type: "array", Items: &stringValue},
			"security_url": {Type: "string"}, "abuse_email": {Type: "string"},
		}
	}
	if slug == "dpo" {
		schema.Required = []string{"name", "email", "privacy_url"}
		schema.Properties = map[string]api.DataSchema{"name": stringValue, "email": stringValue, "privacy_url": {Type: "string", Nullable: true}}
	}
	if slug == "help/mcp" {
		schema.Required = []string{"enabled", "url", "aliases", "auth", "tools", "project"}
		schema.Properties = map[string]api.DataSchema{
			"enabled": {Type: "boolean"}, "url": stringValue, "aliases": {Type: "array", Items: &stringValue},
			"auth":    {Type: "object", Required: []string{"scheme"}, Properties: map[string]api.DataSchema{"scheme": stringValue}},
			"tools":   {Type: "array", Items: &api.DataSchema{Type: "object", Required: []string{"name", "description"}, Properties: map[string]api.DataSchema{"name": stringValue, "description": stringValue}}},
			"project": stringValue,
		}
	}
	if slug == "privacy" {
		schema.Required = append(schema.Required, "privacy")
		share := api.DataSchema{Type: "object", Title: "PrivacyShare", Required: []string{"condition", "when", "data"}, Properties: map[string]api.DataSchema{"condition": stringValue, "when": stringValue, "data": stringValue}}
		thirdParty := api.DataSchema{Type: "object", Title: "PrivacyThirdParty", Required: []string{"name", "purpose", "data_sent", "policy_url"}, Properties: map[string]api.DataSchema{"name": stringValue, "purpose": stringValue, "data_sent": stringValue, "policy_url": stringValue}}
		schema.Properties["privacy"] = api.DataSchema{
			Type:     "object",
			Title:    "PrivacyPageDetails",
			Required: []string{"configured", "sold", "stored_on_server", "analytics_enabled", "cookies", "collection", "usage", "security", "retention", "sharing", "third_parties", "dpo_name", "dpo_email", "opt_out_url"},
			Properties: map[string]api.DataSchema{
				"configured": {Type: "boolean"}, "sold": {Type: "boolean"}, "stored_on_server": {Type: "boolean"}, "analytics_enabled": {Type: "boolean"},
				"cookies": {Type: "object", AdditionalProperties: &stringValue}, "collection": stringValue, "usage": stringValue, "security": stringValue, "retention": stringValue,
				"sharing": {Type: "array", Items: &share}, "third_parties": {Type: "array", Items: &thirdParty},
				"dpo_name": stringValue, "dpo_email": stringValue, "opt_out_url": stringValue,
			},
		}
	}
	if slug == "security" {
		contact := api.DataSchema{Type: "object", Title: "SecurityContact", Required: []string{"type", "value"}, Properties: map[string]api.DataSchema{"type": stringValue, "value": stringValue}}
		nullableString := api.DataSchema{Type: "string", Nullable: true}
		pgp := api.DataSchema{Type: "object", Title: "SecurityPGP", Required: []string{"available", "url", "fingerprint"}, Properties: map[string]api.DataSchema{"available": {Type: "boolean"}, "url": nullableString, "fingerprint": nullableString}}
		schema.Required = []string{"contacts", "expires", "pgp", "policy_url", "thanks_url"}
		schema.Properties = map[string]api.DataSchema{
			"contacts": {Type: "array", Items: &contact}, "expires": stringValue, "pgp": pgp,
			"policy_url": nullableString, "thanks_url": nullableString, "report_url": nullableString,
		}
	}
	if slug == "security/policy" {
		schema.Required = []string{"policy"}
		schema.Properties = map[string]api.DataSchema{"policy": stringValue}
	}
	if slug == "security/thanks" {
		entry := api.DataSchema{Type: "object", Title: "SecurityThanksEntry", Required: []string{"credit", "date", "severity"}, Properties: map[string]api.DataSchema{
			"credit": stringValue, "date": {Type: "string", Format: "date"}, "severity": {Type: "string", Enum: []string{"critical", "high", "medium", "low", "informational"}},
		}}
		schema.Required = []string{"entries"}
		schema.Properties = map[string]api.DataSchema{"entries": {Type: "array", Items: &entry}}
	}
	return schema
}
