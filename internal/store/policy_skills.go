package store

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/rules"
	"github.com/RainLib/open-review-platform/internal/skillset"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var ErrSkillPolicy = errors.New("invalid or stale skill policy")
var skillName = regexp.MustCompile("^[a-z][a-z0-9_-]{0,63}$")

type SkillCommand struct {
	RuleVersion string            `json:"rule_version"`
	Workspace   bool              `json:"workspace"`
	Targets     []SkillTarget     `json:"targets"`
	Token       string            `json:"token"`
	Samples     []skillset.Sample `json:"samples"`
	Collection  string            `json:"collection"`
	Offset      int               `json:"offset"`
	Node        string            `json:"node"`
	Run         string            `json:"run"`
	NewRule     rules.Rule        `json:"new_rule"`
	Action      string            `json:"action"`
	ID          uuid.UUID         `json:"id"`
	VersionID   uuid.UUID         `json:"version_id"`
	Revision    int               `json:"revision"`
	Name        string            `json:"name"`
	Files       map[string]string `json:"files"`
	Stages      []string          `json:"stages"`
	Source      string            `json:"source"`
	Commit      string            `json:"commit"`
	Stage       string            `json:"stage"`
	Provider    domain.Provider   `json:"provider"`
	API         string            `json:"api_base_url"`
	Repo        string            `json:"repository"`
	Branch      string            `json:"branch"`
	Rule        string            `json:"rule"`
	Pattern     string            `json:"pattern"`
	Required    bool              `json:"required"`
	Reference   string            `json:"reference"`
	Note        string            `json:"note"`
	Paths       []string          `json:"paths"`
	Review      int               `json:"review"`
}

func (in SkillCommand) scope() domain.ReviewConfigScope {
	return domain.ReviewConfigScope{Kind: domain.ReviewConfigRepositoryScope, Provider: in.Provider, APIBaseURL: in.API, Ref: in.Repo}
}

func resolveSkillRefs(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, scope domain.ReviewConfigScope, branch, stage string, subject int) ([]skillset.Ref, error) {
	rows, err := tx.Query(ctx, `SELECT v.id,v.name,v.version,v.digest,b.stage,b.pattern,b.rule_key,b.required,b.reference,b.id,b.repository='',v.samples,coalesce(b.rule_version_id::text,''),coalesce(x.id::text,'')
 FROM policy_skill_bindings b
 LEFT JOIN orca_skill_trials x ON x.tenant_id=b.tenant_id AND x.binding_id=b.id AND x.binding_revision=b.revision AND x.baseline=b.skill_id AND x.state='active'
 JOIN policy_skills v ON v.tenant_id=b.tenant_id AND v.name=b.name AND v.id=CASE WHEN x.id IS NOT NULL AND
  ('x'||left(md5(jsonb_build_array(x.id,$2::text,$3::text,$4::text,$5::text,$7::int)::text),8))::bit(32)::bigint%100<x.percent THEN x.candidate ELSE b.skill_id END
 WHERE b.tenant_id=$1 AND (b.repository='' OR (b.provider=$2 AND b.api_base_url=$3 AND b.repository=$4)) AND (b.branch='' OR b.branch=$5)
 AND b.stage=$6 AND b.active AND v.state='published' ORDER BY v.name,b.repository,b.branch,b.pattern,b.rule_key,b.id`, tenant, scope.Provider, scope.APIBaseURL, scope.Ref, branch, stage, subject)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var refs []skillset.Ref
	for rows.Next() {
		var r skillset.Ref
		var samples []skillset.Sample
		if err := rows.Scan(&r.ID, &r.Name, &r.Version, &r.Digest, &r.Stage, &r.Pattern, &r.Rule, &r.Required, &r.Reference, &r.Binding, &r.Workspace, &samples, &r.RuleVersion, &r.Trial); err != nil {
			return nil, err
		}
		for _, sample := range samples {
			r.Checks = append(r.Checks, sample.Check)
		}
		refs = append(refs, r)
	}
	return refs, rows.Err()
}

