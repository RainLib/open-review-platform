package store

import (
	"context"
	"errors"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/rules"
	"github.com/RainLib/open-review-platform/internal/skillset"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func stageSkillRefs(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, scope domain.ReviewConfigScope, branch, stage string, subject int) ([]skillset.Ref, error) {
	rows, err := resolveSkillRefs(ctx, tx, tenant, scope, branch, stage, subject)
	if err != nil {
		return nil, err
	}
	refs := []skillset.Ref{}
	seen := map[string]int{}
	for _, r := range rows {
		if i, ok := seen[r.Name]; ok {
			if refs[i].ID != r.ID || refs[i].Reference != r.Reference {
				return nil, ErrConflict
			}
			refs[i].Required = refs[i].Required || r.Required
			continue
		}
		seen[r.Name] = len(refs)
		refs = append(refs, r)
	}
	return refs, nil
}

func freezePlanSkills(ctx context.Context, tx pgx.Tx, task domain.AgentTask, plan uuid.UUID) error {
	branch := task.SourceBaseRef
	stages := []string{"plan", "verify", "develop"}
	if task.OriginKind == "pull_request" {
		if err := tx.QueryRow(ctx, agentFeedbackTargetBranchSQL, task.ID).Scan(&branch); err != nil {
			return err
		}
		stages[2] = "repair"
	}
	scope := domain.ReviewConfigScope{Kind: domain.ReviewConfigRepositoryScope, Ref: task.Repository, Provider: task.Provider, APIBaseURL: task.APIBaseURL}
	var refs = []skillset.Ref{}
	for _, stage := range stages {
		rows, err := stageSkillRefs(ctx, tx, task.TenantID, scope, branch, stage, task.OriginNumber)
		if err != nil {
			return err
		}
		refs = append(refs, rows...)
	}
	_, err := tx.Exec(ctx, `UPDATE agent_task_plans SET skill_manifest=$1 WHERE id=$2 AND task_id=$3 AND skill_manifest IS NULL`, refs, plan, task.ID)
	return err
}
func (s *PostgresStore) planMaterials(ctx context.Context, tenant, plan uuid.UUID, stage string) (skillset.Bundle, []string, error) {
	var refs []skillset.Ref
	if err := s.pool.QueryRow(ctx, `SELECT coalesce(p.skill_manifest,'[]') FROM agent_task_plans p JOIN agent_tasks t ON t.id=p.task_id WHERE p.id=$1 AND t.tenant_id=$2`, plan, tenant).Scan(&refs); err != nil {
		return nil, nil, err
	}
	selected := refs[:0]
	for _, ref := range refs {
		if ref.Stage == stage {
			selected = append(selected, ref)
		}
	}
	return s.loadSkillMaterials(ctx, tenant, selected)
}

func (s *PostgresStore) ReviewMaterials(ctx context.Context, job uuid.UUID, refs []skillset.Ref) (skillset.Bundle, []string, error) {
	var tenant uuid.UUID
	if err := s.pool.QueryRow(ctx, `SELECT q.tenant_id FROM review_requests q JOIN review_runs r ON r.request_id=q.id WHERE r.legacy_job_id=$1`, job).Scan(&tenant); err != nil {
		return nil, nil, err
	}
	return s.loadSkillMaterials(ctx, tenant, refs)
}
func (s *PostgresStore) RecordReviewGroups(ctx context.Context, job uuid.UUID, groups []rules.Group) error {
	tag, err := s.pool.Exec(ctx, `INSERT INTO policy_review_receipts(run_id,groups)
 SELECT id,$2 FROM review_runs WHERE legacy_job_id=$1
 ON CONFLICT(run_id) DO UPDATE SET groups=excluded.groups,updated_at=now()`, job, groups)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("review receipt missing run")
	}
	return nil
}

