package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/skillset"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type SkillTarget struct {
	Provider domain.Provider `json:"provider"`
	API      string          `json:"api_base_url"`
	Repo     string          `json:"repository"`
}

type skillDiff struct {
	SkillTarget
	Previous int    `json:"previous"`
	Next     int    `json:"next"`
	Revision int    `json:"revision"`
	State    string `json:"state"`
}

// Both calls run the same authorization, conflict and revision checks under
// the tenant lock. Preview is discarded. Apply commits the entire batch only
// after the current differences match the ones the operator saw.
func batchSkills(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, actor string, in SkillCommand) (any, error) {
	if len(in.Targets) == 0 || len(in.Targets) > 50 || in.Workspace || in.ID != uuid.Nil {
		return nil, ErrSkillPolicy
	}
	var name string
	var version int
	if err := tx.QueryRow(ctx, `SELECT name,version FROM policy_skills WHERE tenant_id=$1 AND id=$2 AND state='published'`, tenant, in.VersionID).Scan(&name, &version); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrSkillPolicy
		}
		return nil, err
	}
	seen := map[SkillTarget]bool{}
	diffs := []skillDiff{}
	ok := true
	for _, target := range in.Targets {
		if seen[target] {
			return nil, ErrSkillPolicy
		}
		seen[target] = true
		b := in
		b.Provider, b.API, b.Repo = target.Provider, target.API, target.Repo
		b.ID, b.Revision = uuid.Nil, 0
		scope, valid := b.scope().Normalize()
		if !valid || !scope.QualifiedRepository() || scope != b.scope() {
			return nil, ErrSkillPolicy
		}
		if err := ensureRepositoryReviewConfigScope(ctx, tx, tenant, scope); err != nil {
			return nil, err
		}
		diff := skillDiff{SkillTarget: target, Next: version, State: "create"}
		var active, required bool
		var reference, ruleVersion string
		err := tx.QueryRow(ctx, `SELECT b.id,b.revision,v.version,b.active,b.required,b.reference,coalesce(b.rule_version_id::text,'') FROM policy_skill_bindings b JOIN policy_skills v ON b.skill_id=v.id
   WHERE b.tenant_id=$1 AND b.provider=$2 AND b.api_base_url=$3 AND b.repository=$4 AND b.branch=$5 AND b.name=$6 AND b.stage=$7 AND b.rule_key=$8 AND b.pattern=$9 FOR UPDATE OF b`, tenant, b.Provider, b.API, b.Repo, b.Branch, name, b.Stage, b.Rule, b.Pattern).Scan(&b.ID, &b.Revision, &diff.Previous, &active, &required, &reference, &ruleVersion)
		if err == nil {
			diff.Revision = b.Revision
			diff.State = "update"
			if active && diff.Previous == version && required == b.Required && reference == b.Reference && ruleVersion == b.RuleVersion {
				diff.State = "unchanged"
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if diff.State != "unchanged" {
			id, e := bindSkill(ctx, tx, tenant, actor, b)
			if errors.Is(e, ErrConflict) || errors.Is(e, pgx.ErrNoRows) {
				diff.State = "conflict"
				ok = false
			} else if e != nil {
				return nil, e
			} else if in.Action == "batch" {
				_, e = tx.Exec(ctx, `INSERT INTO policy_skill_events(tenant_id,actor,action,object_id,detail) VALUES($1,$2,'batch',$3,$4)`, tenant, actor, id, diff)
				if e != nil {
					return nil, e
				}
			}
		}
		diffs = append(diffs, diff)
	}
	token := skillset.Digest(map[string]string{"tenant": tenant.String(), "actor": actor, "request": batchHash(in, diffs)})
	if in.Action == "batch" {
		if !ok || token != in.Token {
			return nil, ErrConflict
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
	}
	return map[string]any{"diffs": diffs, "token": token, "passed": ok}, nil
}

func batchHash(in SkillCommand, diffs []skillDiff) string {
	payload, _ := json.Marshal([]any{in.VersionID, in.Stage, in.Branch, in.Pattern, in.Rule, in.RuleVersion, in.Reference, in.Required, diffs})
	return skillset.Digest(map[string]string{"payload": string(payload)})
}
