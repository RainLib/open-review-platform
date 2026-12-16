package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/RainLib/open-review-platform/internal/skillset"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

type mirrorResult struct {
	Files   map[string]string `json:"files"`
	Skipped []string          `json:"skipped"`
}

// Admin-provisioned, full local Git mirrors. Browser requests cannot supply
// filesystem locations or remotes. Offline workers never fetch missing blobs.
func readSkillMirror(ctx context.Context, tenant uuid.UUID, in SkillCommand) (mirrorResult, error) {
	out := mirrorResult{Files: map[string]string{}, Skipped: []string{}}
	root := os.Getenv("OPEN_REVIEW_SKILL_MIRRORS")
	if !filepath.IsAbs(root) || !regexp.MustCompile("^[a-f0-9]{40}$").MatchString(in.Commit) || !skillName.MatchString(in.Source) {
		return out, ErrSkillPolicy
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	repo := filepath.Join(root, tenant.String(), skillMirrorKey(in.API, in.Repo))
	run := func(args ...string) (string, error) {
		// The read-only mirror is operator-provisioned and may be owned by
		// a different UID than the distroless control API.
		cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "safe.directory=" + repo}, args...)...)
		cmd.Dir = repo
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1", "GIT_ALLOW_PROTOCOL=", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CEILING_DIRECTORIES=" + filepath.Dir(repo)}
		p, err := cmd.StdoutPipe()
		if err != nil {
			return "", err
		}
		if err = cmd.Start(); err != nil {
			return "", ErrSkillPolicy
		}
		data, err := io.ReadAll(io.LimitReader(p, 32769))
		p.Close()
		if e := cmd.Wait(); e != nil || err != nil || len(data) > 32768 {
			return "", ErrSkillPolicy
		}
		return string(data), nil
	}
	prefix := ".agents/skills/" + in.Source + "/"
	listing, e := run("ls-tree", "-rz", in.Commit+"^{commit}", "--", prefix)
	if e != nil {
		return out, e
	}
	for _, row := range strings.Split(listing, "\x00") {
		if row == "" {
			continue
		}
		meta, name, ok := strings.Cut(row, "\t")
		if !ok || !strings.HasPrefix(name, prefix) {
			return out, ErrSkillPolicy
		}
		name = strings.TrimPrefix(name, prefix)
		if !strings.HasPrefix(meta, "100644 blob ") || !skillset.ValidName(name) {
			out.Skipped = append(out.Skipped, name)
			continue
		}
		if len(out.Files) >= 12 {
			return out, ErrSkillPolicy
		}
		data, e := run("cat-file", "blob", strings.TrimPrefix(meta, "100644 blob "))
		if e != nil {
			return out, e
		}
		out.Files[name] = data
	}
	if !skillset.ValidFiles(out.Files) {
		return out, ErrSkillPolicy
	}
	return out, nil
}
func skillMirrorKey(api, repo string) string {
	return skillset.Digest(map[string]string{"api": api, "repo": repo})
}

