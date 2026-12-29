package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var errMergeRequiresHuman = fmt.Errorf("risk review requires human acceptance: %w", ErrConflict)

// mergeEvidenceTx reloads all authority and evidence under the same transaction.
// No provider observation or same-SHA review from a different PR is authority.
func mergeEvidenceTx(ctx context.Context, tx pgx.Tx, taskID, attemptID, runID uuid.UUID, risk **domain.MergeRiskDecision) (*AgentWorkflowTarget, error) {
	t := &AgentWorkflowTarget{RequireDraftOwnership: true}
	var err error
	t.Task, err = scanAgentTask(tx.QueryRow(ctx, `SELECT `+agentTaskColumns+` FROM agent_tasks WHERE id=$1 FOR UPDATE`, taskID))
	if err != nil {
		return nil, err
	}
	t.Acceptance, err = scanAgentAcceptance(tx.QueryRow(ctx, `SELECT `+agentAcceptanceColumns+` FROM agent_task_acceptances WHERE task_id=$1 FOR UPDATE`, taskID))
	if err != nil {
		return nil, err
	}
	t.Attempt, err = scanAgentTaskAttempt(tx.QueryRow(ctx, `SELECT `+agentTaskAttemptColumns+` FROM agent_task_attempts WHERE id=$1 AND task_id=$2 FOR UPDATE`, attemptID, taskID))
	if err != nil {
		return nil, err
	}
	a := t.Acceptance
	if a.State != "awaiting_acceptance" || a.Decision != "" || a.AttemptID != attemptID || a.ReviewRunID == nil || *a.ReviewRunID != runID || t.Attempt.State != "succeeded" || t.Attempt.HeadSHA != a.HeadSHA || !t.Task.Workflow.Valid() || !t.Task.Workflow.AutoMergeLowRisk {
		return nil, ErrConflict
	}
	var current domain.AgentWorkflowPolicy
	var slug, ext, credential string
	err = tx.QueryRow(ctx, `SELECT p.workflow,tenant.slug,i.external_id,i.credential_ref,inv.external_id FROM agent_task_policies p
 JOIN provider_installations i ON i.id=$5 AND i.tenant_id=p.tenant_id AND i.provider=p.provider AND i.api_base_url=p.api_base_url AND i.active AND i.verification_state='verified'
 JOIN tenants tenant ON tenant.id=p.tenant_id
 JOIN provider_repository_inventory inv ON inv.installation_id=i.id AND inv.name=p.repository AND NOT inv.archived
 WHERE p.tenant_id=$1 AND p.provider=$2 AND p.api_base_url=$3 AND p.repository=$4 AND p.mode='manual' AND p.revision=$6 FOR SHARE OF p,i,inv`, t.Task.TenantID, t.Task.Provider, t.Task.APIBaseURL, t.Task.Repository, t.Task.InstallationID, t.Task.PolicyRevision).Scan(&current, &slug, &ext, &credential, &t.RepositoryID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrConflict
	}
	if err != nil {
		return nil, err
	}
	ready, err := workPlanStartAllowedTx(ctx, tx, taskID, attemptID)
	if err != nil {
		return nil, err
	}
	if !ready || t.RepositoryID == "" || !current.Valid() || !current.AutoMergeLowRisk {
		return nil, ErrConflict
	}
	var allowed bool
	err = tx.QueryRow(ctx, `SELECT coalesce(a.provider_state IN ('open','ready','merged') AND a.provider_head_sha=a.head_sha AND a.provider_observed_at>now()-interval '2 minutes' AND a.provider_observed_at<=now()+interval '5 seconds',false)
 AND NOT EXISTS(SELECT 1 FROM agent_tasks n WHERE n.tenant_id=t.tenant_id AND n.execution_branch=t.execution_branch AND (n.created_at,n.id)>(t.created_at,t.id))
 AND NOT EXISTS(SELECT 1 FROM agent_task_attempts n WHERE n.task_id=t.id AND (n.created_at,n.id)>(att.created_at,att.id))
 FROM agent_task_acceptances a JOIN agent_tasks t ON t.id=a.task_id JOIN agent_task_attempts att ON att.id=a.attempt_id WHERE t.id=$1`, taskID).Scan(&allowed)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, ErrConflict
	}
	baseRef := t.Task.SourceBaseRef
	if t.Task.OriginKind == "pull_request" {
		if err = tx.QueryRow(ctx, agentFeedbackTargetBranchSQL, taskID).Scan(&baseRef); err != nil {
			return nil, err
		}
	}
	var jobID uuid.UUID
	var baseSHA, headRef, reviewBase string
	var plan domain.ReviewExecutionPlan
	var findings int
	var observation domain.ProviderCheckObservation
	err = tx.QueryRow(ctx, `SELECT j.id,j.base_sha,j.head_ref,j.base_ref,ep.mode,ep.selected_paths,ep.deferred_files,ep.static_impact_signals,ep.file_scopes,
 o.head_sha,o.state,o.checks,o.truncated,o.observed_at,g.finding_count
 `+agentReviewJoins+`
 JOIN review_merge_gate_decisions g ON g.run_id=r.id
 JOIN review_execution_plans ep ON ep.run_id=r.id
 JOIN review_provider_check_observations o ON o.run_id=r.id
 `+agentReviewBinding+` AND r.id=$10 AND r.state='completed' AND g.enabled AND g.conclusion='success' AND g.blocking_findings=0 AND j.state='succeeded' AND request.current_run_id=r.id AND r.base_sha=j.base_sha
 AND r.id=(SELECT r2.id FROM review_requests q2 JOIN review_runs r2 ON r2.request_id=q2.id
 WHERE q2.tenant_id=request.tenant_id AND q2.installation_id=request.installation_id AND q2.provider=request.provider
 AND q2.api_base_url=request.api_base_url AND q2.repository=request.repository AND q2.review_number=request.review_number
 ORDER BY r2.created_at DESC,r2.id DESC LIMIT 1)`, append(agentReviewArgs(t.Task, t.Attempt.PullRequestNumber, a.HeadSHA, baseRef), runID)...).Scan(&jobID, &baseSHA, &headRef, &reviewBase, &plan.Mode, &plan.SelectedPaths, &plan.DeferredFiles, &plan.StaticImpactSignals, &plan.FileScopes, &observation.HeadSHA, &observation.State, &observation.Checks, &observation.Truncated, &observation.ObservedAt, &findings)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrConflict
	}
	if err != nil {
		return nil, err
	}
	if t.Task.OriginKind == "issue" && baseSHA != t.Task.SourceBaseSHA || !mergeCommitSHA.MatchString(baseSHA) || !mergeCommitSHA.MatchString(a.HeadSHA) || headRef != t.Attempt.BranchName || reviewBase != baseRef {
		return nil, ErrConflict
	}
	if ready, _ := domain.AgentChecksReady(observation, t.Task.Workflow, a.HeadSHA, t.Attempt.PullRequestNumber); !ready {
		return nil, ErrConflict
	}
	if ready, _ := domain.AgentChecksReady(observation, current, a.HeadSHA, t.Attempt.PullRequestNumber); !ready {
		return nil, ErrConflict
	}
	classification, err := latestAgentTaskClassification(ctx, tx, taskID)
	if err != nil {
		return nil, err
	}
	if classification.SourceRevision != t.Task.OriginRevision || classification.NextAction != "await_plan_approval" {
		return nil, ErrConflict
	}
	criteria, proof, err := loadAgentCriterionEvidence(ctx, tx, taskID, attemptID, a.HeadSHA)
	if err != nil {
		return nil, err
	}
	if !domain.CriteriaVerified(a.Criteria, proof) || !domain.CriteriaVerified(criteria, proof) {
		return nil, ErrConflict
	}
	if rules := t.Task.Workflow.MergeRules; rules != nil {
		d := rules.Assess(reviewBase, classification, criteria, proof, plan, findings)
		if risk != nil {
			*risk = &d
		}
		if d.Level != "low" || current.MergeRules == nil || current.MergeRules.Assess(reviewBase, classification, criteria, proof, plan, findings).Level != "low" {
			return nil, errMergeRequiresHuman
		}
	} else if current.MergeRules != nil || !domain.AgentMergeRiskEligible(classification, criteria, proof, plan) {
		return nil, errMergeRequiresHuman
	}
	t.Job = domain.ReviewJob{ID: jobID, TenantID: t.Task.TenantID, TenantSlug: slug, InstallationID: t.Task.InstallationID, InstallationExternalID: ext, CredentialRef: credential, Provider: t.Task.Provider, APIBaseURL: t.Task.APIBaseURL, Repository: t.Task.Repository, ReviewNumber: t.Attempt.PullRequestNumber, HeadRef: headRef, BaseRef: reviewBase, BaseSHA: baseSHA, HeadSHA: a.HeadSHA}
	return t, nil
}

