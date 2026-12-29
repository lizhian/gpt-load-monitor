package fastmode

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"gpt-load-monitor/internal/jsondoc"
)

const (
	tierKey    = "service_tier"
	priority   = "priority"
	removeTier = "/" + tierKey
)

type rule struct {
	raw    json.RawMessage
	fields map[string]json.RawMessage
	match  struct {
		Protocol string `json:"protocol"`
		Model    string `json:"model"`
	}
}

// Only decode the match here. Applying an edit must leave unrelated actions
// untouched, even if a later GPT-Load release gives them a new shape.
func parseRules(raw json.RawMessage) ([]rule, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, err
	}
	rules := make([]rule, len(entries))
	for i, entry := range entries {
		r := &rules[i]
		r.raw = entry
		if err := json.Unmarshal(entry, &r.fields); err != nil || r.fields == nil {
			return nil, errors.New("parameter override rule must be a JSON object")
		}
		if match, ok := r.fields["match"]; ok {
			// The outer rule is a case-sensitive dictionary. At this point
			// model and protocol become struct fields with case aliases.
			if err := jsondoc.Unmarshal(match, &r.match); err != nil {
				return nil, err
			}
		}
	}
	return rules, nil
}

func (r rule) matches(model string) bool {
	pattern := r.match.Model
	if pattern == "" {
		return true
	}
	if prefix, ok := strings.CutSuffix(pattern, "*"); ok && prefix != "" && !strings.Contains(prefix, "*") {
		return strings.HasPrefix(model, prefix)
	}
	return pattern == model
}

type actions struct {
	set    map[string]json.RawMessage
	remove []string
}

func (r rule) actions() (actions, error) {
	var a actions
	if raw, ok := r.fields["set"]; ok {
		if err := json.Unmarshal(raw, &a.set); err != nil || a.set == nil {
			return actions{}, errors.New("set must be a JSON object")
		}
	}
	if raw, ok := r.fields["remove"]; ok {
		if err := json.Unmarshal(raw, &a.remove); err != nil || a.remove == nil {
			return actions{}, errors.New("remove must be a JSON array")
		}
	}
	return a, nil
}

func (a actions) priority() bool {
	var tier string
	return json.Unmarshal(a.set[tierKey], &tier) == nil && tier == priority
}

// Inspect follows GPT-Load's rule order. Within each rule remove runs before
// set, so an explicit service tier takes precedence.
func Inspect(overrides map[string]json.RawMessage, models []string) (string, error) {
	if len(models) == 0 {
		return Off, nil
	}
	rules, err := parseRules(overrides["parameter_overrides"])
	if err != nil {
		return "", err
	}
	enabled := make([]bool, len(models))
	for _, r := range rules {
		a, err := r.actions()
		if err != nil {
			return "", err
		}
		_, setsTier := a.set[tierKey]
		if r.match.Protocol != "" || (!setsTier && !slices.Contains(a.remove, removeTier)) {
			continue
		}
		on := a.priority()
		for i, model := range models {
			if r.matches(model) {
				enabled[i] = on
			}
		}
	}
	if !slices.Contains(enabled, true) {
		return Off, nil
	}
	if !slices.Contains(enabled, false) {
		return On, nil
	}
	return Partial, nil
}

// edit changes only the owned tier actions. Earlier exact matches lose both
// actions, and a rule with only its match left can be deleted.
func (r rule) edit(last, enable bool) (json.RawMessage, bool, error) {
	a, err := r.actions()
	if err != nil {
		return nil, false, err
	}
	wantSet, wantRemove := last && enable, last && !enable
	_, setsTier := a.set[tierKey]
	if setsTier == wantSet && (!wantSet || a.priority()) && slices.Contains(a.remove, removeTier) == wantRemove {
		return r.raw, false, nil
	}
	delete(a.set, tierKey)
	if wantSet {
		if a.set == nil {
			a.set = make(map[string]json.RawMessage)
		}
		a.set[tierKey] = json.RawMessage(`"` + priority + `"`)
	}
	a.remove = slices.DeleteFunc(a.remove, func(ptr string) bool { return ptr == removeTier })
	if wantRemove {
		a.remove = append(a.remove, removeTier)
	}
	delete(r.fields, "set")
	delete(r.fields, "remove")
	if len(a.set) > 0 {
		r.fields["set"], err = json.Marshal(a.set)
		if err != nil {
			return nil, false, err
		}
	}
	if len(a.remove) > 0 {
		r.fields["remove"], err = json.Marshal(a.remove)
		if err != nil {
			return nil, false, err
		}
	}
	if len(r.fields) == 1 {
		return nil, true, nil
	}
	raw, err := json.Marshal(r.fields)
	return raw, true, err
}

// Apply preserves wildcard and protocol rules. If one follows the last
// exact match, append a final model-specific rule after it.
func Apply(overrides map[string]json.RawMessage, models []string, enable bool) (map[string]json.RawMessage, bool, error) {
	rules, err := parseRules(overrides["parameter_overrides"])
	if err != nil {
		return nil, false, err
	}
	last := make(map[string]int, len(models))
	for _, model := range models {
		last[model] = -1
		for i, r := range rules {
			if r.matches(model) {
				last[model] = i
			}
		}
	}
	next := make([]json.RawMessage, 0, len(rules))
	changed := false
	for i, r := range rules {
		idx, target := last[r.match.Model]
		if !target || r.match.Protocol != "" {
			next = append(next, r.raw)
			continue
		}
		raw, edited, err := r.edit(i == idx, enable)
		if err != nil {
			return nil, false, err
		}
		if i == idx {
			delete(last, r.match.Model)
		}
		if raw != nil {
			next = append(next, raw)
		}
		changed = changed || edited
	}
	for _, model := range models {
		if _, missing := last[model]; !missing {
			continue
		}
		match, err := json.Marshal(map[string]string{"model": model})
		if err != nil {
			return nil, false, err
		}
		r := rule{fields: map[string]json.RawMessage{"match": match}}
		raw, _, err := r.edit(true, enable)
		if err != nil {
			return nil, false, err
		}
		next = append(next, raw)
		delete(last, model)
		changed = true
	}
	if !changed {
		return overrides, false, nil
	}

	result := maps.Clone(overrides)
	if result == nil {
		result = make(map[string]json.RawMessage)
	}
	result["parameter_overrides"], err = json.Marshal(next)
	if err != nil {
		return nil, false, err
	}
	return result, true, nil
}
