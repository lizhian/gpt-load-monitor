package fastmode

import (
	"cmp"
	"slices"
	"strings"

	"gpt-load-monitor/internal/subscription"
)

type Target struct {
	GroupID int64
	Models  []string
}

func ModelFamilies() []string {
	return []string{"luna", "terra", "sol", "astra"}
}

func isTarget(name string) bool {
	parts := strings.FieldsFunc(strings.ToLower(strings.TrimSpace(name)), func(r rune) bool {
		return !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9')
	})
	for _, part := range parts {
		if slices.Contains(ModelFamilies(), part) {
			return true
		}
	}
	return false
}

func targetModels(names []string) []string {
	if len(names) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(names))
	var matched []string
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" || !isTarget(name) || seen[name] {
			continue
		}
		seen[name] = true
		matched = append(matched, name)
	}
	slices.Sort(matched)
	return matched
}

func Targets(groups []subscription.Group) []Target {
	var targets []Target
	for _, g := range groups {
		if !g.Enabled || !g.IsSubscription() {
			continue
		}
		if models := targetModels(g.ModelNames); len(models) > 0 {
			targets = append(targets, Target{
				GroupID: g.ID,
				Models:  models,
			})
		}
	}
	slices.SortFunc(targets, func(a, b Target) int {
		return cmp.Compare(a.GroupID, b.GroupID)
	})
	return targets
}
