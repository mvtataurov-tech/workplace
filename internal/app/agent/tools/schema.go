package tools

import (
	"reflect"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
)

// SchemaFromStruct генерирует agent.Schema (JSON Schema) из Go-структуры
// параметров инструмента через reflect (AGENT-TOOLS-01).
//
// Поддерживаемые теги:
//   - `json:"name"` — имя свойства (пустое или «-» — поле пропускается);
//   - `jsonschema:"required,description=...,enum=a|b|c"` — опции через запятую.
//
// Типы маппятся: string → "string", bool → "boolean", целые → "integer",
// float → "number", срез/массив строк → "array", остальное (map, struct,
// any) → "object". Указатели разыменовываются.
func SchemaFromStruct(params any) agent.Schema {
	schema := agent.Schema{
		Type:       "object",
		Properties: map[string]*agent.Property{},
	}

	t := reflect.TypeOf(params)
	if t == nil {
		return schema
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return schema
	}

	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if field.PkgPath != "" {
			continue // неэкспортируемое поле
		}

		name := field.Name
		if jsonTag, ok := field.Tag.Lookup("json"); ok {
			base, _, _ := strings.Cut(jsonTag, ",")
			if base != "" && base != "-" {
				name = base
			} else if base == "-" {
				continue
			}
		}

		prop := &agent.Property{Type: jsonSchemaType(field.Type)}

		// Опции из тега jsonschema.
		if tag, ok := field.Tag.Lookup("jsonschema"); ok {
			for _, opt := range strings.Split(tag, ",") {
				opt = strings.TrimSpace(opt)
				switch {
				case opt == "required":
					schema.Required = append(schema.Required, name)
				case strings.HasPrefix(opt, "description="):
					prop.Description = strings.TrimPrefix(opt, "description=")
				case strings.HasPrefix(opt, "enum="):
					for _, v := range strings.Split(strings.TrimPrefix(opt, "enum="), "|") {
						if v != "" {
							prop.Enum = append(prop.Enum, v)
						}
					}
				}
			}
		}

		schema.Properties[name] = prop
	}
	return schema
}

// jsonSchemaType маппит Go-тип в тип JSON Schema.
func jsonSchemaType(t reflect.Type) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "boolean"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "integer"
	case reflect.Float32, reflect.Float64:
		return "number"
	case reflect.Slice, reflect.Array:
		// Элементы — строки, если все элементы строковые (иначе тоже array).
		if t.Elem().Kind() == reflect.String {
			return "array"
		}
		return "array"
	default:
		return "object"
	}
}