// Requeue only a fenced pre-start failure. Leave the old attempt intact and
// create a new delivery for exactly the same approved plan and pinned files.
func retrySkillTx(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, actor, slug string, in SkillCommand) (uuid.UUID, error) {
	if in.Note == "" || in.Node == "" || in.Run == "" {
		return uuid.Nil, ErrSkillPolicy
	}
	task, e := scanAgentTask(tx.QueryRow(ctx, `SELECT `+agentTaskColumns+` FROM agent_tasks WHERE tenant_id=$1 AND state='needs_attention' AND revision=$2 AND id=(SELECT task_id FROM agent_task_attempts WHERE id=$3) FOR UPDATE`, tenant, in.Revision, in.ID))
	if e != nil {
		return uuid.Nil, e
	}
	if !task.Workflow.Enabled {
		return uuid.Nil, ErrConflict
	}
	var req domain.AgentTaskExecutionRequest
	req.TaskID = task.ID
	req.TaskRevision = task.Revision + 1
	e = tx.QueryRow(ctx, `SELECT p.id,p.revision,p.plan_sha256 FROM agent_task_attempts a JOIN agent_task_plans p ON p.id=a.plan_id AND p.task_id=a.task_id
 WHERE a.id=$1 AND a.task_id=$2 AND a.state='needs_attention' AND a.error_code IN ('required_skill_unavailable','agent_adapter_dispatch_failed','agent_executor_not_configured')
 AND p.state='approved' AND p.skill_manifest IS NOT NULL AND a.adapter_job_id IS NULL AND a.adapter_started_at IS NULL
 AND NOT EXISTS(SELECT FROM agent_orca_dispatches d WHERE d.attempt_id=a.id)
 AND NOT EXISTS(SELECT FROM agent_task_attempts x WHERE x.task_id=a.task_id AND x.task_revision>a.task_revision)
 AND NOT EXISTS(SELECT FROM agent_task_plans x WHERE x.task_id=a.task_id AND x.revision>p.revision) FOR UPDATE OF a,p`, in.ID, task.ID).Scan(&req.PlanID, &req.PlanRevision, &req.PlanSHA256)
	if e != nil {
		return uuid.Nil, e
	}
	if err := checkAgentWorkflowBudgetTx(ctx, tx, task); err != nil {
		return uuid.Nil, ErrConflict
	}
	// A manually selected node must not redirect a governed Work Plan.
	var mismatch bool
	e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM agent_tasks root JOIN work_plan_items i ON i.agent_task_id=root.id
 JOIN work_plans p ON p.id=i.plan_id AND p.tenant_id=root.tenant_id
 WHERE root.tenant_id=$1 AND root.execution_branch=$2 AND coalesce(p.draft->>'orca_run_id','') NOT IN ('',$3))`, tenant, task.ExecutionBranch, in.Run).Scan(&mismatch)
	if e != nil {
		return uuid.Nil, e
	}
	if mismatch {
		return uuid.Nil, ErrConflict
	}
	var node string
	e = tx.QueryRow(ctx, `SELECT n->>'Name'`+poolScope+` AND i.id=$3 AND p.repository=$4 AND n->>'Name'=$5 AND n->>'Run'=$6
 AND n->>'State'='ready' AND greatest((n->>'Active')::int,(n->'Metrics'->>'active')::int) < coalesce(nullif((n->>'EffectiveCapacity')::int,0),(n->>'Capacity')::int)
 AND r.updated_at>now()-interval '30 seconds'
 AND NOT EXISTS(SELECT FROM orca_pool_commands c WHERE c.policy_id=p.id AND c.installation_id=i.id AND c.node=$5 AND c.run_id=$6 AND c.applied_at IS NULL AND c.requested_at>now()-interval '1 minute') FOR UPDATE OF r`, slug, actor, task.InstallationID, task.Repository, in.Node, in.Run).Scan(&node)
	if e != nil {
		return uuid.Nil, e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO policy_skill_retries(attempt_id,task_id,task_revision,node_name,run_id,actor,note) VALUES($1,$2,$3,$4,$5,$6,$7)`, in.ID, task.ID, req.TaskRevision, node, in.Run, actor, in.Note); e != nil {
		return uuid.Nil, e
	}
	if _, e = tx.Exec(ctx, `UPDATE agent_tasks SET state='execution_queued',revision=revision+1,updated_at=now() WHERE id=$1`, task.ID); e != nil {
		return uuid.Nil, e
	}
	_, e = tx.Exec(ctx, `INSERT INTO outbox_messages(aggregate_type,aggregate_id,topic,dedupe_key,payload) VALUES('agent_task',$1,'agent.task.execute.requested',$2,$3)`, task.ID, "skill-retry:"+in.ID.String(), req)
	return in.ID, e
}

func materialPreview(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, groups []rules.Group) (any, error) {
	for i := range groups {
		g := &groups[i]
		materials, skipped, err := readMaterials(ctx, tx, tenant, g.Skills)
		if errors.Is(err, ErrSkillUnavailable) {
			g.Status = "blocked"
			g.Reason = "unavailable"
			continue
		}
		if err != nil {
			return nil, err
		}
		g.Skipped = skipped
		if criteria, gated := skillset.DeliveryCriteria(materials.Refs(), nil); gated && len(criteria) > 20 {
			g.Status = "blocked"
			g.Reason = "criteria"
		}
	}
	return map[string]any{"groups": groups}, nil
}
