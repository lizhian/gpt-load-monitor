package fastmode

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestIsFastModeModelAndExtract(t *testing.T) {
	positives := []string{
		"GPT-6-ASTRA-mini",
		"astra",
		"gpt-6.2-sol",
		"gpt-6.1-sol",
		"gpt-6.1-terra",
		"gpt-6-luna",
		"GPT-6-LUNA",
		"luna",
		"gpt_6_terra_max",
	}
	for _, name := range positives {
		if !isTarget(name) {
			t.Errorf("isTarget(%q) = false, want true", name)
		}
	}

	negatives := []string{
		"astral",
		"solution-v1",
		"console",
		"terracotta",
		"gpt-6-lunar",
		"gpt-5.4",
		"claude-sonnet-4",
		"",
		"   ",
	}
	for _, name := range negatives {
		if isTarget(name) {
			t.Errorf("isTarget(%q) = true, want false", name)
		}
	}

	got := targetModels([]string{
		"gpt-5.4",
		" gpt-6.2-sol ",
		"gpt-6-luna",
		"gpt-6.2-sol",
		"solution-v1",
		"gpt-6.1-terra",
	})
	want := []string{"gpt-6-luna", "gpt-6.1-terra", "gpt-6.2-sol"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("targetModels = %v, want %v", got, want)
	}
}

