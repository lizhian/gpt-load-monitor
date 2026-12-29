//go:build browser

package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

var updateWebContract = flag.Bool("update-web-contract", false, "regenerate the browser's JSON types")

// Mirror the JSON shapes actually served by this monitor. Unsupported shapes
// fail the test rather than silently weakening the browser's type checks.
func TestWebContract(t *testing.T) {
	const path = "web/contract.d.ts"
	types := make(webTypes)
	for _, message := range []any{
		dashboardResponse{}, modelCacheData{},
		fastModeInput{}, fastModeResponse{}, resetCreditPolicyInput{}, resetCreditResponse{},
		modelDetectConfigInput{}, modelDetectResponse{},
	} {
		types.describe(reflect.TypeOf(message), "")
	}
	var out strings.Builder
	out.WriteString("// Generated from Go JSON contracts by go generate . — do not edit.\n")
	for _, name := range slices.Sorted(maps.Keys(types)) {
		fmt.Fprintf(&out, "\nexport type %s = %s;\n", name, types[name])
	}
	if *updateWebContract {
		if err := os.WriteFile(path, []byte(out.String()), 0644); err != nil {
			t.Fatal(err)
		}
		return
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != out.String() {
		t.Fatalf("%s is out of date, run go generate .", path)
	}
}

type webTypes map[string]string

func (types webTypes) describe(t reflect.Type, indent string) string {
	marshaler := reflect.TypeFor[json.Marshaler]()
	if t.Implements(marshaler) || reflect.PointerTo(t).Implements(marshaler) {
		panic("custom JSON encoding requires an explicit mapping for " + t.String())
	}
	switch t.Kind() {
	case reflect.Bool:
		return "boolean"
	case reflect.String:
		return "string"
	case reflect.Int, reflect.Int64, reflect.Float64:
		return "number"
	case reflect.Pointer:
		return types.describe(t.Elem(), indent) + " | null"
	case reflect.Slice:
		return "Array<" + types.describe(t.Elem(), indent) + "> | null"
	case reflect.Struct:
		name := t.Name()
		if name == "" || strings.Contains(name, "[") {
			return types.fields(t, indent)
		}
		name = strings.ToUpper(name[:1]) + name[1:]
		if prior, ok := types[name]; ok && prior == "" {
			panic("recursive JSON type " + name)
		}
		prior, declared := types[name]
		types[name] = ""
		definition := types.fields(t, "")
		if declared && prior != definition {
			panic("conflicting JSON definitions for " + name)
		}
		types[name] = definition
		return name
	default:
		panic("unsupported JSON field type " + t.String())
	}
}

func (types webTypes) fields(t reflect.Type, indent string) string {
	var out strings.Builder
	out.WriteString("{\n")
	for _, f := range reflect.VisibleFields(t) {
		if !f.IsExported() || f.Anonymous {
			continue
		}
		key, options, _ := strings.Cut(f.Tag.Get("json"), ",")
		if key == "-" {
			continue
		}
		if key == "" || (options != "" && options != "omitempty") {
			panic("unsupported JSON tag for " + t.String() + "." + f.Name)
		}
		value := types.describe(f.Type, indent+"  ")
		// Input pointers track presence when decoding. Browser requests
		// omit unused fields and never send null as an input value.
		if strings.HasSuffix(t.Name(), "Input") {
			value = strings.TrimSuffix(value, " | null")
		}
		if options == "omitempty" {
			key += "?"
			value = strings.TrimSuffix(value, " | null")
		} else if len(f.Index) > 1 && t.Field(f.Index[0]).Type.Kind() == reflect.Pointer {
			// An absent embedded pointer omits all its projected fields.
			key += "?"
		}
		fmt.Fprintf(&out, "%s  %s: %s;\n", indent, key, value)
	}
	return out.String() + indent + "}"
}
