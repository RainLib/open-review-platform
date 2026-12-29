package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type OperationsCommand struct {
	Subject       string    `json:"subject"`
	Phase         string    `json:"phase"`
	Receipt       uuid.UUID `json:"receipt"`
	Run           uuid.UUID `json:"run"`
	Number        int       `json:"number"`
	PlannerDomain *string   `json:"planner_domain,omitempty"`
	Notify        *bool     `json:"notify,omitempty"`
	Required      *bool     `json:"required,omitempty"`
	Shadow        *bool     `json:"shadow,omitempty"`
	Scan          *bool     `json:"scan,omitempty"`
	FullQuota     bool      `json:"-"`
	Action        string    `json:"action"`
	ID            uuid.UUID `json:"id"`
	Plan          uuid.UUID `json:"plan"`
	Task          uuid.UUID `json:"task"`
	Before        int64     `json:"before"`
	Offset        int       `json:"offset"`
	Revision      int       `json:"revision"`
	Limit         int       `json:"limit"`
	Paused        bool      `json:"paused"`
	Attempts      int       `json:"attempts"`
	Turns         int       `json:"turns"`
	Daily         int       `json:"daily"`
	Candidate     uuid.UUID `json:"candidate"`
	Percent       int       `json:"percent"`
	Fingerprint   string    `json:"fingerprint"`
	Reason        string    `json:"reason"`
}

var ErrOperationsInput = errors.New("invalid operations command")