func (s *PostgresStore) SkillConsole(ctx context.Context, actor, slug string, in SkillCommand) (any, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	tenant, role, err := authorizedTenantTx(ctx, tx, actor, slug)
	if err != nil {
		return nil, err
	}
	if !canManageRules(role) {
		return nil, ErrForbidden
	}
	switch in.Action {
	case "list", "preview", "import", "score":
	default:
		if err = lockSkillBindings(ctx, tx, tenant); err != nil {
			return nil, err
		}
	}
	if in.Action == "list" {
		return policyOverview(ctx, tx, tenant, actor, in)
	}
	if len(in.Note) > 1500 || strings.ContainsRune(in.Note, 0) || len(in.Branch) > 255 || strings.ContainsAny(in.Branch, "\n\r\x00 *?[") {
		return nil, ErrSkillPolicy
	}
	if in.Action == "score" {
		scores, ok := skillset.Grade(in.Samples)
		return map[string]any{"scores": scores, "passed": ok}, nil
	}
	if in.Action == "bind" && in.Workspace {
		in.Provider = ""
		in.API = ""
		in.Repo = ""
	}
	if in.Action == "import" || in.Action == "preview" || in.Action == "bind" && !in.Workspace {
		scope, ok := in.scope().Normalize()
		if !ok || !scope.QualifiedRepository() || scope != in.scope() {
			return nil, ErrSkillPolicy
		}
		if err := ensureRepositoryReviewConfigScope(ctx, tx, tenant, scope); err != nil {
			return nil, err
		}
	}
	if in.Action == "import" {
		return readSkillMirror(ctx, tenant, in)
	}
	if in.Action == "preview" {
		if in.Branch == "" || len(in.Paths) > 250 || in.Review < 0 {
			return nil, ErrSkillPolicy
		}
		if in.Stage != "" && in.Stage != "review" {
			if !slices.Contains([]string{"plan", "develop", "verify", "repair"}, in.Stage) {
				return nil, ErrSkillPolicy
			}
			refs, e := stageSkillRefs(ctx, tx, tenant, in.scope(), in.Branch, in.Stage, in.Review)
			if e != nil {
				return nil, e
			}
			return materialPreview(ctx, tx, tenant, []rules.Group{{Status: "selected", Skills: refs, Paths: []string{}, Keys: []string{}}})
		}
		if len(in.Paths) == 0 {
			return nil, ErrSkillPolicy
		}
		id, err := resolveRuleSnapshotWithCanary(ctx, tx, tenant, in.scope(), in.Branch, nil, in.Review, nil)
		if err != nil {
			return nil, err
		}
		var snap rules.Snapshot
		if err := tx.QueryRow(ctx, `SELECT canonical_payload FROM rule_snapshots WHERE id=$1 AND tenant_id=$2`, id, tenant).Scan(&snap); err != nil {
			return nil, err
		}
		groups, err := snap.Resolve(in.Paths)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrSkillPolicy, err)
		}
		return materialPreview(ctx, tx, tenant, groups) // rollback the temporary resolution
	}
	// Serialize version numbering, rollback decisions and binding changes per tenant.
	if _, err = tx.Exec(ctx, "SELECT id FROM tenants WHERE id=$1 FOR UPDATE", tenant); err != nil {
		return nil, err
	}
	var id uuid.UUID
	switch in.Action {
	case "batchPreview", "batch":
		return batchSkills(ctx, tx, tenant, actor, in)
	case "retry":
		if role != "owner" && role != "admin" {
			return nil, ErrForbidden
		}
		id, err = retrySkillTx(ctx, tx, tenant, actor, slug, in)
	case "appendRule":
		var set uuid.UUID
		var v int
		var prior []rules.Rule
		err = tx.QueryRow(ctx, `SELECT rs.id,v.version,v.rules FROM rule_versions v JOIN rule_sets rs ON rs.id=v.rule_set_id WHERE rs.tenant_id=$1 AND v.id=$2 AND v.state='published' AND v.version=(SELECT max(version) FROM rule_versions WHERE rule_set_id=rs.id) FOR UPDATE OF rs`, tenant, in.ID).Scan(&set, &v, &prior)
		if err == nil {
			if len(prior) >= 100 || in.NewRule.Disabled {
				return nil, ErrSkillPolicy
			}
			next := append(prior, in.NewRule)
			c, e := rules.Compile([]rules.Source{{VersionID: "draft", Rules: next}})
			if e != nil {
				return nil, ErrSkillPolicy
			}
			if _, e = rules.OCRRuleFileForSnapshot(c.Snapshot); e != nil {
				return nil, ErrSkillPolicy
			}
			err = tx.QueryRow(ctx, `INSERT INTO rule_versions(rule_set_id,version,state,rules,content_sha256,created_by) VALUES($1,$2,'draft',$3,$4,$5) RETURNING id`, set, v+1, next, c.SHA256, actor).Scan(&id)
			if err == nil {
				_, err = tx.Exec(ctx, `INSERT INTO audit_events(tenant_id,actor_subject,action,target,metadata) VALUES($1,$2,'rule_version.created',$3,jsonb_build_object('rule_version_id',$4::text))`, tenant, actor, set.String(), id.String())
			}
		}
	case "draft", "submit":
		if in.Samples == nil {
			in.Samples = []skillset.Sample{}
		}
		if _, ok := skillset.Grade(in.Samples); !ok {
			return nil, ErrSkillPolicy
		}
		if !skillName.MatchString(in.Name) || len(in.Stages) == 0 || len(in.Stages) > 5 {
			return nil, ErrSkillPolicy
		}
		for _, st := range in.Stages {
			if !slices.Contains([]string{"plan", "develop", "verify", "review", "repair"}, st) {
				return nil, ErrSkillPolicy
			}
		}
		origin := ""
		if in.Commit != "" || in.Source != "" {
			scope, ok := in.scope().Normalize()
			if !ok || scope != in.scope() || !scope.QualifiedRepository() {
				return nil, ErrSkillPolicy
			}
			if err := ensureRepositoryReviewConfigScope(ctx, tx, tenant, scope); err != nil {
				return nil, err
			}
			got, e := readSkillMirror(ctx, tenant, in)
			if e != nil {
				return nil, e
			}
			if skillset.Digest(in.Files) != skillset.Digest(got.Files) {
				return nil, ErrConflict
			}
			origin = fmt.Sprintf("%s/%s@%s:%s", in.API, in.Repo, in.Commit, in.Source)
		}
		if !skillset.ValidFiles(in.Files) {
			return nil, ErrSkillPolicy
		}
		state := "draft"
		if in.Action == "submit" {
			state = "pending"
		}
		digest := skillset.Digest(in.Files)
		if in.ID == uuid.Nil {
			err = tx.QueryRow(ctx, `INSERT INTO policy_skills(tenant_id,name,version,state,files,digest,origin,stages,author,samples)
 SELECT $1,$2,coalesce(max(version),0)+1,$3,$4,$5,$6,$7,$8,$9 FROM policy_skills WHERE tenant_id=$1 AND name=$2 RETURNING id`, tenant, in.Name, state, in.Files, digest, origin, in.Stages, actor, in.Samples).Scan(&id)
		} else {
			err = tx.QueryRow(ctx, `UPDATE policy_skills SET state=$1,files=$2,digest=$3,stages=$4,origin=$5,samples=$10 WHERE tenant_id=$6 AND id=$7 AND name=$8 AND state='draft' AND author=$9 AND origin='' RETURNING id`, state, in.Files, digest, in.Stages, origin, tenant, in.ID, in.Name, actor, in.Samples).Scan(&id)
		}
	case "approve", "reject":
		if strings.TrimSpace(in.Note) == "" {
			return nil, ErrSkillPolicy
		}
		state := "published"
		if in.Action == "reject" {
			state = "rejected"
		}
		err = tx.QueryRow(ctx, `UPDATE policy_skills SET reviewer=$1,note=$2,state=$3 WHERE tenant_id=$4 AND id=$5 AND state='pending' AND author<>$1 RETURNING id`, actor, in.Note, state, tenant, in.ID).Scan(&id)
	case "bind":
		id, err = bindSkill(ctx, tx, tenant, actor, in)
	case "disable":
		err = tx.QueryRow(ctx, `UPDATE policy_skill_bindings SET active=false,revision=revision+1,updated_at=now(),actor=$1 WHERE tenant_id=$2 AND id=$3 AND active AND revision=$4 RETURNING id`, actor, tenant, in.ID, in.Revision).Scan(&id)
	case "rollback":
		if strings.TrimSpace(in.Note) == "" {
			return nil, ErrSkillPolicy
		}
		err = tx.QueryRow(ctx, `INSERT INTO policy_skill_rollbacks(tenant_id,binding_id,revision,target,reason,author)
 SELECT b.tenant_id,b.id,b.revision,t.id,$1,$2 FROM policy_skill_bindings b JOIN policy_skills v ON v.id=b.skill_id
 JOIN policy_skills t ON t.tenant_id=b.tenant_id AND t.name=b.name AND t.id=$3
 WHERE b.tenant_id=$4 AND b.id=$5 AND b.active AND b.revision=$6 AND t.state='published' AND t.version<v.version
 AND b.stage=ANY(t.stages) AND (b.reference='' OR t.files ? b.reference) RETURNING id`, in.Note, actor, in.VersionID, tenant, in.ID, in.Revision).Scan(&id)
	case "acceptRollback", "rejectRollback":
		if strings.TrimSpace(in.Note) == "" {
			return nil, ErrSkillPolicy
		}
		state := "rejected"
		if in.Action == "acceptRollback" {
			state = "approved"
		}
		var bid, target uuid.UUID
		var rev int
		err = tx.QueryRow(ctx, `UPDATE policy_skill_rollbacks SET state=$1,reviewer=$2,note=$3 WHERE tenant_id=$4 AND id=$5 AND author<>$2 AND state='pending' RETURNING id,binding_id,target,revision`, state, actor, in.Note, tenant, in.ID).Scan(&id, &bid, &target, &rev)
		if err == nil && state == "approved" {
			var b SkillCommand
			err = tx.QueryRow(ctx, `SELECT provider,api_base_url,repository,branch,stage,pattern,rule_key,required,reference,coalesce(rule_version_id::text,'') FROM policy_skill_bindings WHERE id=$1 AND tenant_id=$2 AND active AND revision=$3`, bid, tenant, rev).Scan(&b.Provider, &b.API, &b.Repo, &b.Branch, &b.Stage, &b.Pattern, &b.Rule, &b.Required, &b.Reference, &b.RuleVersion)
			if err == nil {
				b.VersionID = target
				b.ID = bid
				b.Revision = rev
				b.Action = in.Action
				if b.Repo != "" {
					err = ensureRepositoryReviewConfigScope(ctx, tx, tenant, b.scope())
				}
				if err == nil {
					_, err = bindSkill(ctx, tx, tenant, actor, b)
				}
			}
		}
	default:
		return nil, ErrSkillPolicy
	}
	if errors.Is(err, pgx.ErrNoRows) || isUniqueViolation(err) {
		return nil, ErrConflict
	}
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO policy_skill_events(tenant_id,actor,action,object_id,detail) VALUES($1,$2,$3,$4,$5)`, tenant, actor, in.Action, id, map[string]any{"version_id": in.VersionID, "revision": in.Revision, "note": in.Note, "name": in.Name, "stage": in.Stage, "repository": in.Repo})
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": id}, tx.Commit(ctx)
}

func lockSkillBindings(ctx context.Context, tx pgx.Tx, tenant uuid.UUID) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,149))`, tenant.String())
	return err
}

