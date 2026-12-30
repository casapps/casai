package graphql

import (
	"encoding/json"
	"sort"
	"strconv"

	"github.com/casapps/casai/src/server/api"
)

func normalizeOutput(value interface{}, schema api.DataSchema) interface{} {
	if value == nil {
		return nil
	}
	if schema.Title == "HealthResponse" {
		return normalizeHealth(value, schema)
	}
	if len(schema.OneOf) > 0 {
		mapping, ok := value.(map[string]interface{})
		if !ok {
			return nil
		}
		discriminator, _ := mapping[graphQLName(schema.Discriminator)].(string)
		for _, alternative := range schema.OneOf {
			if discriminator == alternative.Name {
				return normalizeOutput(mapping, alternative.DataSchema)
			}
		}
		return nil
	}
	switch schema.Type {
	case "array":
		items, ok := value.([]interface{})
		if !ok || schema.Items == nil {
			return nil
		}
		result := make([]interface{}, 0, len(items))
		for _, item := range items {
			result = append(result, normalizeOutput(item, *schema.Items))
		}
		return result
	case "object":
		mapping, ok := value.(map[string]interface{})
		if !ok {
			return nil
		}
		if schema.AdditionalProperties != nil {
			keys := make([]string, 0, len(mapping))
			for key := range mapping {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			entries := make([]interface{}, 0, len(keys))
			for _, key := range keys {
				entries = append(entries, map[string]interface{}{
					"key": key, "value": normalizeOutput(mapping[key], *schema.AdditionalProperties),
				})
			}
			return entries
		}
		result := make(map[string]interface{}, len(schema.Properties))
		for name, property := range schema.Properties {
			if item, exists := mapping[name]; exists {
				result[graphQLName(name)] = normalizeOutput(item, property)
			}
		}
		return result
	case "integer":
		if number, ok := value.(json.Number); ok {
			if schema.Format == "uint64" {
				parsed, err := strconv.ParseUint(number.String(), 10, 64)
				if err == nil {
					return parsed
				}
			} else {
				parsed, err := strconv.ParseInt(number.String(), 10, 64)
				if err == nil {
					return parsed
				}
			}
		}
	case "number":
		if number, ok := value.(json.Number); ok {
			parsed, err := number.Float64()
			if err == nil {
				return parsed
			}
		}
	}
	return value
}

func normalizeHealth(value interface{}, schema api.DataSchema) interface{} {
	mapping, ok := value.(map[string]interface{})
	if !ok {
		return nil
	}
	result := make(map[string]interface{}, len(schema.Properties))
	for name, property := range schema.Properties {
		item, exists := mapping[name]
		if !exists {
			continue
		}
		switch name {
		case "checks":
			result[graphQLName(name)] = healthCheckEntries(item)
		case "stats":
			result[graphQLName(name)] = healthStatEntries(item)
		default:
			result[graphQLName(name)] = normalizeOutput(item, property)
		}
	}
	return result
}

func healthCheckEntries(value interface{}) []interface{} {
	mapping, ok := value.(map[string]interface{})
	if !ok {
		return []interface{}{}
	}
	keys := sortedKeys(mapping)
	entries := make([]interface{}, 0, len(keys))
	for _, name := range keys {
		status, _ := mapping[name].(string)
		entries = append(entries, map[string]interface{}{"name": name, "status": status, "message": ""})
	}
	return entries
}

func healthStatEntries(value interface{}) []interface{} {
	mapping, ok := value.(map[string]interface{})
	if !ok {
		return []interface{}{}
	}
	keys := sortedKeys(mapping)
	entries := make([]interface{}, 0, len(keys))
	for _, name := range keys {
		entries = append(entries, map[string]interface{}{"name": name, "value": asInt64(mapping[name])})
	}
	return entries
}

func sortedKeys(mapping map[string]interface{}) []string {
	keys := make([]string, 0, len(mapping))
	for key := range mapping {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func asInt64(value interface{}) interface{} {
	switch typed := value.(type) {
	case int:
		return int64(typed)
	case int32:
		return int64(typed)
	case int64:
		return typed
	case json.Number:
		parsed, err := typed.Int64()
		if err == nil {
			return parsed
		}
	case float64:
		return int64(typed)
	case string:
		parsed, err := strconv.ParseInt(typed, 10, 64)
		if err == nil {
			return parsed
		}
	}
	return nil
}
