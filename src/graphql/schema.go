package graphql

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	gql "github.com/graphql-go/graphql"
	"github.com/graphql-go/graphql/language/ast"

	"github.com/casapps/casai/src/server/api"
)

type typeBuilder struct {
	objects map[string]*gql.Object
	known   map[string]string
	enums   map[string]*gql.Enum
	inputs  map[string]*gql.InputObject
}

func newTypeBuilder() *typeBuilder {
	return &typeBuilder{objects: make(map[string]*gql.Object), known: make(map[string]string), enums: make(map[string]*gql.Enum), inputs: make(map[string]*gql.InputObject)}
}

func (builder *typeBuilder) output(schema api.DataSchema, hint string) (gql.Output, error) {
	if len(schema.OneOf) > 0 {
		return builder.union(schema, hint)
	}
	switch schema.Type {
	case "string":
		if len(schema.Enum) > 0 {
			return builder.enum(schema, hint), nil
		}
		return gql.String, nil
	case "boolean":
		return gql.Boolean, nil
	case "integer":
		switch schema.Format {
		case "int64":
			return int64Scalar, nil
		case "uint64":
			return uint64Scalar, nil
		default:
			return gql.Int, nil
		}
	case "number":
		return gql.Float, nil
	case "array":
		if schema.Items == nil {
			return nil, errors.New("GraphQL array schema requires an item schema")
		}
		item, err := builder.output(*schema.Items, hint+"Item")
		if err != nil {
			return nil, err
		}
		return gql.NewList(item.(gql.Type)), nil
	case "object":
		return builder.object(schema, hint)
	default:
		return nil, fmt.Errorf("unsupported GraphQL schema type %q", schema.Type)
	}
}

func (builder *typeBuilder) input(schema api.DataSchema, hint string) (gql.Input, error) {
	if len(schema.OneOf) > 0 {
		return nil, errors.New("GraphQL union types cannot be used as arguments")
	}
	switch schema.Type {
	case "string":
		if len(schema.Enum) > 0 {
			return builder.enum(schema, hint), nil
		}
		return gql.String, nil
	case "boolean":
		return gql.Boolean, nil
	case "integer":
		switch schema.Format {
		case "int64":
			return int64Scalar, nil
		case "uint64":
			return uint64Scalar, nil
		default:
			return gql.Int, nil
		}
	case "number":
		return gql.Float, nil
	case "array":
		if schema.Items == nil {
			return nil, errors.New("GraphQL array input requires an item schema")
		}
		item, err := builder.input(*schema.Items, hint+"Item")
		if err != nil {
			return nil, err
		}
		return gql.NewList(item.(gql.Type)), nil
	case "object":
		if schema.AdditionalProperties != nil {
			return nil, errors.New("GraphQL map arguments are not supported")
		}
		name := schemaTypeName(schema, hint) + "Input"
		if existing := builder.inputs[name]; existing != nil {
			return existing, nil
		}
		fields := make(gql.InputObjectConfigFieldMap, len(schema.Properties))
		for propertyName, propertySchema := range schema.Properties {
			fieldName := graphQLName(propertyName)
			fieldType, err := builder.input(propertySchema, name+typeName(fieldName))
			if err != nil {
				return nil, err
			}
			if containsSchema(schema.Required, propertyName) {
				fieldType = gql.NewNonNull(fieldType.(gql.Type))
			}
			fields[fieldName] = &gql.InputObjectFieldConfig{Type: fieldType}
		}
		input := gql.NewInputObject(gql.InputObjectConfig{Name: name, Fields: fields})
		if input.Error() != nil {
			return nil, input.Error()
		}
		builder.inputs[name] = input
		return input, nil
	default:
		return nil, fmt.Errorf("unsupported GraphQL input schema type %q", schema.Type)
	}
}