type AgentMergeScope struct {
	ManagedConnections []uuid.UUID
	GitHubAPIBase      string
	GitLabAPIBase      string
	GitLabRepositories []string
}

// Match the writer that can act on this origin and, on GitLab, this project.
// A GitHub-only process must leave GitLab's queue and leases untouched.
const agentMergeScopeSQL = `((t.provider='github' AND t.api_base_url=$1 AND $1<>'')
 OR (t.provider='gitlab' AND t.api_base_url=$2 AND $2<>'' AND t.repository=ANY($3::text[])))
 AND CASE WHEN coalesce(cardinality($4::uuid[]),0)=0 THEN NOT EXISTS(SELECT FROM bot_connections b WHERE b.id=t.installation_id)
 ELSE t.installation_id=ANY($4::uuid[]) AND EXISTS(SELECT FROM bot_connections b WHERE b.id=t.installation_id AND b.enabled AND b.tenant_id=t.tenant_id) END`

func (s *PostgresStore) ClaimAgentMerge(ctx context.Context, worker string, scope AgentMergeScope) (*AgentWorkflowTarget, error) {
	if strings.TrimSpace(worker) == "" || len(worker) > 200 || scope.GitHubAPIBase == "" && (scope.GitLabAPIBase == "" || len(scope.GitLabRepositories) == 0) {
		return nil, ErrInvalidAgentTask
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err = grantNextRuleTx(ctx, tx, scope); err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO agent_merge_ledger(attempt_id,task_id,review_run_id,head_sha)
 SELECT a.attempt_id,a.task_id,a.review_run_id,a.head_sha FROM agent_task_acceptances a JOIN agent_tasks t ON t.id=a.task_id
 JOIN agent_merge_previews x ON x.attempt_id=a.attempt_id AND x.review_run_id=a.review_run_id
 AND x.revoked_at IS NULL AND x.started_at IS NULL AND x.expires_at>now() AND x.approved_by IS NOT NULL
 LEFT JOIN agent_merge_ledger l ON l.attempt_id=a.attempt_id
 WHERE a.state='awaiting_acceptance' AND a.decision='' AND a.review_run_id IS NOT NULL AND t.workflow->>'auto_merge_low_risk'='true'
 AND (l.attempt_id IS NULL OR l.review_run_id<>a.review_run_id) AND `+agentMergeScopeSQL+`
 ON CONFLICT (attempt_id) DO UPDATE SET review_run_id=EXCLUDED.review_run_id,state='ready',authorized_target=NULL,available_at=now(),updated_at=now()
 WHERE agent_merge_ledger.task_id=EXCLUDED.task_id AND agent_merge_ledger.head_sha=EXCLUDED.head_sha
 AND agent_merge_ledger.review_run_id<>EXCLUDED.review_run_id AND agent_merge_ledger.worker_id IS NULL
 AND agent_merge_ledger.attempts=0 AND agent_merge_ledger.provider_sha=''
 AND (agent_merge_ledger.state='ready' OR (agent_merge_ledger.state='needs_attention' AND agent_merge_ledger.authorized_target IS NULL))`, scope.GitHubAPIBase, scope.GitLabAPIBase, scope.GitLabRepositories, scope.ManagedConnections)
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `UPDATE agent_merge_ledger l SET state='needs_attention',updated_at=now() FROM agent_tasks t
 WHERE t.id=l.task_id AND l.state IN ('ready','retry') AND ((l.worker_id IS NOT NULL AND l.locked_until<now()) OR (l.attempts>=5 AND l.worker_id IS NULL))
 AND `+agentMergeScopeSQL, scope.GitHubAPIBase, scope.GitLabAPIBase, scope.GitLabRepositories, scope.ManagedConnections)
	if err != nil {
		return nil, err
	}
	for {
		var taskID, attemptID, runID uuid.UUID
		err = tx.QueryRow(ctx, `SELECT l.task_id,l.attempt_id,l.review_run_id FROM agent_merge_ledger l JOIN agent_tasks t ON t.id=l.task_id
 JOIN agent_merge_previews x ON x.attempt_id=l.attempt_id AND x.review_run_id=l.review_run_id
 AND x.revoked_at IS NULL AND x.started_at IS NULL AND x.expires_at>now() AND x.approved_by IS NOT NULL
 WHERE l.state IN ('ready','retry') AND l.available_at<=now() AND (l.locked_until IS NULL OR l.locked_until<now()) AND `+agentMergeScopeSQL+`
 ORDER BY l.available_at,l.attempt_id FOR UPDATE OF l SKIP LOCKED LIMIT 1`, scope.GitHubAPIBase, scope.GitLabAPIBase, scope.GitLabRepositories, scope.ManagedConnections).Scan(&taskID, &attemptID, &runID)
		if errors.Is(err, pgx.ErrNoRows) {
			if err = tx.Commit(ctx); err != nil {
				return nil, err
			}
			return nil, ErrNoQueuedAgentTask
		}
		if err != nil {
			return nil, err
		}
		t, e := mergeTargetTx(ctx, tx, taskID, attemptID, runID)
		if errors.Is(e, ErrConflict) || errors.Is(e, pgx.ErrNoRows) {
			if errors.Is(e, errMergeRequiresHuman) {
				_, err = tx.Exec(ctx, `UPDATE agent_merge_ledger SET state='needs_attention',updated_at=now() WHERE attempt_id=$1`, attemptID)
			} else {
				_, err = tx.Exec(ctx, `UPDATE agent_merge_ledger SET available_at=now()+interval '1 minute',updated_at=now() WHERE attempt_id=$1`, attemptID)
			}
			if err != nil {
				return nil, err
			}
			continue
		}
		if e != nil {
			return nil, e
		}
		authority, _ := json.Marshal(mergeAuthority(*t))
		tag, updateErr := tx.Exec(ctx, `UPDATE agent_merge_ledger SET worker_id=$2,locked_until=now()+interval '60 seconds',attempts=attempts+1,authorized_target=COALESCE(authorized_target,$3::jsonb),updated_at=now() WHERE attempt_id=$1 AND (authorized_target IS NULL OR authorized_target=$3::jsonb)`, attemptID, worker, authority)
		err = updateErr
		if err == nil && tag.RowsAffected() == 0 {
			_, err = tx.Exec(ctx, `UPDATE agent_merge_ledger SET state='needs_attention',updated_at=now() WHERE attempt_id=$1`, attemptID)
			if err != nil {
				return nil, err
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		if err = tx.Commit(ctx); err != nil {
			return nil, err
		}
		return t, nil
	}
}

// Persist only public routing and immutable change identity, never credentials.
type agentMergeAuthority struct {
	JobID, TenantID, InstallationID                uuid.UUID
	Provider                                       domain.Provider
	RepositoryID                                   string
	APIBaseURL, Repository, InstallationExternalID string
	ReviewNumber                                   int
	HeadRef, BaseRef, BaseSHA, HeadSHA             string
}

func mergeAuthority(t AgentWorkflowTarget) agentMergeAuthority {
	j := t.Job
	return agentMergeAuthority{j.ID, j.TenantID, j.InstallationID, j.Provider, t.RepositoryID, j.APIBaseURL, j.Repository, j.InstallationExternalID, j.ReviewNumber, j.HeadRef, j.BaseRef, j.BaseSHA, j.HeadSHA}
}

var mergeCommitSHA = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

func sameAgentMergeTarget(t *AgentWorkflowTarget, target AgentWorkflowTarget) bool {
	return target.RequireDraftOwnership && t.PreviewID == target.PreviewID && t.MergeAction == target.MergeAction && t.RepositoryID == target.RepositoryID && t.Job.ID == target.Job.ID && t.Job.HeadSHA == target.Job.HeadSHA && t.Job.BaseSHA == target.Job.BaseSHA && t.Job.HeadRef == target.Job.HeadRef && t.Job.BaseRef == target.Job.BaseRef && t.Job.ReviewNumber == target.Job.ReviewNumber && t.Job.TenantID == target.Job.TenantID && t.Job.TenantSlug == target.Job.TenantSlug && t.Job.InstallationExternalID == target.Job.InstallationExternalID && t.Job.CredentialRef == target.Job.CredentialRef && t.Job.InstallationID == target.Job.InstallationID && t.Job.Provider == target.Job.Provider && t.Job.APIBaseURL == target.Job.APIBaseURL && t.Job.Repository == target.Job.Repository
}

func (s *PostgresStore) ValidateAgentMergeClaim(ctx context.Context, worker string, target AgentWorkflowTarget) error {
	return s.validateMerge(ctx, worker, target, false)
}
func (s *PostgresStore) BeginAgentMergeWrite(ctx context.Context, worker string, target AgentWorkflowTarget) error {
	return s.validateMerge(ctx, worker, target, true)
}
func (s *PostgresStore) validateMerge(ctx context.Context, worker string, target AgentWorkflowTarget, start bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var runID uuid.UUID
	var head string
	err = tx.QueryRow(ctx, `SELECT review_run_id,head_sha FROM agent_merge_ledger WHERE task_id=$1 AND attempt_id=$2 AND worker_id=$3 AND locked_until>now() AND state IN ('ready','retry') FOR UPDATE`, target.Task.ID, target.Attempt.ID, worker).Scan(&runID, &head)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAgentTaskClaimLost
	}
	if err != nil {
		return err
	}
	t, err := mergeTargetTx(ctx, tx, target.Task.ID, target.Attempt.ID, runID)
	if err != nil {
		return err
	}
	if head != target.Job.HeadSHA || !sameAgentMergeTarget(t, target) {
		return ErrConflict
	}
	if start {
		tag, e := tx.Exec(ctx, `UPDATE agent_merge_previews x SET started_at=clock_timestamp() WHERE x.id=$1 AND x.started_at IS NULL AND x.revoked_at IS NULL AND x.expires_at>clock_timestamp()
 AND EXISTS(SELECT FROM agent_merge_ledger l WHERE l.attempt_id=x.attempt_id AND l.locked_until>clock_timestamp())`, target.PreviewID)
		if e != nil {
			return e
		}
		if tag.RowsAffected() != 1 {
			return ErrConflict
		}
	}
	return tx.Commit(ctx)
}

func (s *PostgresStore) FinishAgentMerge(ctx context.Context, worker string, target AgentWorkflowTarget, state, providerSHA string) error {
	if state != "merged" && state != "needs_attention" && state != "ready" && state != "retry" {
		return ErrInvalidAgentTask
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var runID uuid.UUID
	var head string
	var attempts int
	var authorized agentMergeAuthority
	var tenantID uuid.UUID
	err = tx.QueryRow(ctx, `SELECT l.review_run_id,l.head_sha,l.attempts,t.tenant_id,l.authorized_target FROM agent_merge_ledger l JOIN agent_tasks t ON t.id=l.task_id WHERE l.task_id=$1 AND l.attempt_id=$2 AND l.worker_id=$3 AND (l.locked_until>now() OR $4='merged') AND (l.state IN ('ready','retry') OR (l.state='needs_attention' AND $4='merged')) FOR UPDATE OF l`, target.Task.ID, target.Attempt.ID, worker, state).Scan(&runID, &head, &attempts, &tenantID, &authorized)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAgentTaskClaimLost
	}
	if err != nil {
		return err
	}
	promoted := false
	if state == "merged" {
		if !mergeCommitSHA.MatchString(providerSHA) || target.Job.HeadSHA != head || !target.RequireDraftOwnership || authorized != mergeAuthority(target) {
			return ErrConflict
		}
		t, e := mergeTargetTx(ctx, tx, target.Task.ID, target.Attempt.ID, runID)
		if e != nil && !errors.Is(e, ErrConflict) && !errors.Is(e, pgx.ErrNoRows) {
			return e
		}
		// A confirmed provider merge is a fact even if authorization changed
		// during the provider call. Preserve it but never promote acceptance.
		var initiated bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM agent_merge_previews WHERE id=$1 AND started_at IS NOT NULL AND outcome='eligible')`, target.PreviewID).Scan(&initiated); err != nil {
			return err
		}
		if initiated && e == nil && sameAgentMergeTarget(t, target) {
			_, proof, e := loadAgentCriterionEvidence(ctx, tx, t.Task.ID, t.Attempt.ID, head)
			if e != nil {
				return e
			}
			evidence := make([]string, 0, len(proof))
			for _, criterion := range t.Acceptance.Criteria {
				for _, p := range proof {
					if p.Criterion == criterion {
						evidence = append(evidence, p.Evidence)
					}
				}
			}
			raw, _ := json.Marshal(evidence)
			_, err = tx.Exec(ctx, `UPDATE agent_task_acceptances SET state='accepted',decision='accepted',decision_reason='Verified low-risk merge',reason='Verified low-risk merge',decision_revision=revision+1,revision=revision+1,evidence=$2,decided_by='agent:low-risk-merge',decided_at=now(),updated_at=now() WHERE task_id=$1`, t.Task.ID, raw)
			if err != nil {
				return err
			}
			promoted = true
			if err = queueAggregateStatusForTask(ctx, tx, t.Task, fmt.Sprintf("merged:%s:%s", t.Task.ID, head)); err != nil {
				return err
			}
		}
	}
	if state == "merged" {
		_, err = tx.Exec(ctx, `UPDATE agent_merge_previews SET outcome='merged',result_sha=$2 WHERE id=$1`, target.PreviewID, providerSHA)
		if err != nil {
			return err
		}
	} else {
		var sent bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM agent_merge_previews WHERE id=$1 AND started_at IS NOT NULL)`, target.PreviewID).Scan(&sent); err != nil {
			return err
		}
		if sent {
			if state == "ready" && target.MergeAction == "draft" {
				_, err = tx.Exec(ctx, `UPDATE agent_merge_previews SET outcome='ready',checked_at=now()-interval '2 minutes',started_at=NULL,approved_by=NULL,approval_id=NULL,expires_at=NULL,rule_grant=false WHERE id=$1`, target.PreviewID)
				if err != nil {
					return err
				}
			} else {
				state = "needs_attention"
			}
		}
	}
	if (state == "ready" || state == "retry") && attempts >= 5 {
		state = "needs_attention"
	}
	_, err = tx.Exec(ctx, `UPDATE agent_merge_ledger SET state=$2,provider_sha=$3,worker_id=NULL,locked_until=NULL,attempts=CASE WHEN $2='ready' THEN GREATEST(0,attempts-1) ELSE attempts END,available_at=now()+make_interval(secs=>CASE WHEN $2='ready' THEN 60 ELSE LEAST(300,15*power(2,LEAST(attempts,4))::int) END),updated_at=now() WHERE attempt_id=$1`, target.Attempt.ID, state, providerSHA)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_events(tenant_id,actor_subject,action,target,metadata) VALUES($1,$2,'agent_task.merge_result',$3,jsonb_build_object('state',$4::text,'head_sha',$5::text,'provider_sha',$6::text,'acceptance_promoted',$7::boolean))`, tenantID, "worker:"+worker, target.Task.ID.String(), state, head, providerSHA, promoted)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