func TestApplyAndInspectGroupFastMode(t *testing.T) {
	models := []string{"gpt-6-luna", "gpt-6.1-terra", "gpt-6.2-sol"}

	t.Run("enable_preserves_other_overrides_and_rules_and_is_idempotent", func(t *testing.T) {
		overrides := map[string]json.RawMessage{
			"concurrency_limit": json.RawMessage(`100`),
			"affinity_enabled":  json.RawMessage(`true`),
			"header_rules":      json.RawMessage(`{"set":{"X-Custom":"1"},"remove":[]}`),
			"parameter_overrides": json.RawMessage(`[
				{"match":{"model":"gpt-5.4"},"set":{"service_tier":"flex"}},
				{"match":{"protocol":"openai","model":"gpt-6.2-sol"},"set":{"service_tier":"flex"}},
				{"match":{"model":"gpt-6.2-sol"},"set":{"max_output_tokens":4096,"reasoning":{"effort":"high"}},"remove":["/service_tier","/metadata"]},
				{"match":{"model":"gpt-6.1-terra"},"set":{"service_tier":"priority","temperature":0.5}}
			]`),
		}

		next, changed, err := Apply(overrides, models, true)
		if err != nil {
			t.Fatalf("Apply enable error: %v", err)
		}
		if !changed {
			t.Fatal("expected changed = true on first enable")
		}
		if string(next["concurrency_limit"]) != "100" {
			t.Errorf("concurrency_limit = %s, want exact raw 100", next["concurrency_limit"])
		}
		if string(next["header_rules"]) != string(overrides["header_rules"]) {
			t.Errorf("header_rules mutated: got %s", next["header_rules"])
		}

		state, err := Inspect(next, models)
		if err != nil {
			t.Fatalf("Inspect error: %v", err)
		}
		if state != On {
			t.Errorf("state = %q, want %q", state, On)
		}

		var rules []map[string]json.RawMessage
		if err := json.Unmarshal(next["parameter_overrides"], &rules); err != nil {
			t.Fatalf("unmarshal updated rules: %v", err)
		}
		if len(rules) != 5 {
			t.Fatalf("rules count = %d, want 5", len(rules))
		}
		// Rule 0 (unrelated model) and Rule 1 (protocol-specific) must stay intact.
		if !strings.Contains(string(rules[0]["set"]), `"flex"`) {
			t.Errorf("unrelated rule mutated: %s", rules[0]["set"])
		}
		if !strings.Contains(string(rules[1]["match"]), `"openai"`) || !strings.Contains(string(rules[1]["set"]), `"flex"`) {
			t.Errorf("protocol-specific rule mutated: %+v", rules[1])
		}
		// Rule 2 should preserve max_output_tokens as integer 4096, keep reasoning, set service_tier=priority, and keep /metadata only in remove.
		if !strings.Contains(string(rules[2]["set"]), `"max_output_tokens":4096`) || !strings.Contains(string(rules[2]["set"]), `"service_tier":"priority"`) {
			t.Errorf("updated rule 2 set unexpected: %s", rules[2]["set"])
		}
		if string(rules[2]["remove"]) != `["/metadata"]` {
			t.Errorf("updated rule 2 remove = %s, want [\"/metadata\"]", rules[2]["remove"])
		}

		// Re-applying enable must be idempotent.
		_, changedAgain, err := Apply(next, models, true)
		if err != nil {
			t.Fatalf("second enable error: %v", err)
		}
		if changedAgain {
			t.Fatal("expected changed = false on second enable")
		}
	})

	t.Run("disable_strips_client_tier_and_preserves_other_parameters", func(t *testing.T) {
		overrides := map[string]json.RawMessage{
			"concurrency_limit": json.RawMessage(`64`),
			"parameter_overrides": json.RawMessage(`[
				{"match":{"model":"gpt-5.4"},"set":{"service_tier":"priority"}},
				{"match":{"protocol":"openai","model":"gpt-6.2-sol"},"set":{"service_tier":"priority"}},
				{"match":{"model":"gpt-6.2-sol"},"set":{"service_tier":"priority","reasoning":{"effort":"high"}}},
				{"match":{"model":"gpt-6.1-terra"},"set":{"service_tier":"priority"},"remove":["/metadata"]},
				{"match":{"model":"gpt-6-luna"},"set":{"service_tier":"priority"}}
			]`),
		}

		next, changed, err := Apply(overrides, models, false)
		if err != nil {
			t.Fatalf("Apply disable error: %v", err)
		}
		if !changed {
			t.Fatal("expected changed = true on disable")
		}

		state, err := Inspect(next, models)
		if err != nil {
			t.Fatalf("Inspect error: %v", err)
		}
		if state != Off {
			t.Errorf("state = %q, want %q", state, Off)
		}

		var rules []map[string]json.RawMessage
		if err := json.Unmarshal(next["parameter_overrides"], &rules); err != nil {
			t.Fatalf("unmarshal disabled rules: %v", err)
		}
		if len(rules) != 5 {
			t.Fatalf("rules count = %d, want 5", len(rules))
		}
		if !strings.Contains(string(rules[0]["set"]), `"priority"`) || !strings.Contains(string(rules[1]["set"]), `"priority"`) {
			t.Errorf("unrelated or protocol-specific rules modified: %+v", rules[:2])
		}
		if strings.Contains(string(rules[2]["set"]), "service_tier") || !strings.Contains(string(rules[2]["set"]), `"reasoning"`) {
			t.Errorf("gpt-6.2-sol rule should keep reasoning only: %s", rules[2]["set"])
		}
		if _, hasSet := rules[3]["set"]; hasSet || string(rules[3]["remove"]) != `["/metadata","/service_tier"]` {
			t.Errorf("gpt-6.1-terra rule should drop empty set and keep remove: %+v", rules[3])
		}

		// Idempotent on second disable.
		_, changedAgain, err := Apply(next, models, false)
		if err != nil {
			t.Fatalf("second disable error: %v", err)
		}
		if changedAgain {
			t.Fatal("expected changed = false on second disable")
		}

		if string(next["concurrency_limit"]) != "64" {
			t.Fatal("concurrency_limit lost")
		}
		for _, idx := range []int{2, 4} {
			if string(rules[idx]["remove"]) != `["/service_tier"]` {
				t.Errorf("missing tier removal in %s", rules[idx])
			}
		}
	})

	t.Run("disable_after_wildcard_preserves_other_parameters", func(t *testing.T) {
		target := []string{"gpt-6-astra"}
		overrides := map[string]json.RawMessage{
			"parameter_overrides": json.RawMessage(`[
				{"match":{"model":"gpt-6-astra"},"set":{"service_tier":"priority","temperature":0.5}},
				{"match":{"model":"gpt-6-*"},"set":{"service_tier":"priority"}}
			]`),
		}
		off, _, err := Apply(overrides, target, false)
		if err != nil {
			t.Fatal(err)
		}
		state, err := Inspect(off, target)
		if err != nil || state != Off {
			t.Fatalf("wildcard overrode disable: %s, %v", off, err)
		}
		rules := string(off["parameter_overrides"])
		if !strings.Contains(rules, `"temperature":0.5`) || strings.Count(rules, `"priority"`) != 1 {
			t.Fatalf("unexpected overrides: %s", rules)
		}
	})

	t.Run("disable_without_existing_rule_and_reenable", func(t *testing.T) {
		target := []string{"gpt-6-astra"}
		off, changed, err := Apply(nil, target, false)
		if err != nil || !changed || string(off["parameter_overrides"]) != `[{"match":{"model":"gpt-6-astra"},"remove":["/service_tier"]}]` {
			t.Fatalf("disable: %s, %v", off, err)
		}
		on, changed, err := Apply(off, target, true)
		if err != nil || !changed || string(on["parameter_overrides"]) != `[{"match":{"model":"gpt-6-astra"},"set":{"service_tier":"priority"}}]` {
			t.Fatalf("enable: %s, %v", on, err)
		}
	})

	t.Run("inspect_states_and_rule_precedence", func(t *testing.T) {
		partial := map[string]json.RawMessage{
			"parameter_overrides": json.RawMessage(`[
				{"match":{"model":"gpt-6.1*"},"set":{"service_tier":"priority"}},
				{"match":{"model":"gpt-6.1-terra"},"remove":["/service_tier"]},
				{"match":{"model":"gpt-6.2-sol"},"remove":["/service_tier"],"set":{"service_tier":"priority"}}
			]`),
		}
		// gpt-6-luna -> off; gpt-6.1-terra -> prefix on then removed -> off; gpt-6.2-sol -> remove then set -> on => partial.
		state, err := Inspect(partial, models)
		if err != nil {
			t.Fatalf("Inspect error: %v", err)
		}
		if state != Partial {
			t.Errorf("state = %q, want %q", state, Partial)
		}
	})
}

