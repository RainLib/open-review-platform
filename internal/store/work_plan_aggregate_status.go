package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func queueWorkPlanAggregateStatus(ctx context.Context, tx pgx.Tx, planID uuid.UUID, signal string) error {
	_, err := tx.Exec(ctx, `INSERT INTO outbox_messages(aggregate_type,aggregate_id,topic,dedupe_key,payload)
		SELECT 'work_plan',a.plan_id,$2,'aggregate-status:'||a.plan_id::text||':'||$3::text,jsonb_build_object('plan_id',a.plan_id::text)
		FROM work_plan_aggregates a JOIN work_plans p ON p.id=a.plan_id WHERE a.plan_id=$1 AND p.draft ? 'parent_issue'
		ON CONFLICT(dedupe_key) DO NOTHING`, planID, domain.WorkPlanAggregateStatusTopic, signal)
	return err
}

func queueAggregateStatusForTask(ctx context.Context, tx pgx.Tx, task domain.AgentTask, signal string) error {
	_, err := tx.Exec(ctx, `INSERT INTO outbox_messages(aggregate_type,aggregate_id,topic,dedupe_key,payload)
		SELECT 'work_plan',a.plan_id,$3,'aggregate-status:'||a.plan_id::text||':'||$4::text,jsonb_build_object('plan_id',a.plan_id::text)
		FROM work_plan_aggregates a JOIN work_plans p ON p.id=a.plan_id JOIN work_plan_items i ON i.plan_id=a.plan_id
		JOIN agent_tasks root ON root.id=i.agent_task_id
		WHERE root.tenant_id=$1 AND root.execution_branch=$2 AND p.draft ? 'parent_issue' ON CONFLICT(dedupe_key) DO NOTHING`,
		task.TenantID, task.ExecutionBranch, domain.WorkPlanAggregateStatusTopic, signal)
	return err
}

type WorkPlanAggregateStatusWriter func(context.Context, domain.WorkPlanAggregateStatus) error