func bindSkill(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, actor string, in SkillCommand) (uuid.UUID, error) {
	if (in.Stage != "review" && (in.Pattern != "" || in.Rule != "")) || len(in.Pattern) > 255 || len(in.Rule) > 140 || in.Reference == "SKILL.md" {
		return uuid.Nil, ErrSkillPolicy
	}
	if _, err := path.Match(in.Pattern, "file"); err != nil {
		return uuid.Nil, ErrSkillPolicy
	}
	if in.RuleVersion != "" {
		if in.Stage != "review" {
			return uuid.Nil, ErrSkillPolicy
		}
		version, err := uuid.Parse(in.RuleVersion)
		if err != nil || version.String() != in.RuleVersion {
			return uuid.Nil, ErrSkillPolicy
		}
		var ok bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM rule_versions v JOIN rule_sets r ON r.id=v.rule_set_id WHERE r.tenant_id=$1 AND v.id=$2 AND v.state='published' AND ($3='' OR EXISTS(SELECT FROM jsonb_array_elements(v.rules) item WHERE item->>'key'=$3)))`, tenant, version, in.Rule).Scan(&ok)
		if err != nil {
			return uuid.Nil, err
		}
		if !ok {
			return uuid.Nil, ErrSkillPolicy
		}
	}
	var name string
	var version int
	err := tx.QueryRow(ctx, `SELECT name,version FROM policy_skills WHERE id=$1 AND tenant_id=$2 AND state='published' AND $3=ANY(stages) AND ($4='' OR files ? $4)`, in.VersionID, tenant, in.Stage, in.Reference).Scan(&name, &version)
	if err != nil {
		return uuid.Nil, err
	}
	var conflict bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM policy_skill_bindings b JOIN policy_skills v ON v.id=b.skill_id
 WHERE b.tenant_id=$1 AND (repository='' OR $4='' OR (provider=$2 AND api_base_url=$3 AND repository=$4)) AND (branch=$5 OR branch='' OR $5='')
 AND b.name=$6 AND stage=$7 AND (EXISTS(SELECT FROM orca_skill_trials x WHERE x.tenant_id=$1 AND x.binding_id=b.id AND x.state='active') OR (b.id<>$8 AND b.active AND (b.skill_id<>$9 OR reference<>$10)) OR (b.id=$8 AND v.version>$11 AND NOT $12)))`, tenant, in.Provider, in.API, in.Repo, in.Branch, name, in.Stage, in.ID, in.VersionID, in.Reference, version, in.Action == "acceptRollback").Scan(&conflict)
	if err != nil {
		return uuid.Nil, err
	}
	if conflict {
		return uuid.Nil, ErrConflict
	}
	var id uuid.UUID
	err = tx.QueryRow(ctx, `INSERT INTO policy_skill_bindings(tenant_id,provider,api_base_url,repository,branch,name,skill_id,stage,rule_key,pattern,reference,required,actor,rule_version_id)
 SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,nullif($16,'')::uuid WHERE $14::uuid='00000000-0000-0000-0000-000000000000'
 OR EXISTS(SELECT 1 FROM policy_skill_bindings WHERE tenant_id=$1 AND id=$14 AND revision=$15 AND name=$6 AND provider=$2 AND api_base_url=$3 AND repository=$4 AND branch=$5 AND stage=$8 AND rule_key=$9 AND pattern=$10)
 ON CONFLICT(tenant_id,provider,api_base_url,repository,branch,name,stage,rule_key,pattern)
 DO UPDATE SET rule_version_id=excluded.rule_version_id,skill_id=excluded.skill_id,reference=excluded.reference,required=excluded.required,actor=excluded.actor,active=true,updated_at=now(),revision=policy_skill_bindings.revision+1
 WHERE policy_skill_bindings.id=$14 AND policy_skill_bindings.revision=$15 RETURNING id`, tenant, in.Provider, in.API, in.Repo, in.Branch, name, in.VersionID, in.Stage, in.Rule, in.Pattern, in.Reference, in.Required, actor, in.ID, in.Revision, in.RuleVersion).Scan(&id)
	return id, err
}
