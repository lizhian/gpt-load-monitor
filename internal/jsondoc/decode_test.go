package jsondoc_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"gpt-load-monitor/internal/jsondoc"
)

func TestFieldIdentityFollowsDestination(t *testing.T) {
	type details struct {
		State string `json:"state,omitempty"`
	}
	type data struct {
		details
		ID        int
		Items     []*details                 `json:"items"`
		Overrides map[string]json.RawMessage `json:"overrides"`
	}
	for _, raw := range []string{
		`{"state":"ready","STATE":"disabled"}`,
		`{"ID":1,"id":2}`,
		`{"items":[null,{"\u017Ftate":"ready","state":"disabled"}]}`,
		`{"items":[{"state":"ready","st\u0061te":"disabled"}]}`,
		`{"overrides":{"name":[{"field":0,"field":1}]}}`,
		`{"overrides":{"name":"a","name":"b"}}`,
	} {
		if err := jsondoc.Unmarshal([]byte(raw), new(data)); err == nil || strings.Contains(err.Error(), "ready") {
			t.Errorf("ambiguous input accepted or echoed: %s: %v", raw, err)
		}
	}
	const valid = `{"id":1,"items":[{"state":"x"},{"State":"y"}],"overrides":{"A":1,"a":2,"extra":{"Z":true,"z":false}}}`
	var got data
	if err := jsondoc.ReadStrict(strings.NewReader(valid), &got); err != nil || got.ID != 1 || got.Items[1].State != "y" || string(got.Overrides["A"]) != "1" || string(got.Overrides["a"]) != "2" {
		t.Fatalf("valid input: %+v, %v", got, err)
	}
	if err := jsondoc.ReadStrict(strings.NewReader(`{"unknown":{}}`), new(data)); err == nil {
		t.Fatal("unknown policy field was accepted")
	}
}

// Token is the reference for exact JSON names. It interprets every value,
// independent of the production walk over validated object names.
func distinct(d *json.Decoder) bool {
	t, err := d.Token()
	if err != nil {
		return false
	}
	if t != json.Delim('{') && t != json.Delim('[') {
		return true
	}
	seen := map[string]bool{}
	for d.More() {
		if t == json.Delim('{') {
			k, err := d.Token()
			if err != nil || seen[k.(string)] {
				return false
			}
			seen[k.(string)] = true
		}
		if !distinct(d) {
			return false
		}
	}
	_, err = d.Token()
	return err == nil
}

func FuzzObjectNames(f *testing.F) {
	for _, raw := range []string{
		`{"a":1,"A":2}`, `{"":1,"":0}`, `{"x":42,"\u0078":"y"}`,
		`[{"a":{"key":["}","]","\": { \\",2]}},{"a":true}]`,
		`{"\uD83D\uDE00":null,"😀":false}`, `{"\ud800":1,"�":2}`,
		"{ \"x\" : 1e9999 , \"y\"\r\n\t: { \"\\\"\" : false } }",
		"{\"\xff\":1,\"\xfe\":2}", `{"not-closed`, `null`,
	} {
		f.Add([]byte(raw))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		want := json.Valid(raw) && distinct(d)
		err := jsondoc.Unmarshal(raw, new(json.RawMessage))
		if (err == nil) != want {
			t.Errorf("accepted=%t, want %t, error=%v", err == nil, want, err)
		}
	})
}