// Replay always derives the newest roll-up; it never overwrites the
// parent Issue description or changes its open/closed state.
func (s *PostgresStore) PublishWorkPlanAggregateStatus(ctx context.Context, id uuid.UUID, write WorkPlanAggregateStatusWriter) error {
	if id == uuid.Nil || write == nil {
		return ErrInvalidWorkPlan
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var parent domain.WorkPlanAggregateSource
	var tenant, installation uuid.UUID
	var providerID, actor, lastDigest string
	var version int
	var approvedAt time.Time
	err = tx.QueryRow(ctx, `SELECT a.source,p.tenant_id,a.installation_id,a.provider_repository_id,p.approved_by,p.approved_at,a.status_sha,a.status_version
		FROM work_plan_aggregates a JOIN work_plans p ON p.id=a.plan_id WHERE a.plan_id=$1 AND p.state='approved'
		AND p.draft ? 'parent_issue' FOR NO KEY UPDATE OF a`, id).
		Scan(&parent, &tenant, &installation, &providerID, &actor, &approvedAt, &lastDigest, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var role string
	err = tx.QueryRow(ctx, `SELECT role FROM memberships WHERE tenant_id=$1 AND subject=$2 AND active FOR SHARE`, tenant, actor).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !parent.Valid() || !workPlanOwner(role) {
		return nil
	}
	repo, err := resolveWorkPlanRepoTx(ctx, tx, tenant, domain.WorkPlanItemInput{InstallationID: installation, Repository: parent.Repository}, false)
	if errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if repo.RepositoryID != providerID || repo.Provider != parent.Provider || repo.APIBase != parent.APIBaseURL {
		return nil
	}

	status := domain.WorkPlanAggregateStatus{Parent: parent, Comment: domain.InteractionResponse{
		TenantID: tenant, Provider: parent.Provider, APIBaseURL: parent.APIBaseURL, InstallationExternalID: repo.ExternalID,
		CredentialRef: repo.CredentialRef, Repository: parent.Repository, ResourceKind: "issue", ReviewNumber: parent.Number,
		Reaction: domain.InteractionReactionNone, Marker: "open-review-platform:aggregate-work-plan:" + id.String(),
		StatusVersion: version + 1, MarkerSince: approvedAt,
	}}
	status.Comment.Body, status.Children, err = aggregateStatusBody(ctx, tx, id)
	if err != nil {
		return err
	}
	raw := sha256.Sum256([]byte(status.Comment.Body))
	digest := hex.EncodeToString(raw[:])
	if lastDigest == digest {
		return nil
	}
	providerCtx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	if err = write(providerCtx, status); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE work_plan_aggregates SET status_sha=$2,status_version=$3 WHERE plan_id=$1`, id, digest, version+1); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func aggregateStatusBody(ctx context.Context, tx pgx.Tx, id uuid.UUID) (string, []domain.WorkPlanAggregateSource, error) {
	body := &strings.Builder{}
	fmt.Fprintf(body, "### Aggregate work plan\n\nPlan `%s`\n\n", id)
	rows, err := tx.Query(ctx, `SELECT i.item_key,i.provider,i.api_base_url,i.repository,COALESCE(i.issue_number,0),
		i.issue_state,i.error_code,COALESCE(latest.state,''),COALESCE(draft.pull_request_url,''),COALESCE(draft.head_sha,''),
		work_plan_item_accepted(i.id),COALESCE(a.state,''),COALESCE(h.request_url,''),COALESCE(h.receipt->>'head_sha',''),COALESCE(h.current_review,false), COALESCE(NULLIF(i.decision_handling,''),i.node->>'handling',''),coalesce(l.provider_sha,x.result_sha,'')
		FROM work_plan_items i LEFT JOIN work_plan_human_current h ON h.item_id=i.id LEFT JOIN agent_tasks root ON root.id=i.agent_task_id
		LEFT JOIN LATERAL (SELECT id,state FROM agent_tasks WHERE tenant_id=root.tenant_id AND execution_branch=root.execution_branch
			ORDER BY created_at DESC,id DESC LIMIT 1) latest ON TRUE
		LEFT JOIN LATERAL (SELECT att.pull_request_url,att.head_sha FROM agent_task_attempts att JOIN agent_tasks t ON t.id=att.task_id
			WHERE t.tenant_id=root.tenant_id AND t.execution_branch=root.execution_branch AND att.state='succeeded' AND att.pull_request_url<>''
			ORDER BY att.finished_at DESC,att.id DESC LIMIT 1) draft ON TRUE
		LEFT JOIN agent_task_acceptances a ON a.task_id=latest.id
 LEFT JOIN agent_merge_ledger l ON l.attempt_id=a.attempt_id AND l.head_sha=draft.head_sha AND l.state='merged'
 LEFT JOIN agent_merge_previews x ON x.attempt_id=a.attempt_id AND x.authority->>'HeadSHA'=draft.head_sha AND x.outcome='merged'
		WHERE i.plan_id=$1 ORDER BY i.position`, id)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	var children []domain.WorkPlanAggregateSource
	heads := map[string]string{}
	for rows.Next() {
		var key, issueState, errorCode, taskState, draftURL, head, acceptance string
		var child domain.WorkPlanAggregateSource
		var accepted, current bool
		var link, manualSHA, handling, merged string
		if err = rows.Scan(&key, &child.Provider, &child.APIBaseURL, &child.Repository, &child.Number,
			&issueState, &errorCode, &taskState, &draftURL, &head, &accepted, &acceptance, &link, &manualSHA, &current, &handling, &merged); err != nil {
			return "", nil, err
		}
		fmt.Fprintf(body, "- `%s`", key)
		child.URL = child.NativeIssueURL(child.Number)
		if child.Valid() {
			children = append(children, child)
			fmt.Fprintf(body, " · [Issue #%d](%s)", child.Number, child.URL)
		} else {
			fmt.Fprintf(body, " · Issue %s", safeAgentTaskCommentText(issueState))
		}
		switch {
		case handling == "human" && link != "" && validAgentHeadSHA(manualSHA):
			fmt.Fprintf(body, " · [Human PR/MR](%s) at `%s`", link, manualSHA)
			if current {
				body.WriteString(" · Manual evidence recorded")
			} else {
				body.WriteString(" · Manual evidence needs refresh")
			}
		case handling == "human" && errorCode == "":
			body.WriteString(" · Waiting for human delivery evidence")
		case handling == "returned":
			body.WriteString(" · Returned for clarification")
		case handling == "triage":
			body.WriteString(" · Waiting for routing")
		case accepted:
			body.WriteString(" · Accepted")
		case acceptance == "accepted":
			body.WriteString(" · Acceptance evidence needs refresh")
		case acceptance != "":
			fmt.Fprintf(body, " · %s", safeAgentTaskCommentText(acceptance))
		case taskState != "":
			fmt.Fprintf(body, " · %s", safeAgentTaskCommentText(taskState))
		case errorCode != "":
			fmt.Fprintf(body, " · %s", safeAgentTaskCommentText(errorCode))
		}
		if draftURL != "" && validAgentHeadSHA(head) {
			heads[key] = head
			if validAgentHeadSHA(merged) {
				fmt.Fprintf(body, " · [PR/MR](%s) at `%s` · Merged `%s`", draftURL, head, merged)
			} else {
				fmt.Fprintf(body, " · [Draft PR/MR](%s) at `%s`", draftURL, head)
			}
		}
		body.WriteByte('\n')
	}
	if err = rows.Err(); err != nil {
		return "", nil, err
	}
	var proof domain.AgentAggregateProof
	err = tx.QueryRow(ctx, `SELECT evidence FROM work_plan_aggregate_proofs WHERE plan_id=$1 ORDER BY created_at DESC,proof_sha DESC LIMIT 1`, id).Scan(&proof)
	if err == nil && proof.Valid() {
		fmt.Fprintf(body, "\nJoint test receipt `%s` covers the following commits:\n", proof.SHA256())
		matching := len(heads) == len(proof.Heads)
		for _, h := range proof.Heads {
			matching = matching && heads[h.Key] == h.HeadSHA
			fmt.Fprintf(body, "- `%s` at `%s`\n", h.Key, h.HeadSHA)
		}
		if !matching {
			body.WriteString("\nThis receipt is not evidence for a different or undelivered commit set.\n")
		}
	} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", nil, err
	}
	body.WriteString("\nIndividual review and human acceptance remain separate. No Issue was closed and no merge or deployment was performed.")
	return body.String(), children, nil
}
