package mcpserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// Tool contracts are Go structs; the JSON Schemas sent to clients are derived from them so a
// schema can never drift from what the app decodes or returns. Field tags:
//
//	json:"name,omitempty"  property name; outputs list fields without omitempty as required
//	desc:"..."             description
//	enum:"a,b,c"           allowed string values
//	min:"1" max:"50"       inclusive numeric bounds
//	req:"1"                required input property

type fieldInfo struct {
	name      string
	omitempty bool
	field     reflect.StructField
	index     []int
}

// structFields lists the JSON properties of t, flattening embedded structs as encoding/json does.
func structFields(t reflect.Type) []fieldInfo {
	var out []fieldInfo
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous && f.Type.Kind() == reflect.Struct && f.Tag.Get("json") == "" {
			for _, sub := range structFields(f.Type) {
				sub.index = append([]int{i}, sub.index...)
				out = append(out, sub)
			}
			continue
		}
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if name == "" {
			name = f.Name
		}
		out = append(out, fieldInfo{
			name:      name,
			omitempty: slices.Contains(strings.Split(opts, ","), "omitempty"),
			field:     f,
			index:     []int{i},
		})
	}
	return out
}

// inputSchema is the JSON Schema of a tool's arguments.
func inputSchema(t reflect.Type) map[string]any { return objectSchema(t, true) }

// outputSchema is the JSON Schema of a tool's structured result.
func outputSchema(t reflect.Type) map[string]any { return objectSchema(t, false) }

func objectSchema(t reflect.Type, input bool) map[string]any {
	props := map[string]any{}
	var required []string
	for _, fi := range structFields(t) {
		props[fi.name] = fieldSchema(fi.field, input)
		if (input && fi.field.Tag.Get("req") != "") || (!input && !fi.omitempty) {
			required = append(required, fi.name)
		}
	}
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	if input {
		s["additionalProperties"] = false
	}
	return s
}

func fieldSchema(f reflect.StructField, input bool) map[string]any {
	s := typeSchema(f.Type, input)
	if d := f.Tag.Get("desc"); d != "" {
		s["description"] = d
	}
	if e := f.Tag.Get("enum"); e != "" {
		s["enum"] = strings.Split(e, ",")
	}
	if v := f.Tag.Get("min"); v != "" {
		n, _ := strconv.Atoi(v)
		s["minimum"] = n
	}
	if v := f.Tag.Get("max"); v != "" {
		n, _ := strconv.Atoi(v)
		s["maximum"] = n
	}
	return s
}

func typeSchema(t reflect.Type, input bool) map[string]any {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.Slice, reflect.Array:
		return map[string]any{"type": "array", "items": typeSchema(t.Elem(), input)}
	case reflect.Struct:
		return objectSchema(t, input)
	}
	panic(fmt.Sprintf("mcpserver: no JSON Schema for %s", t))
}

// decodeArgs strictly decodes raw tool arguments into a new value of type t and checks the
// req, enum, min and max tags. The error is written for the model to correct its call.
func decodeArgs(t reflect.Type, raw json.RawMessage) (reflect.Value, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		raw = []byte("{}")
	}
	var present map[string]json.RawMessage
	if err := json.Unmarshal(raw, &present); err != nil {
		return reflect.Value{}, errors.New("arguments must be a JSON object")
	}
	fields := structFields(t)
	v := reflect.New(t)
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v.Interface()); err != nil {
		var typeErr *json.UnmarshalTypeError
		switch {
		case errors.As(err, &typeErr):
			return reflect.Value{}, fmt.Errorf("%q must be %s, got %s", typeErr.Field, jsonTypeName(typeErr.Type), typeErr.Value)
		case strings.HasPrefix(err.Error(), "json: unknown field "):
			names := make([]string, 0, len(fields))
			for _, fi := range fields {
				names = append(names, fi.name)
			}
			return reflect.Value{}, fmt.Errorf("%s (allowed: %s)", strings.TrimPrefix(err.Error(), "json: "), strings.Join(names, ", "))
		}
		return reflect.Value{}, err
	}
	for _, fi := range fields {
		val, ok := present[fi.name]
		if !ok || string(val) == "null" {
			if fi.field.Tag.Get("req") != "" {
				return reflect.Value{}, fmt.Errorf("%q is required", fi.name)
			}
			continue
		}
		fv := v.Elem().FieldByIndex(fi.index)
		for fv.Kind() == reflect.Pointer {
			fv = fv.Elem()
		}
		if e := fi.field.Tag.Get("enum"); e != "" {
			allowed := strings.Split(e, ",")
			if !slices.Contains(allowed, fv.String()) {
				return reflect.Value{}, fmt.Errorf("%q must be one of %s, got %q", fi.name, strings.Join(allowed, ", "), fv.String())
			}
		}
		if n, ok := intValue(fv); ok {
			if lo := fi.field.Tag.Get("min"); lo != "" {
				if m, _ := strconv.ParseInt(lo, 10, 64); n < m {
					return reflect.Value{}, fmt.Errorf("%q must be at least %d, got %d", fi.name, m, n)
				}
			}
			if hi := fi.field.Tag.Get("max"); hi != "" {
				if m, _ := strconv.ParseInt(hi, 10, 64); n > m {
					return reflect.Value{}, fmt.Errorf("%q must be at most %d, got %d", fi.name, m, n)
				}
			}
		}
	}
	return v, nil
}

func intValue(v reflect.Value) (int64, bool) {
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int(), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return int64(v.Uint()), true
	}
	return 0, false
}

func jsonTypeName(t reflect.Type) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.String:
		return "a string"
	case reflect.Bool:
		return "a boolean"
	case reflect.Float32, reflect.Float64:
		return "a number"
	case reflect.Slice, reflect.Array:
		return "an array"
	case reflect.Struct, reflect.Map:
		return "an object"
	}
	if _, ok := intValue(reflect.Zero(t)); ok {
		return "an integer"
	}
	return t.String()
}