func TestOverrideMutationPreservesUnownedActions(t *testing.T) {
	overrides := map[string]json.RawMessage{"parameter_overrides": json.RawMessage(`[
		{"match":{"model":"astra"},"set":{"service_tier":"priority","count":9007199254740993,"extra":{"nested":true}},"opaque":true},
		{"match":{"model":"astra"},"remove":["/other","/service_tier","/service_tier"]},
		{"match":{"model":"a*","protocol":"custom"},"set":{"service_tier":"other"}}
	]`)}
	before := string(overrides["parameter_overrides"])
	for _, enable := range []bool{true, false} {
		next, changed, err := Apply(overrides, []string{"astra"}, enable)
		if err != nil || !changed {
			t.Fatalf("enable=%t: changed=%t, err=%v", enable, changed, err)
		}
		for _, want := range []string{`"count":9007199254740993`, `"nested":true`, `"opaque":true`, `"/other"`, `"protocol":"custom"`} {
			if !strings.Contains(string(next["parameter_overrides"]), want) {
				t.Errorf("lost %s", want)
			}
		}
		if string(overrides["parameter_overrides"]) != before {
			t.Fatal("mutated input")
		}
		if _, changed, err := Apply(next, []string{"astra"}, enable); err != nil || changed {
			t.Fatalf("second apply changed: %v, %v", changed, err)
		}
	}
	for _, invalid := range []string{`null`, `{"match":{"model":"astra"},"set":null}`, `{"match":{"model":"astra"},"remove":{}}`} {
		invalidRules := map[string]json.RawMessage{"parameter_overrides": json.RawMessage("[" + invalid + "]")}
		if _, _, err := Apply(invalidRules, []string{"astra"}, true); err == nil {
			t.Errorf("edited invalid rule: %s", invalid)
		}
	}
}

func FuzzIdempotentOverrides(f *testing.F) {
	for _, seed := range []string{
		`[]`, `null`, `[{"match":{"model":"astra"},"set":{"service_tier":"pr\u0069ority"}}]`,
		`[{"match":{"model":"astra"},"set":{"service_tier":"flex"}},{"match":{"model":"a*"},"remove":["/other"]}]`,
		`[{"match":{"model":"astra"},"remove":["/service_tier","/other"]},{"match":{"protocol":"p"},"set":{"n":1e100}}]`,
	} {
		f.Add(seed, true)
		f.Add(seed, false)
	}
	f.Fuzz(func(t *testing.T, raw string, enable bool) {
		models := []string{"astra", "luna"}
		in := map[string]json.RawMessage{"parameter_overrides": json.RawMessage(raw)}
		next, _, err := Apply(in, models, enable)
		if err != nil {
			return
		}
		if string(in["parameter_overrides"]) != raw {
			t.Error("input mutated")
		}
		if _, changed, err := Apply(next, models, enable); err != nil || changed {
			t.Fatalf("second application changed the result %v %v", changed, err)
		}
		state, err := Inspect(next, models)
		if err == nil && (enable && state != On || !enable && state != Off) {
			t.Fatalf("unexpected state %s", state)
		}
	})
}

func TestRejectAmbiguousOverrideMatch(t *testing.T) {
	for _, match := range []string{
		`{"model":"other","MODEL":"luna"}`,
		`{"model":"luna","protocol":"messages","PROTOCOL":""}`,
		`{"model":"luna","proto\u0063ol":"messages","protocol":""}`,
	} {
		rules := `[{"match":` + match + `,"set":{"service_tier":"flex"}}]`
		overrides := map[string]json.RawMessage{"parameter_overrides": json.RawMessage(rules)}
		models := []string{"luna"}
		if _, err := Inspect(overrides, models); err == nil {
			t.Errorf("ambiguous inspection: %s", match)
		}
		if _, changed, err := Apply(overrides, models, true); err == nil || changed || string(overrides["parameter_overrides"]) != rules {
			t.Errorf("ambiguous edit: %s changed=%v err=%v", match, changed, err)
		}
	}
}
