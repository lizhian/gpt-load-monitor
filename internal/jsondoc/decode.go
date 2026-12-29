// Package jsondoc checks that a JSON object gives each field a single
// value. encoding/json otherwise merges duplicate fields, even reusing
// previously decoded slice elements for a replacement array.
package jsondoc

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"unicode/utf8"
)

// Unmarshal accepts extra fields in upstream responses and dictionary
// entries. As with json.Unmarshal, discard the result on any error.
func Unmarshal[T any](raw []byte, dst *T) error {
	if err := json.Unmarshal(raw, dst); err != nil {
		return err
	}
	return checkNames[T](raw)
}

// ReadStrict requires one non-null object with no unknown fields. Files
// and policy requests share this contract.
func ReadStrict[T any](r io.Reader, dst *T) error {
	var raw bytes.Buffer
	dec := json.NewDecoder(io.TeeReader(r, &raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&dst); err != nil {
		return err
	}
	if dst == nil {
		return errors.New("expected a JSON object")
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing content")
	}
	return checkNames[T](raw.Bytes())
}

type field struct {
	name string
	typ  reflect.Type
}

type fields map[string]field

type checker struct {
	raw   []byte
	types map[reflect.Type]fields
}

// encoding/json has already validated the document. Only object names and
// nesting matter here. Decoder.Token would allocate for every scalar,
// including thousands of fields skipped by a usage summary.
func checkNames[T any](raw []byte) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' && raw[0] != '[' {
		return nil
	}
	c := checker{raw[1:], make(map[reflect.Type]fields)}
	return c.walk(reflect.TypeFor[T]())
}

func (c *checker) walk(t reflect.Type) error {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	var child reflect.Type
	if t == reflect.TypeFor[json.RawMessage]() {
		child = t
	} else if t != nil && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) {
		child = t.Elem()
	}
	// A nil destination is an ignored extension. Follow its brackets and
	// strings without allocating field names or applying struct semantics.
	seen := make(map[string]bool)
	for len(c.raw) > 0 {
		ch := c.raw[0]
		c.raw = c.raw[1:]
		switch ch {
		case '{', '[':
			if err := c.walk(child); err != nil {
				return err
			}
		case '}', ']':
			return nil
		case '"':
			raw := c.quoted()
			if t == nil || len(c.raw) == 0 || c.raw[0] != ':' {
				continue
			}
			f := c.field(t, raw)
			if seen[f.name] {
				return errors.New("duplicate JSON field")
			}
			seen[f.name] = true
			child = f.typ
		}
	}
	return nil
}

// Skip quoted values without interpreting their contents. A colon
// following the closing quote identifies an object member name.
func (c *checker) quoted() []byte {
	n := 0
	for c.raw[n] != '"' {
		if c.raw[n] == '\\' {
			n++
		}
		n++
	}
	raw := c.raw[:n]
	c.raw = bytes.TrimLeft(c.raw[n+1:], " \t\r\n")
	return raw
}

// Only struct names have case-insensitive aliases. Map keys such as
// override parameters may legitimately differ in case.
func (c *checker) field(t reflect.Type, raw []byte) field {
	known := c.types[t]
	if t.Kind() == reflect.Struct && known == nil {
		known = make(fields)
		for _, f := range reflect.VisibleFields(t) {
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "-" || !f.IsExported() || f.Anonymous && name == "" {
				continue
			}
			if name == "" {
				name = f.Name
			}
			known[name] = field{name, f.Type}
		}
		c.types[t] = known
	}
	if f, ok := known[string(raw)]; ok {
		return f
	}
	name := string(raw)
	if bytes.IndexByte(raw, '\\') != -1 || !utf8.Valid(raw) {
		// Delegate all escapes, surrogate handling and UTF-8 replacement.
		_ = json.Unmarshal([]byte(`"`+name+`"`), &name)
	}
	for _, f := range known {
		if strings.EqualFold(f.name, name) {
			return f
		}
	}
	switch {
	case t.Kind() == reflect.Map:
		return field{name, t.Elem()}
	case t == reflect.TypeFor[json.RawMessage]():
		return field{name, t}
	default:
		return field{name, nil}
	}
}