func (builder *typeBuilder) object(schema api.DataSchema, hint string) (gql.Output, error) {
	if schema.AdditionalProperties != nil {
		value, err := builder.output(*schema.AdditionalProperties, hint+"Value")
		if err != nil {
			return nil, err
		}
		encoded, err := json.Marshal(*schema.AdditionalProperties)
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256(encoded)
		fingerprint := hex.EncodeToString(digest[:])
		name := "KeyValue_" + schemaSuffix(*schema.AdditionalProperties) + "_" + fingerprint[:12]
		object, err := builder.keyValueObject(name, value)
		if err != nil {
			return nil, err
		}
		return gql.NewList(object), nil
	}
	name := schemaTypeName(schema, hint)
	encoded, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(encoded)
	fingerprint := hex.EncodeToString(digest[:])
	if previous := builder.known[name]; previous != "" && previous != fingerprint {
		name += "_" + fingerprint[:8]
	}
	if existing := builder.objects[name]; existing != nil {
		return existing, nil
	}
	fields := make(gql.Fields, len(schema.Properties))
	for propertyName, propertySchema := range schema.Properties {
		fieldName := graphQLName(propertyName)
		if _, exists := fields[fieldName]; exists {
			return nil, fmt.Errorf("GraphQL field name collision %q in %s", fieldName, name)
		}
		fieldType, err := builder.output(propertySchema, name+typeName(fieldName))
		if err != nil {
			return nil, err
		}
		if containsSchema(schema.Required, propertyName) {
			fieldType = gql.NewNonNull(fieldType.(gql.Type))
		}
		fields[fieldName] = &gql.Field{Type: fieldType}
	}
	if len(fields) == 0 {
		return nil, fmt.Errorf("GraphQL object %q has no fixed properties", name)
	}
	object := gql.NewObject(gql.ObjectConfig{Name: name, Fields: fields})
	if object.Error() != nil {
		return nil, object.Error()
	}
	builder.known[name] = fingerprint
	builder.objects[name] = object
	return object, nil
}

func (builder *typeBuilder) keyValueObject(name string, value gql.Output) (*gql.Object, error) {
	if object := builder.objects[name]; object != nil {
		return object, nil
	}
	object := gql.NewObject(gql.ObjectConfig{Name: name, Fields: gql.Fields{
		"key":   &gql.Field{Type: gql.NewNonNull(gql.String)},
		"value": &gql.Field{Type: value},
	}})
	if object.Error() != nil {
		return nil, object.Error()
	}
	builder.objects[name] = object
	return object, nil
}

func (builder *typeBuilder) enum(schema api.DataSchema, hint string) *gql.Enum {
	name := schemaTypeName(schema, hint)
	if existing := builder.enums[name]; existing != nil {
		return existing
	}
	values := make(gql.EnumValueConfigMap, len(schema.Enum))
	used := make(map[string]struct{}, len(schema.Enum))
	for index, value := range schema.Enum {
		valueName := enumName(value)
		if valueName == "" || unicode.IsDigit([]rune(valueName)[0]) {
			valueName = "VALUE_" + strconv.Itoa(index)
		}
		if _, exists := used[valueName]; exists {
			valueName += "_" + strconv.Itoa(index)
		}
		used[valueName] = struct{}{}
		values[valueName] = &gql.EnumValueConfig{Value: value}
	}
	value := gql.NewEnum(gql.EnumConfig{Name: name, Values: values})
	builder.enums[name] = value
	return value
}

func (builder *typeBuilder) union(schema api.DataSchema, hint string) (gql.Output, error) {
	name := schemaTypeName(schema, "Union"+typeName(schema.Discriminator))
	objects := make([]*gql.Object, 0, len(schema.OneOf))
	byDiscriminator := make(map[string]*gql.Object, len(schema.OneOf))
	for _, alternative := range schema.OneOf {
		output, err := builder.object(alternative.DataSchema, alternative.Name)
		if err != nil {
			return nil, err
		}
		object, ok := output.(*gql.Object)
		if !ok {
			return nil, errors.New("GraphQL union member must be an object")
		}
		objects = append(objects, object)
		byDiscriminator[alternative.Name] = object
	}
	union := gql.NewUnion(gql.UnionConfig{Name: name, Types: objects, ResolveType: func(params gql.ResolveTypeParams) *gql.Object {
		mapping, _ := params.Value.(map[string]interface{})
		value, _ := mapping[graphQLName(schema.Discriminator)].(string)
		return byDiscriminator[value]
	}})
	if union.Error() != nil {
		return nil, union.Error()
	}
	return union, nil
}

var int64Scalar = gql.NewScalar(gql.ScalarConfig{
	Name:      "Int64",
	Serialize: serializeInt64,
	ParseValue: func(value interface{}) interface{} {
		parsed, ok := parseSigned(value)
		if ok {
			return parsed
		}
		return nil
	},
	ParseLiteral: func(value ast.Value) interface{} {
		if integer, ok := value.(*ast.IntValue); ok {
			parsed, err := strconv.ParseInt(integer.Value, 10, 64)
			if err == nil {
				return parsed
			}
		}
		return nil
	},
})

