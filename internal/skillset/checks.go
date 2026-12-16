package skillset

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Samples stay in the console. A frozen job receives only the key and
// required literal, never the expected answer or counterexample.
type Check struct {
	Key      string `json:"key"`
	Contains string `json:"contains"`
}
type Sample struct {
	Check
	Positive string `json:"positive"`
	Negative string `json:"negative"`
}
type Score struct {
	Key      string `json:"key"`
	Positive bool   `json:"positive"`
	Negative bool   `json:"negative"`
}

var checkKey = regexp.MustCompile("^[a-z][a-z0-9_.-]{0,47}$")

func Grade(samples []Sample) ([]Score, bool) {
	scores := []Score{}
	if len(samples) > 12 {
		return scores, false
	}
	passed := true
	seen := map[string]bool{}
	for _, s := range samples {
		valid := checkKey.MatchString(s.Key) && !seen[s.Key] && strings.TrimSpace(s.Contains) == s.Contains && s.Contains != "" && len(s.Contains) <= 128 && !strings.ContainsAny(s.Contains+s.Positive+s.Negative, "\r\n\x00") && len(s.Positive) <= 1024 && len(s.Negative) <= 1024
		seen[s.Key] = true
		row := Score{s.Key, valid && s.Matches(s.Positive), valid && strings.TrimSpace(s.Negative) != "" && !s.Matches(s.Negative)}
		scores = append(scores, row)
		passed = passed && row.Positive && row.Negative
	}
	return scores, passed
}
func (c Check) Matches(text string) bool {
	return strings.Contains(text, c.Contains) && strings.TrimSpace(text) != c.Contains && len(strings.TrimSpace(text)) >= 3
}
func (r Ref) Label(c Check) string { return fmt.Sprintf("[skill:%s:%s]", r.Name, c.Key) }

// Evidence lines are scoped by skill and check. An ordinary finding is not
// an acknowledgment. At least one nonempty, matching line is required.
func (r Ref) Evidence(text string, c Check) bool {
	for line := range strings.SplitSeq(text, "\n") {
		if body, ok := strings.CutPrefix(strings.TrimSpace(line), r.Label(c)+" "); ok && c.Matches(body) {
			return true
		}
	}
	return false
}
func Missing(refs []Ref, stage, text string) []string {
	missing := []string{}
	for _, r := range refs {
		if !r.Required || r.Stage != stage {
			continue
		}
		for _, c := range r.Checks {
			if !r.Evidence(text, c) {
				missing = append(missing, r.Label(c))
			}
		}
	}
	return missing
}

// Delivery checks supplement, but never replace, the approved plan criteria.
func DeliveryCriteria(refs []Ref, criteria []string) ([]string, bool) {
	out := slices.Clone(criteria)
	gated := false
	for _, r := range refs {
		if !r.Required || (r.Stage != "develop" && r.Stage != "repair") {
			continue
		}
		for _, c := range r.Checks {
			gated = true
			item := r.Label(c) + " " + c.Contains
			if !slices.Contains(out, item) {
				out = append(out, item)
			}
		}
	}
	return out, gated
}
func (b Bundle) Refs() []Ref {
	refs := make([]Ref, 0, len(b))
	for _, m := range b {
		refs = append(refs, m.Ref)
	}
	return refs
}