// Scope every read and mutation through the authenticated tenant. The API
// never returns raw worker logs or the body of an outbox message.
func (s *PostgresStore) OrcaOperations(ctx context.Context, actor, slug string, in OperationsCommand) (any, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	tenant, role, err := authorizedTenantTx(ctx, tx, actor, slug)
	if err != nil {
		return nil, err
	}
	if role != "owner" && role != "admin" {
		return nil, ErrForbidden
	}
	if in.Offset < 0 || in.Offset > 1000000 || in.Before < 0 || in.Revision < 0 {
		return nil, ErrOperationsInput
	}
	switch in.Action {
	case "manifest":
		return readManifest(ctx, tx, tenant, in)
	case "delivery", "handoffs", "routes", "threads", "events", "plans", "skills", "health":
		return readOperations(ctx, tx, tenant, in)
	}
	in.Reason = strings.TrimSpace(in.Reason)
	if in.Reason == "" || len(in.Reason) > 600 || strings.ContainsRune(in.Reason, 0) {
		return nil, ErrOperationsInput
	}
	var id uuid.UUID
	var plan *uuid.UUID
	switch in.Action {
	case "handoff_cloud", "handoff_reassign", "handoff_end", "handoff_return", "handoff_accept":
		id = in.ID
		err = resolveHandoff(ctx, tx, tenant, actor, in)
		if errors.Is(err, ErrInvalidAgentTaskPlan) {
			return nil, ErrConflict
		}
	case "review_recovery":
		if in.Notify == nil {
			return nil, ErrOperationsInput
		}
		if in.Revision == 0 {
			err = tx.QueryRow(ctx, `INSERT INTO orca_review_recovery(tenant_id,enabled)VALUES($1,$2) ON CONFLICT DO NOTHING RETURNING tenant_id`, tenant, *in.Notify).Scan(&id)
		} else {
			err = tx.QueryRow(ctx, `UPDATE orca_review_recovery SET enabled=$3,revision=revision+1,since_at=now() WHERE tenant_id=$1 AND revision=$2 RETURNING tenant_id`, tenant, in.Revision, *in.Notify).Scan(&id)
		}
	case "record_revert":
		if !validAgentHeadSHA(in.Fingerprint) || !validAgentHeadSHA(in.Subject) || in.Fingerprint == in.Subject {
			return nil, ErrOperationsInput
		}
		err = tx.QueryRow(ctx, `INSERT INTO orca_merge_returns(attempt_id,provider_sha,revert_sha,actor)
 SELECT l.attempt_id,l.provider_sha,$4,$5 FROM agent_merge_ledger l JOIN agent_tasks t ON t.id=l.task_id
 WHERE t.tenant_id=$1 AND l.attempt_id=$2 AND l.provider_sha=$3 AND l.state='merged' RETURNING attempt_id`, tenant, in.ID, in.Fingerprint, in.Subject, actor).Scan(&id)
	case "watch_review":
		if in.Number < 1 || in.Number > 2147483647 || !validAgentHeadSHA(in.Fingerprint) || in.Subject == "" {
			return nil, ErrOperationsInput
		}
		err = tx.QueryRow(ctx, `INSERT INTO orca_review_watches(installation_id,repository,review_number,head_sha)
 SELECT i.id,v.name,$4,$5 FROM provider_installations i JOIN provider_repository_inventory v ON v.installation_id=i.id AND NOT v.archived
 WHERE i.tenant_id=$1 AND i.id=$2 AND i.active AND i.verification_state='verified' AND v.name=$3
 ON CONFLICT(installation_id,repository,review_number,head_sha) DO UPDATE SET id=excluded.id,created_at=now()
 WHERE orca_review_watches.created_at<now()-interval '24 hours' RETURNING id`, tenant, in.ID, in.Subject, in.Number, in.Fingerprint).Scan(&id)
	case "revoke_stage":
		id = in.ID
		err = tx.QueryRow(ctx, `UPDATE orca_stage_proofs s SET revoked_at=clock_timestamp(),revoked_by=$7,revoke_reason=$8
 FROM work_plan_items i JOIN work_plans p ON p.id=i.plan_id
 WHERE i.id=s.item_id AND p.tenant_id=$1 AND s.item_id=$2 AND s.source_id=$3
 AND s.stage=$4 AND s.head_sha=$5 AND s.proof_id=$6 AND s.revoked_at IS NULL
 RETURNING s.item_id`, tenant, in.ID, in.Receipt, in.Phase, in.Fingerprint, in.Candidate, actor, in.Reason).Scan(&id)
	case "attest_stage":
		id = in.ID
		err = tx.QueryRow(ctx, `INSERT INTO orca_stage_proofs(item_id,source_id,head_sha,stage,evidence,actor)
 SELECT item_id,source_id,head_sha,stage,$6,$7 FROM orca_stage_candidates c
 WHERE tenant_id=$1 AND item_id=$2 AND source_id=$3 AND stage=$4 AND head_sha=$5
 AND actor IS NULL AND proof_id IS NOT DISTINCT FROM $8::uuid
 AND work_plan_item_ready(item_id) AND NOT EXISTS(SELECT FROM orca_dependency_releases r WHERE r.id=c.source_id AND r.actor=$7)
 RETURNING item_id`, tenant, in.ID, in.Receipt, in.Phase, in.Fingerprint, in.Reason, actor, optionalID(in.Candidate)).Scan(&id)
	case "release_dependency", "revoke_dependency":
		id = in.ID
		err = releaseDependency(ctx, tx, tenant, actor, in)
	case "replay_review":
		id = in.ID
		err = replayReview(ctx, tx, tenant, in)
	case "proposal_instance":
		err = tx.QueryRow(ctx, `UPDATE orca_proposal_hosts SET revision=revision+1,paused=$4,operator_limit=$5
 WHERE tenant_id=$1 AND id=$2 AND revision=$3 AND $5 BETWEEN 0 AND capacity RETURNING id`, tenant, in.ID, in.Revision, in.Paused, in.Limit).Scan(&id)
	case "instance":
		if in.Limit < 0 {
			return nil, ErrOperationsInput
		}
		err = tx.QueryRow(ctx, `UPDATE agent_session_nodes SET operator_revision=operator_revision+1,paused=$4,operator_limit=$5
   WHERE tenant_id=$1 AND instance_id=$2 AND operator_revision=$3 AND capacity>=$5 RETURNING instance_id`, tenant, in.ID, in.Revision, in.Paused, in.Limit).Scan(&id)
	case "routing":
		id, err = updateRouting(ctx, tx, tenant, in)
	case "quota":
		if in.Revision > 0 && !in.FullQuota {
			return nil, ErrOperationsInput
		}
		if in.Attempts < 0 || in.Attempts > 32768 || in.Turns < 0 || in.Turns > 32768 || in.Daily < 0 || in.Daily > 10000000 {
			return nil, ErrOperationsInput
		}
		if in.Revision == 0 {
			// Synchronize the first limit with concurrent first-time admissions.
			if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,148))`, tenant.String()); err != nil {
				return nil, err
			}
			err = tx.QueryRow(ctx, `INSERT INTO orca_tenant_limits(tenant_id,max_attempts,max_turns,daily_attempts,suspended)
   VALUES($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING RETURNING tenant_id`, tenant, in.Attempts, in.Turns, in.Daily, in.Paused).Scan(&id)
		} else {
			err = tx.QueryRow(ctx, `UPDATE orca_tenant_limits SET max_attempts=$2,max_turns=$3,daily_attempts=$4,suspended=$5,revision=revision+1
    WHERE tenant_id=$1 AND revision=$6 RETURNING tenant_id`, tenant, in.Attempts, in.Turns, in.Daily, in.Paused, in.Revision).Scan(&id)
		}
	case "control":
		err = tx.QueryRow(ctx, `UPDATE work_plans SET execution_limit=$3,execution_paused=$4,control_revision=control_revision+1
   WHERE tenant_id=$1 AND id=$2 AND state='approved' AND NOT (draft ? 'aggregate') AND control_revision=$5
   AND $3 BETWEEN 1 AND (draft->>'concurrency')::int RETURNING id`, tenant, in.ID, in.Limit, in.Paused, in.Revision).Scan(&id)
		plan = &id
	case "ack":
		err = tx.QueryRow(ctx, `INSERT INTO orca_alert_ack(tenant_id,fingerprint,actor)
   SELECT tenant_id,fingerprint,$3 FROM orca_open_alerts WHERE tenant_id=$1 AND fingerprint=$2
   ON CONFLICT DO NOTHING RETURNING tenant_id`, tenant, in.Fingerprint, actor).Scan(&id)
	case "requeue":
		// Reconcile only a still-queued approval. No attached attempt can be replayed.
		err = tx.QueryRow(ctx, `WITH pending AS (SELECT t.id,t.revision,p.id pid,p.revision pr,p.plan_sha256 sha
    FROM agent_tasks t JOIN LATERAL (SELECT * FROM agent_task_plans WHERE task_id=t.id ORDER BY revision DESC LIMIT 1) p ON true
    WHERE t.tenant_id=$1 AND t.id=$2 AND t.state='execution_queued' AND t.revision=$3 AND p.state='approved'
    AND NOT EXISTS(SELECT FROM agent_task_attempts a WHERE a.task_id=t.id AND a.task_revision=t.revision)
    FOR UPDATE OF t)
   INSERT INTO outbox_messages(aggregate_type,aggregate_id,topic,dedupe_key,payload)
   SELECT 'agent_task',id,'agent.task.execute.requested','ops-requeue:'||id||':'||revision||':'||floor(extract(epoch FROM now())/60),
   jsonb_build_object('task_id',id,'task_revision',revision,'plan_id',pid,'plan_revision',pr,'plan_sha256',sha) FROM pending
   ON CONFLICT DO NOTHING RETURNING aggregate_id`, tenant, in.ID, in.Revision).Scan(&id)
	case "trial", "promote", "stop":
		if err = lockSkillBindings(ctx, tx, tenant); err != nil {
			return nil, err
		}
		id, err = changeSkillTrial(ctx, tx, tenant, actor, in)
	default:
		return nil, ErrOperationsInput
	}
	var pg *pgconn.PgError
	if errors.Is(err, pgx.ErrNoRows) || errors.As(err, &pg) && pg.Code == "23505" {
		return nil, ErrConflict
	}
	if err != nil {
		return nil, err
	}
	audit, _ := json.Marshal(in)
	if _, err = tx.Exec(ctx, `INSERT INTO audit_events(tenant_id,actor_subject,action,target,metadata) VALUES($1,$2,$3,$4,$5)`, tenant, actor, "orca_operations."+in.Action, id.String(), audit); err != nil {
		return nil, err
	}
	var task *uuid.UUID
	if strings.HasPrefix(in.Action, "handoff_") {
		task = &in.Task
	}
	if in.Action == "requeue" {
		task = &id
	}
	if _, err = tx.Exec(ctx, `INSERT INTO orca_operations_events(tenant_id,task_id,plan_id,object_id,kind,state,actor) VALUES($1,$2,$3,$4,'operator',$5,$6)`, tenant, task, plan, id, in.Action, actor); err != nil {
		return nil, err
	}
	return map[string]any{"id": id}, tx.Commit(ctx)
}

func changeSkillTrial(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, actor string, in OperationsCommand) (uuid.UUID, error) {
	var id uuid.UUID
	var err error
	switch in.Action {
	case "trial":
		if in.Percent < 1 || in.Percent > 99 {
			return id, ErrOperationsInput
		}
		err = tx.QueryRow(ctx, `WITH source AS (SELECT b.* FROM policy_skill_bindings b WHERE b.tenant_id=$1 AND b.id=$2 AND b.revision=$3 AND b.active FOR UPDATE)
   INSERT INTO orca_skill_trials(tenant_id,binding_id,binding_revision,baseline,candidate,percent,actor)
   SELECT b.tenant_id,b.id,b.revision,b.skill_id,c.id,$5,$6 FROM source b JOIN policy_skills s ON s.id=b.skill_id
   JOIN policy_skills c ON c.id=$4 WHERE `+trialEligible+`
   RETURNING id`, tenant, in.ID, in.Revision, in.Candidate, in.Percent, actor).Scan(&id)
	case "stop":
		err = tx.QueryRow(ctx, `UPDATE orca_skill_trials SET state='stopped' WHERE tenant_id=$1 AND id=$2 AND state='active' RETURNING id`, tenant, in.ID).Scan(&id)
	case "promote":
		var binding, candidate uuid.UUID
		var revision int
		// Lock the binding before the trial, matching the order used by edits.
		err = tx.QueryRow(ctx, `SELECT x.id,b.id,x.candidate,b.revision FROM orca_skill_trials x
   JOIN policy_skill_bindings b ON b.id=x.binding_id AND b.tenant_id=x.tenant_id AND b.revision=x.binding_revision AND b.active
   JOIN orca_trial_outcomes c ON c.tenant_id=x.tenant_id AND c.trial=x.id::text AND c.version_id=x.candidate::text
   JOIN orca_trial_outcomes base ON base.tenant_id=x.tenant_id AND base.trial=x.id::text AND base.version_id=x.baseline::text
   WHERE x.tenant_id=$1 AND x.id=$2 AND x.state='active' AND x.actor<>$3 AND c.subjects>=3 AND c.total=c.passed AND c.pending=0 AND base.total>0 AND base.pending=0 FOR UPDATE OF b,x`, tenant, in.ID, actor).Scan(&id, &binding, &candidate, &revision)
		if err != nil {
			return id, err
		}
		if _, err = tx.Exec(ctx, `UPDATE orca_skill_trials SET state='promoted' WHERE id=$1`, id); err != nil {
			return id, err
		}
		err = tx.QueryRow(ctx, `UPDATE policy_skill_bindings SET skill_id=$1,revision=revision+1,actor=$2,updated_at=now() WHERE tenant_id=$3 AND id=$4 AND revision=$5 RETURNING id`, candidate, actor, tenant, binding, revision).Scan(&binding)
	}
	if err == nil {
		_, err = tx.Exec(ctx, `INSERT INTO policy_skill_events(tenant_id,actor,action,object_id,detail) VALUES($1,$2,$3,$4,jsonb_build_object('reason',$5::text))`, tenant, actor, in.Action, id, in.Reason)
	}
	return id, err
}