var uint64Scalar = gql.NewScalar(gql.ScalarConfig{
	Name:      "UInt64",
	Serialize: serializeUint64,
	ParseValue: func(value interface{}) interface{} {
		parsed, ok := parseUnsigned(value)
		if ok {
			return parsed
		}
		return nil
	},
	ParseLiteral: func(value ast.Value) interface{} {
		if integer, ok := value.(*ast.IntValue); ok {
			parsed, err := strconv.ParseUint(integer.Value, 10, 64)
			if err == nil {
				return parsed
			}
		}
		return nil
	},
})

func serializeInt64(value interface{}) interface{} {
	parsed, ok := parseSigned(value)
	if !ok {
		return nil
	}
	return json.Number(strconv.FormatInt(parsed, 10))
}

func serializeUint64(value interface{}) interface{} {
	parsed, ok := parseUnsigned(value)
	if !ok {
		return nil
	}
	return json.Number(strconv.FormatUint(parsed, 10))
}

func parseSigned(value interface{}) (int64, bool) {
	switch typed := value.(type) {
	case int:
		return int64(typed), true
	case int32:
		return int64(typed), true
	case int64:
		return typed, true
	case json.Number:
		parsed, err := typed.Int64()
		return parsed, err == nil
	case string:
		parsed, err := strconv.ParseInt(typed, 10, 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

func parseUnsigned(value interface{}) (uint64, bool) {
	switch typed := value.(type) {
	case uint:
		return uint64(typed), true
	case uint32:
		return uint64(typed), true
	case uint64:
		return typed, true
	case json.Number:
		parsed, err := strconv.ParseUint(typed.String(), 10, 64)
		return parsed, err == nil
	case string:
		parsed, err := strconv.ParseUint(typed, 10, 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

func graphQLName(value string) string {
	parts := strings.FieldsFunc(value, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' })
	if len(parts) == 0 {
		return "field"
	}
	var result strings.Builder
	for index, part := range parts {
		if index == 0 {
			result.WriteString(lowerInitialism(part))
		} else {
			runes := []rune(part)
			if len(runes) > 0 {
				result.WriteString(strings.ToUpper(string(runes[0])) + string(runes[1:]))
			}
		}
	}
	name := result.String()
	if name == "" || unicode.IsDigit([]rune(name)[0]) {
		return "field" + name
	}
	return name
}

func typeName(value string) string {
	name := graphQLName(value)
	runes := []rune(name)
	if len(runes) == 0 {
		return "Field"
	}
	return strings.ToUpper(string(runes[0])) + string(runes[1:])
}

func lowerInitialism(value string) string {
	runes := []rune(value)
	if len(runes) == 0 || !unicode.IsUpper(runes[0]) {
		return value
	}
	end := 0
	for index, character := range runes {
		if !unicode.IsUpper(character) {
			break
		}
		if index+1 < len(runes) && unicode.IsLower(runes[index+1]) {
			if index == 0 {
				end = 1
			}
			break
		}
		end = index + 1
	}
	return strings.ToLower(string(runes[:end])) + string(runes[end:])
}

func schemaTypeName(schema api.DataSchema, hint string) string {
	name := schema.Title
	if name == "" {
		name = schema.Description
	}
	if name == "" {
		name = hint
	}
	name = graphQLName(name)
	runes := []rune(name)
	if len(runes) == 0 {
		return "Object"
	}
	return strings.ToUpper(string(runes[0])) + string(runes[1:])
}

func schemaSuffix(schema api.DataSchema) string {
	if schema.Type == "" {
		return "Document"
	}
	return schemaTypeName(api.DataSchema{}, schema.Type+schema.Format)
}

func enumName(value string) string {
	var result strings.Builder
	lastUnderscore := false
	for _, character := range value {
		if unicode.IsLetter(character) || unicode.IsDigit(character) || character == '_' {
			result.WriteRune(unicode.ToUpper(character))
			lastUnderscore = character == '_'
		} else if !lastUnderscore {
			result.WriteByte('_')
			lastUnderscore = true
		}
	}
	return strings.Trim(result.String(), "_")
}

func containsSchema(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}
