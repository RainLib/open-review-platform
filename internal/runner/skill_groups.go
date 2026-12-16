package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/risk"
	"github.com/RainLib/open-review-platform/internal/rules"
	"github.com/RainLib/open-review-platform/internal/skillset"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

var errReviewGate = errors.New("required review evidence missing")

type groupStore interface {
	ReviewMaterials(context.Context, uuid.UUID, []skillset.Ref) (skillset.Bundle, []string, error)
	RecordReviewGroups(context.Context, uuid.UUID, []rules.Group) error
}

func (p Processor) reviewGroups(ctx context.Context, job domain.ReviewJob, dir, base string, plan risk.Plan, snap rules.Snapshot) ([]domain.Finding, error) {
	db, ok := p.Store.(groupStore)
	if !ok {
		return nil, fmt.Errorf("grouped review requires a receipt store")
	}
	exec, ok := p.Executor.(RuleAndSelectedPathReviewExecutor)
	if !ok {
		return nil, fmt.Errorf("grouped review requires exact path selection")
	}
	groups, err := snap.Resolve(selectedPaths(plan))
	if err != nil {
		return nil, err
	}
	save := func() error { return db.RecordReviewGroups(ctx, job.ID, groups) }
	if err = save(); err != nil {
		return nil, err
	}
	findings := []domain.Finding{}
	seen := map[string]bool{}
	var blockedGroups error
	for i := range groups {
		g := &groups[i]
		materials, skip, e := db.ReviewMaterials(ctx, job.ID, g.Skills)
		if e != nil {
			g.Status = "blocked"
			g.Reason = "unavailable"
			if err = save(); err != nil {
				return nil, err
			}
			if !errors.Is(e, store.ErrSkillUnavailable) {
				return nil, e
			}
			blockedGroups = errors.Join(blockedGroups, errReviewGate, e)
			continue
		}
		g.Skipped = skip
		canonical, e := json.Marshal(g.Snapshot)
		if e != nil {
			return nil, e
		}
		f, e := CompileExecutionRuleFile(ctx, dir, &domain.RuleSnapshot{CanonicalPayload: canonical})
		if e != nil {
			return nil, e
		}
		if len(f.Rules) == 0 {
			f.Rules = []rules.OCRRule{{Path: "**/*", Rule: "Review the selected files using the system rules.", MergeSystemRule: true}}
		}
		f.Rules[0].Rule += materials.Prompt()
		encoded, e := json.Marshal(f)
		if e != nil {
			return nil, e
		}
		g.Status = "running"
		if err = save(); err != nil {
			return nil, err
		}
		items, e := exec.ReviewWithRuleAndSelectedPaths(ctx, dir, base, job.HeadSHA, encoded, g.Paths)
		if e != nil {
			g.Status = "failed"
			g.Reason = "executor"
			if err = save(); err != nil {
				return nil, err
			}
			return nil, e
		}
		proofs := map[string]bool{}
		for _, item := range items {
			if !slices.Contains(g.Paths, item.Path) {
				continue
			}
			// Evidence-only records let a clean review pass without fabricating
			// a defect. Never count a line from a different file group.
			var body []string
			consumed := false
			for line := range strings.SplitSeq(item.Body, "\n") {
				matched := false
				for _, m := range materials {
					for _, check := range m.Checks {
						label := m.Label(check)
						if !strings.HasPrefix(strings.TrimSpace(line), label+" ") {
							continue
						}
						matched = true
						if item.StartLine > 0 && m.Evidence(line, check) && !proofs[label] {
							proofs[label] = true
							observation := []rune(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), label)))
							if len(observation) > 512 {
								observation = observation[:512]
							}
							g.Proofs = append(g.Proofs, rules.Proof{Observation: string(observation), Label: label, Path: item.Path, Line: item.StartLine})
						}
					}
				}
				if matched {
					consumed = true
				} else {
					body = append(body, line)
				}
			}
			if consumed {
				item.Body = strings.TrimSpace(strings.Join(body, "\n"))
				if item.Body == "" {
					continue
				}
			}
			item.RuleReferences = slices.DeleteFunc(item.RuleReferences, func(ref domain.FindingRuleReference) bool {
				for _, r := range g.Snapshot.Rules {
					if r.Key == ref.RuleKey && r.SourceVersion == ref.SourceVersion {
						return false
					}
				}
				return true
			})
			key, _ := json.Marshal([]any{item.Path, item.StartLine, item.EndLine, item.Body, item.RuleReferences})
			if seen[string(key)] {
				continue
			}
			seen[string(key)] = true
			findings = append(findings, item)
			g.Evidence++
		}
		blocked := false
		for _, m := range materials {
			for _, check := range m.Checks {
				if label := m.Label(check); !proofs[label] {
					g.Missing = append(g.Missing, label)
					blocked = blocked || m.Required
				}
			}
		}
		if blocked {
			g.Status = "blocked"
			if err = save(); err != nil {
				return nil, err
			}
			blockedGroups = errors.Join(blockedGroups, fmt.Errorf("%w: %s", errReviewGate, strings.Join(g.Missing, ", ")))
			continue
		}
		g.Status = "completed"
		if err = save(); err != nil {
			return nil, err
		}
	}
	// Preserve all group receipts but never publish partial coverage.
	if blockedGroups != nil {
		return nil, blockedGroups
	}
	return findings, nil
}