func policyOverview(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, actor string, in SkillCommand) (any, error) {
	if in.Offset < 0 || in.Offset > 10000000 || (in.Offset != 0 && in.Collection == "") {
		return nil, ErrSkillPolicy
	}
	more := map[string]bool{}
	out := map[string]any{"actor": actor, "more": more}
	rows, err := tx.Query(ctx, `SELECT DISTINCT i.provider,i.api_base_url,i.repository_scope,c.name FROM provider_installations i
 CROSS JOIN LATERAL (
 SELECT v.name FROM provider_repository_inventory v LEFT JOIN provider_health_probes h ON h.installation_id=v.installation_id WHERE v.installation_id=i.id AND NOT v.archived AND (h.receipt->>'inventory_state' IS NULL OR v.last_seen_at=h.observed_at)
 UNION SELECT p.repository FROM agent_task_policies p WHERE p.tenant_id=i.tenant_id AND p.provider=i.provider AND p.api_base_url=i.api_base_url
 UNION SELECT i.repository_scope WHERE i.repository_scope NOT LIKE '%*%' AND i.repository_scope NOT LIKE '%,%' AND i.repository_scope LIKE '%/%'
 ) c WHERE i.tenant_id=$1 AND i.active AND i.verification_state IN ('legacy','verified') ORDER BY c.name,i.provider,i.api_base_url`, tenant)
	if err != nil {
		return nil, err
	}
	repos := []map[string]string{}
	seen := map[string]bool{}
	for rows.Next() {
		var provider, api, scope, name string
		if e := rows.Scan(&provider, &api, &scope, &name); e != nil {
			rows.Close()
			return nil, e
		}
		key := provider + ":" + api + ":" + name
		if !seen[key] && repositoryScopeAllows(scope, name) {
			repos = append(repos, map[string]string{"provider": provider, "api_base_url": api, "repository": name, "mirror": skillMirrorKey(api, name)})
			seen[key] = true
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	out["repos"] = repos
	limits := map[string]int{"skills": 50, "bindings": 200, "rollbacks": 100, "events": 50, "rules": 100, "scopes": 200, "reviews": 50, "attempts": 50, "usage": 100, "turns": 50}
	if in.Collection != "" && limits[in.Collection] == 0 {
		return nil, ErrSkillPolicy
	}
	for k, q := range map[string]string{
		"usage": `SELECT * FROM (
 SELECT q.provider,q.api_base_url,q.repository,s->>'id' AS skill_id,'review' AS stage,count(*) AS selected,count(*) FILTER (WHERE g->>'status'='completed' AND NOT coalesce(g->'skipped','[]'::jsonb) ? (s->>'name')) AS completed,count(*) FILTER(WHERE coalesce(g->'skipped','[]'::jsonb) ? (s->>'name')) AS skipped,count(*) FILTER(WHERE g->>'status'='blocked') AS blocked
 FROM policy_review_receipts x JOIN review_runs r ON r.id=x.run_id JOIN review_requests q ON q.id=r.request_id CROSS JOIN LATERAL jsonb_array_elements(x.groups) g CROSS JOIN LATERAL jsonb_array_elements(g->'skills') s WHERE q.tenant_id=$1 GROUP BY 1,2,3,4
 UNION ALL
 SELECT t.provider,t.api_base_url,t.repository,s->>'id',s->>'stage',count(*),count(*) FILTER(WHERE a.state='succeeded' AND NOT (s->>'name')=ANY(a.skill_skipped)),count(*) FILTER(WHERE (s->>'name')=ANY(a.skill_skipped)),count(*) FILTER(WHERE a.state='needs_attention') FROM agent_tasks t JOIN agent_task_attempts a ON a.task_id=t.id JOIN agent_task_plans p ON p.id=a.plan_id CROSS JOIN LATERAL jsonb_array_elements(p.skill_manifest) s WHERE t.tenant_id=$1 AND s->>'stage' IN ('develop','repair') GROUP BY 1,2,3,4,5
 UNION ALL
 SELECT t.provider,t.api_base_url,t.repository,s->>'id',s->>'stage',count(*),count(*) FILTER(WHERE v.state='completed' AND NOT (s->>'name')=ANY(v.skill_skipped)),count(*) FILTER(WHERE (s->>'name')=ANY(v.skill_skipped)),count(*) FILTER(WHERE v.state='failed') FROM agent_tasks t JOIN agent_sessions j ON j.task_id=t.id JOIN agent_session_turns v ON v.session_id=j.id JOIN agent_task_plans p ON p.id=j.plan_id CROSS JOIN LATERAL jsonb_array_elements(p.skill_manifest) s WHERE t.tenant_id=$1 AND s->>'stage'=CASE WHEN v.purpose='verification' THEN 'verify' ELSE 'plan' END GROUP BY 1,2,3,4,5
 ) counts ORDER BY 1,2,3,4,5`,
		"turns":     `SELECT t.provider,t.api_base_url,t.repository,t.origin_number,v.id,v.purpose,v.state,v.skill_skipped,v.skill_missing,v.created_at FROM agent_tasks t JOIN agent_sessions j ON j.task_id=t.id JOIN agent_session_turns v ON v.session_id=j.id WHERE t.tenant_id=$1 ORDER BY v.created_at DESC,v.id`,
		"skills":    `SELECT * FROM policy_skills WHERE tenant_id=$1 ORDER BY created_at DESC,id`,
		"bindings":  `SELECT * FROM policy_skill_bindings WHERE tenant_id=$1 ORDER BY updated_at DESC,id`,
		"rollbacks": `SELECT * FROM policy_skill_rollbacks WHERE tenant_id=$1 ORDER BY created_at DESC,id`,
		"events":    `SELECT * FROM policy_skill_events WHERE tenant_id=$1 ORDER BY seq DESC`,
		"rules":     `SELECT v.id,v.version,v.state,v.rules,rs.id AS set_id,rs.name FROM rule_versions v JOIN rule_sets rs ON rs.id=v.rule_set_id WHERE rs.tenant_id=$1 ORDER BY v.created_at DESC,v.id`,
		"scopes":    `SELECT * FROM rule_bindings WHERE tenant_id=$1 ORDER BY precedence,created_at,id`,
		"reviews":   `SELECT q.repository,q.provider,q.api_base_url,q.review_number,r.id,r.state,r.head_sha,x.groups,x.updated_at FROM policy_review_receipts x JOIN review_runs r ON r.id=x.run_id JOIN review_requests q ON q.id=r.request_id WHERE q.tenant_id=$1 ORDER BY x.updated_at DESC,r.id`,
		"attempts":  `SELECT t.id AS task,t.revision,t.installation_id,t.origin_number,(SELECT x.node_name FROM policy_skill_retries x WHERE x.attempt_id=a.id) AS retry_node,(SELECT x.note FROM policy_skill_retries x WHERE x.attempt_id=a.id) AS retry_note,t.provider,t.api_base_url,t.repository,t.state AS task_state,p.skill_manifest,a.skill_skipped,a.id,a.state,a.error_code,a.created_at,d.node_name,d.run_id,d.dispatch_id FROM agent_tasks t JOIN agent_task_attempts a ON a.task_id=t.id JOIN agent_task_plans p ON p.id=a.plan_id LEFT JOIN agent_orca_dispatches d ON d.attempt_id=a.id WHERE t.tenant_id=$1 ORDER BY a.created_at DESC,a.id`,
	} {
		if in.Collection != "" && k != in.Collection {
			continue
		}
		q += fmt.Sprintf(" LIMIT %d OFFSET %d", limits[k]+1, in.Offset)
		var raw []json.RawMessage
		if err := tx.QueryRow(ctx, `SELECT coalesce(jsonb_agg(row_to_json(data)),'[]') FROM (`+q+`) data`, tenant).Scan(&raw); err != nil {
			return nil, fmt.Errorf("policy %s: %w", k, err)
		}
		if len(raw) > limits[k] {
			more[k] = true
			raw = raw[:limits[k]]
		}
		out[k] = raw
	}
	return out, nil
}

var ErrSkillUnavailable = errors.New("required skill unavailable")

func (s *PostgresStore) loadSkillMaterials(ctx context.Context, tenant uuid.UUID, refs []skillset.Ref) (skillset.Bundle, []string, error) {
	return readMaterials(ctx, s.pool, tenant, refs)
}

type materialReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func readMaterials(ctx context.Context, db materialReader, tenant uuid.UUID, refs []skillset.Ref) (skillset.Bundle, []string, error) {
	var out skillset.Bundle
	var skipped []string
	// Reserve the size and entry budget for mandatory material before
	// considering any optional references. Keep snapshot order unchanged.
	refs = slices.Clone(refs)
	slices.SortStableFunc(refs, func(a, b skillset.Ref) int {
		if a.Required == b.Required {
			return 0
		}
		if a.Required {
			return -1
		}
		return 1
	})
	for _, ref := range refs {
		var files map[string]string
		err := db.QueryRow(ctx, `SELECT files FROM policy_skills WHERE tenant_id=$1 AND id=$2 AND name=$3 AND version=$4 AND state='published'`, tenant, ref.ID, ref.Name, ref.Version).Scan(&files)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, err
		}
		m, e := skillset.Build(ref, files)
		if e != nil || !append(out, m).Valid() {
			if ref.Required {
				return nil, nil, ErrSkillUnavailable
			}
			skipped = append(skipped, ref.Name)
			continue
		}
		out = append(out, m)
	}
	return out, skipped, nil
}
