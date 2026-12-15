package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// A receipt attests to the operator's manual comparison of a specific review
// and the approved Issue criteria. The PR location is derived server-side.
func (s *PostgresStore) RecordHumanDelivery(ctx context.Context, actor, slug string, planID, itemID uuid.UUID, in domain.HumanReceipt) error {
	if in.RequestID == uuid.Nil || in.Number <= 0 || !validAgentHeadSHA(in.HeadSHA) || in.Revision < 0 || len(in.PlanSHA) != 64 || len(in.Evidence) == 0 {
		return ErrInvalidWorkPlan
	}
	for _, text := range in.Evidence {
		if strings.TrimSpace(text) == "" || len(text) > 1800 || strings.ContainsRune(text, 0) {
			return ErrInvalidWorkPlan
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tenant, role, err := authorizedTenantTx(ctx, tx, actor, slug)
	if err != nil {
		return err
	}
	if !workPlanOwner(role) {
		return ErrForbidden
	}
	var node domain.WorkPlanItemInput
	var issueURL, assignee, provider string
	var issue int
	err = tx.QueryRow(ctx, `SELECT i.node,i.issue_url,i.issue_number,i.confirmed_assignee_id,i.provider
 FROM work_plan_items i JOIN work_plans p ON p.id=i.plan_id
 JOIN provider_installations x ON x.id=i.installation_id AND x.tenant_id=p.tenant_id AND x.active AND x.verification_state='verified'
 JOIN provider_repository_inventory inv ON inv.installation_id=i.installation_id AND inv.external_id=i.provider_repository_id AND inv.name=i.repository AND NOT inv.archived
 WHERE p.tenant_id=$1 AND p.id=$2 AND i.id=$3 AND p.state='approved' AND NOT (p.draft ? 'aggregate') AND p.plan_sha256=$4
 AND i.issue_state='published' AND i.error_code='' AND i.decision_revision=$5 AND i.confirmed_assignee_id<>''
 AND i.agent_task_id IS NULL AND work_plan_item_ready(i.id)
 AND ((i.node->>'handling'='human' AND i.confirmed_assignee_id=i.node->>'assignee_id')
 OR (i.node->>'handling'='triage' AND i.decision_handling='human' AND i.confirmed_assignee_id=i.decision_assignee_id))
 FOR UPDATE OF i`, tenant, planID, itemID, in.PlanSHA, in.Revision).Scan(&node, &issueURL, &issue, &assignee, &provider)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if len(in.Evidence) != len(node.AcceptanceCriteria) {
		return ErrInvalidWorkPlan
	}
	payload, err := json.Marshal(in)
	if err != nil {
		return err
	}
	var same bool
	err = tx.QueryRow(ctx, `SELECT item_id=$2 AND actor=$3 AND receipt=$4::jsonb FROM work_plan_human_evidence WHERE request_id=$1`, in.RequestID, itemID, actor, payload).Scan(&same)
	if err == nil {
		if !same {
			return ErrConflict
		}
		return tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var run uuid.UUID
	err = tx.QueryRow(ctx, `SELECT r.id `+agentReviewJoins+`
 JOIN review_merge_gate_decisions g ON g.run_id=r.id AND g.enabled AND g.conclusion='success' AND g.blocking_findings=0
 JOIN work_plan_items i ON i.installation_id=request.installation_id AND i.repository=request.repository
 AND i.provider=request.provider AND i.api_base_url=request.api_base_url
 WHERE request.tenant_id=$1 AND i.id=$2 AND request.review_number=$3 AND r.head_sha=$4
 AND request.current_run_id=r.id AND r.state='completed' AND j.state='succeeded'
 AND NOT EXISTS (SELECT FROM review_runs newer WHERE newer.request_id=r.request_id AND (newer.created_at,newer.id)>(r.created_at,r.id))
 FOR SHARE OF r,g`, tenant, itemID, in.Number, in.HeadSHA).Scan(&run)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	suffix := fmt.Sprintf("/issues/%d", issue)
	if !strings.HasSuffix(issueURL, suffix) {
		return ErrConflict
	}
	segment := "/pull/"
	if provider == "gitlab" {
		segment = "/merge_requests/"
	}
	link := strings.TrimSuffix(issueURL, suffix) + segment + fmt.Sprint(in.Number)
	_, err = tx.Exec(ctx, `INSERT INTO work_plan_human_evidence(request_id,item_id,review_run_id,actor,assignee_id,request_url,receipt,created_at) VALUES($1,$2,$3,$4,$5,$6,$7,clock_timestamp())`, in.RequestID, itemID, run, actor, assignee, link, payload)
	if isUniqueViolation(err) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if err = auditWorkPlan(ctx, tx, tenant, actor, planID, "human_delivery", itemID.String()+":"+run.String()+":"+in.HeadSHA); err != nil {
		return err
	}
	if err = queueWorkPlanAggregateStatus(ctx, tx, planID, "human:"+in.RequestID.String()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
