package outputrule

import (
	"encoding/json"
	"reflect"
	"strings"
)

type schemaObject = map[string]any

func object(properties schemaObject, required ...string) schemaObject {
	s := schemaObject{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

// Describe the same scalar and list fields used by the strict test decoder.
// Keep unsupported additions visible to the developer generating the guide.
func sampleProperties() schemaObject {
	properties := schemaObject{}
	for _, f := range reflect.VisibleFields(reflect.TypeFor[TestInput]()) {
		if f.Anonymous {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch f.Type.Kind() {
		case reflect.Int:
			properties[name] = schemaObject{"type": "integer", "minimum": 0, "maximum": maxSampleNumber}
		case reflect.String:
			properties[name] = schemaObject{"type": "string"}
		case reflect.Slice:
			properties[name] = schemaObject{"type": "array", "items": schemaObject{"type": "string"}}
		default:
			panic("unsupported test input field " + f.Name)
		}
	}
	return properties
}

func paramSchema(p Processor, tag bool) (schemaObject, bool) {
	field := "source"
	if tag {
		field = FieldTag
	}
	fields := schemaObject{}
	var required []string
	for _, f := range p.Fields {
		if !f.ShowWhen.Visible(map[string]string{"field": field}) {
			continue
		}
		prop := schemaObject{"type": "string", "title": f.Label}
		if f.Type == FieldChoice {
			prop["enum"] = f.Choices
		}
		if f.Key == "field" && p.Stage == StageTarget {
			if tag {
				fields[f.Key] = schemaObject{"const": FieldTag}
				required = append(required, f.Key)
				continue
			}
			var choices []string
			for _, choice := range f.Choices {
				if choice != FieldTag {
					choices = append(choices, choice)
				}
			}
			prop["enum"] = choices
		}
		if f.Type == FieldMultiChoice {
			prop["description"] = "Comma-separated selection of " + strings.Join(f.Choices, ", ")
		}
		if !f.Optional {
			prop["minLength"] = 1
		}
		if f.Default != "" || f.Optional {
			prop["default"] = f.Default
		} else {
			required = append(required, f.Key)
		}
		fields[f.Key] = prop
	}
	return object(fields, required...), len(required) > 0
}

func actionSchema(p Processor) schemaObject {
	params, required := paramSchema(p, false)
	if p.Stage == StageTarget {
		tag, _ := paramSchema(p, true)
		params = schemaObject{"oneOf": []schemaObject{params, tag}}
	}
	keys := []string{"processor"}
	if required {
		keys = append(keys, "params")
	}
	s := object(schemaObject{
		"processor": schemaObject{"const": p.ID},
		"params":    params,
	}, keys...)
	s["description"] = p.Description
	return s
}

// Schema describes the portable syntax. Only the compiler can validate
// expressions, stage dependencies and the results of running assertions.
func Schema() json.RawMessage {
	actions := make([]schemaObject, 0, len(All))
	for _, p := range All {
		actions = append(actions, actionSchema(p))
	}
	condition := object(schemaObject{
		"field": schemaObject{"enum": ConditionFields},
		"op":    schemaObject{"enum": ConditionOps},
		"value": schemaObject{"type": "string"},
	}, "field", "op")
	condition["if"] = schemaObject{"properties": schemaObject{"op": schemaObject{"enum": []string{"empty", "not_empty"}}}}
	condition["else"] = schemaObject{"required": []string{"value"}, "properties": schemaObject{"value": schemaObject{"minLength": 1}}}
	expect := object(schemaObject{
		"tags":    schemaObject{"type": "object", "minProperties": 1, "additionalProperties": schemaObject{"type": []string{"string", "null"}, "minLength": 1}},
		"matched": schemaObject{"type": "boolean"}, "path_changed": schemaObject{"type": "boolean"},
		"album_folder": schemaObject{"type": "string"}, "track_file": schemaObject{"type": "string"}, "collision_folder": schemaObject{"type": "string"},
	})
	expect["minProperties"] = 1
	test := object(schemaObject{"name": schemaObject{"type": "string"}, "input": object(sampleProperties()), "expect": expect}, "input", "expect")
	doc := object(schemaObject{
		"version":    schemaObject{"const": DocumentVersion},
		"name":       schemaObject{"type": "string", "maxLength": 80},
		"match":      schemaObject{"enum": []string{"all", "any"}, "default": "all"},
		"conditions": schemaObject{"type": "array", "items": condition, "maxItems": 32},
		"actions":    schemaObject{"type": "array", "items": schemaObject{"oneOf": actions}, "minItems": 1, "maxItems": 32},
		"tests":      schemaObject{"type": "array", "items": test, "maxItems": maxTests},
	}, "version", "actions")
	doc["$schema"] = "https://json-schema.org/draft/2020-12/schema"
	doc["title"] = "AMDL processing rule"
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		panic(err)
	}
	return raw
}
