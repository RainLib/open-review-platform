package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type registeredWorkPlanRepo struct {
	domain.WorkPlanRepoRoute
	ProviderRepositoryID string `json:"provider_repository_id"`
}

func (s *PostgresStore) SaveWorkPlanAggregateGroup(ctx context.Context, actor, slug string, input domain.WorkPlanAggregateGroup) (domain.WorkPlanAggregateGroup, error) {
	if len(input.Members) < 2 || len(input.Members) > 30 || input.Parent.InstallationID == uuid.Nil {
		return input, ErrInvalidWorkPlan
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return input, err
	}
	defer tx.Rollback(ctx)
	tenant, role, err := authorizedTenantTx(ctx, tx, actor, slug)
	if err != nil {
		return input, err
	}
	if !workPlanOwner(role) {
		return input, ErrForbidden
	}
	resolve := func(r domain.WorkPlanRepoRoute) (workPlanRepo, error) {
		return resolveWorkPlanRepoTx(ctx, tx, tenant, domain.WorkPlanItemInput{InstallationID: r.InstallationID, Repository: r.Repository}, false)
	}
	parent, err := resolve(input.Parent)
	if err != nil {
		return input, err
	}
	seen := map[domain.AggregateRepository]bool{{Provider: parent.Provider, APIBaseURL: parent.APIBase, Repository: input.Parent.Repository}: true}
	registered := make([]registeredWorkPlanRepo, 0, len(input.Members))
	for _, m := range input.Members {
		repo, err := resolve(m)
		if err != nil {
			return input, err
		}
		identity := domain.AggregateRepository{Provider: repo.Provider, APIBaseURL: repo.APIBase, Repository: m.Repository}
		if seen[identity] {
			return input, ErrInvalidWorkPlan
		}
		seen[identity] = true
		registered = append(registered, registeredWorkPlanRepo{WorkPlanRepoRoute: m, ProviderRepositoryID: repo.RepositoryID})
	}
	raw, _ := json.Marshal(registered)
	if _, err = tx.Exec(ctx, `INSERT INTO work_plan_repository_groups(tenant_id,parent_installation_id,parent_repository,parent_provider_repository_id,members)
		VALUES($1,$2,$3,$4,$5) ON CONFLICT(tenant_id,parent_installation_id,parent_repository)
		DO UPDATE SET parent_provider_repository_id=excluded.parent_provider_repository_id,members=excluded.members`,
		tenant, input.Parent.InstallationID, input.Parent.Repository, parent.RepositoryID, raw); err != nil {
		return input, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO audit_events(tenant_id,actor_subject,action,target,metadata)
		VALUES($1,$2,'work_plan.aggregate_group_saved',$3,jsonb_build_object('installation_id',$4::uuid::text,'members',$5::int))`,
		tenant, actor, input.Parent.Repository, input.Parent.InstallationID, len(registered)); err != nil {
		return input, err
	}
	return input, tx.Commit(ctx)
}

func (s *PostgresStore) GetWorkPlanAggregateGroup(ctx context.Context, actor, slug string, parent domain.WorkPlanRepoRoute) (domain.WorkPlanAggregateGroup, error) {
	group := domain.WorkPlanAggregateGroup{Parent: parent, Members: []domain.WorkPlanRepoRoute{}}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return group, err
	}
	defer tx.Rollback(ctx)
	tenant, role, err := authorizedTenantTx(ctx, tx, actor, slug)
	if err != nil {
		return group, err
	}
	if !canManageAgentTasks(role) {
		return group, ErrForbidden
	}
	repository, err := resolveWorkPlanRepoTx(ctx, tx, tenant, domain.WorkPlanItemInput{InstallationID: parent.InstallationID, Repository: parent.Repository}, false)
	if err != nil {
		return group, err
	}
	list, err := loadRegisteredAggregateMembers(ctx, tx, tenant, parent, repository.RepositoryID)
	if err != nil {
		return group, err
	}
	for _, m := range list {
		member, err := resolveWorkPlanRepoTx(ctx, tx, tenant, domain.WorkPlanItemInput{InstallationID: m.InstallationID, Repository: m.Repository}, false)
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrForbidden) {
			continue
		}
		if err != nil {
			return group, err
		}
		if member.RepositoryID == m.ProviderRepositoryID {
			group.Members = append(group.Members, m.WorkPlanRepoRoute)
		}
	}
	return group, tx.Commit(ctx)
}

func loadRegisteredAggregateMembers(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, parent domain.WorkPlanRepoRoute, providerID string) ([]registeredWorkPlanRepo, error) {
	var out []registeredWorkPlanRepo
	err := tx.QueryRow(ctx, `SELECT members FROM work_plan_repository_groups WHERE tenant_id=$1 AND parent_installation_id=$2
	  AND parent_repository=$3 AND parent_provider_repository_id=$4 FOR SHARE`, tenant, parent.InstallationID, parent.Repository, providerID).Scan(&out)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return out, err
}

type workPlanAggregateParent struct {
	domain.WorkPlanAggregateSource
	InstallationID   uuid.UUID
	ProviderRepoID   string
	SnapshotRevision string
}

func resolveWorkPlanAggregateParent(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, input domain.WorkPlanAggregateInput) (workPlanAggregateParent, error) {
	var p workPlanAggregateParent
	var revision int
	var title, body string
	err := tx.QueryRow(ctx, `SELECT job.installation_id,job.provider,job.api_base_url,job.repository,job.issue_number,job.revision,job.title,job.body
		FROM provider_issue_analysis_jobs job WHERE job.id=$1 AND job.tenant_id=$2 FOR SHARE`, input.AnalysisID, tenant).
		Scan(&p.InstallationID, &p.Provider, &p.APIBaseURL, &p.Repository, &p.Number, &revision, &title, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	if revision != input.Revision {
		return p, ErrConflict
	}
	repo, err := resolveWorkPlanRepoTx(ctx, tx, tenant, domain.WorkPlanItemInput{InstallationID: p.InstallationID, Repository: p.Repository}, false)
	if err != nil {
		return p, err
	}
	p.ProviderRepoID = repo.RepositoryID
	p.URL = p.NativeIssueURL(p.Number)
	p.SnapshotRevision = domain.AgentIssueRevision(p.Provider, p.APIBaseURL, p.Repository, p.Number, title, body)
	if !p.Valid() || repo.Provider != p.Provider || repo.APIBase != p.APIBaseURL {
		return p, ErrConflict
	}
	return p, nil
}

func validateRegisteredWorkPlanMembers(ctx context.Context, tx pgx.Tx, tenant, planID uuid.UUID, p workPlanAggregateParent) error {
	registered, err := loadRegisteredAggregateMembers(ctx, tx, tenant, domain.WorkPlanRepoRoute{InstallationID: p.InstallationID, Repository: p.Repository}, p.ProviderRepoID)
	if err != nil {
		return err
	}
	allowed := make(map[registeredWorkPlanRepo]bool, len(registered))
	for _, m := range registered {
		allowed[m] = true
	}
	rows, err := tx.Query(ctx, `SELECT installation_id,repository,provider_repository_id FROM work_plan_items WHERE plan_id=$1`, planID)
	if err != nil {
		return err
	}
	defer rows.Close()
	seen := map[registeredWorkPlanRepo]bool{}
	for rows.Next() {
		var member registeredWorkPlanRepo
		if err = rows.Scan(&member.InstallationID, &member.Repository, &member.ProviderRepositoryID); err != nil {
			return err
		}
		if !allowed[member] || seen[member] {
			return ErrForbidden
		}
		seen[member] = true
	}
	return rows.Err()
}

func saveWorkPlanAggregateTx(ctx context.Context, tx pgx.Tx, tenant, planID uuid.UUID, input *domain.WorkPlanAggregateInput) error {
	if input == nil {
		return nil
	}
	p, err := resolveWorkPlanAggregateParent(ctx, tx, tenant, *input)
	if err != nil {
		return err
	}
	if err = validateRegisteredWorkPlanMembers(ctx, tx, tenant, planID, p); err != nil {
		return err
	}
	raw, _ := json.Marshal(p.WorkPlanAggregateSource)
	_, err = tx.Exec(ctx, `INSERT INTO work_plan_aggregates(plan_id,analysis_id,analysis_revision,source_revision,installation_id,provider_repository_id,source)
		VALUES($1,$2,$3,$4,$5,$6,$7)`, planID, input.AnalysisID, input.Revision, p.SnapshotRevision, p.InstallationID, p.ProviderRepoID, raw)
	if isUniqueViolation(err) {
		return ErrConflict
	}
	return err
}

func validateWorkPlanAggregateApproval(ctx context.Context, tx pgx.Tx, tenant, planID uuid.UUID, input *domain.WorkPlanAggregateInput) error {
	if input == nil {
		return nil
	}
	p, err := resolveWorkPlanAggregateParent(ctx, tx, tenant, *input)
	if err != nil {
		return err
	}
	var same, sameExecutor bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM work_plan_aggregates WHERE plan_id=$1 AND analysis_id=$2 AND analysis_revision=$3
		AND source_revision=$4 AND installation_id=$5 AND provider_repository_id=$6), (
		SELECT count(DISTINCT policy.executor_profile)=1 FROM work_plan_items i JOIN agent_task_policies policy
		ON policy.tenant_id=$7 AND policy.provider=i.provider AND policy.api_base_url=i.api_base_url AND policy.repository=i.repository
		WHERE i.plan_id=$1)`, planID, input.AnalysisID, input.Revision, p.SnapshotRevision, p.InstallationID, p.ProviderRepoID, tenant).Scan(&same, &sameExecutor); err != nil {
		return err
	}
	if !same {
		return ErrConflict
	}
	if !sameExecutor {
		return fmt.Errorf("%w: aggregate members must use the same executor profile", ErrInvalidWorkPlan)
	}
	return validateRegisteredWorkPlanMembers(ctx, tx, tenant, planID, p)
}

type aggregateQueryer interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

func loadAgentAggregateBinding(ctx context.Context, q aggregateQueryer, taskID uuid.UUID) (*domain.AgentAggregateBinding, error) {
	var b domain.AgentAggregateBinding
	var expected int
	err := q.QueryRow(ctx, `SELECT p.id,p.plan_sha256,a.source,own.item_key,jsonb_array_length(p.draft->'items') FROM work_plan_items own
		JOIN work_plan_aggregates a ON a.plan_id=own.plan_id JOIN work_plans p ON p.id=a.plan_id
		WHERE own.agent_task_id=$1 AND p.state='approved'`, taskID).Scan(&b.PlanID, &b.PlanSHA, &b.Parent, &b.Role, &expected)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `SELECT i.item_key,t.id,i.provider,i.api_base_url,i.repository,t.source_base_sha,plan.id,plan.revision,plan.plan_sha256,i.issue_number
		FROM work_plan_items i JOIN agent_tasks t ON t.id=i.agent_task_id
		JOIN LATERAL(SELECT id,revision,plan_sha256,state FROM agent_task_plans WHERE task_id=t.id ORDER BY revision DESC LIMIT 1) plan ON plan.state='approved'
		WHERE i.plan_id=$1 ORDER BY i.item_key COLLATE "C"`, b.PlanID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var m domain.AgentAggregateMember
		var number int
		if err = rows.Scan(&m.Key, &m.TaskID, &m.Provider, &m.APIBaseURL, &m.Repository, &m.BaseSHA, &m.PlanID, &m.PlanRevision, &m.PlanSHA, &number); err != nil {
			return nil, err
		}
		m.IssueURL = m.NativeIssueURL(number)
		b.Members = append(b.Members, m)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(b.Members) != expected {
		return nil, ErrInvalidAgentTask
	}
	return &b, nil
}

func recordAgentAggregateProofTx(ctx context.Context, tx pgx.Tx, attempt domain.AgentTaskAttempt, event domain.AgentTaskAdapterEvent) error {
	b, err := loadAgentAggregateBinding(ctx, tx, attempt.TaskID)
	if err != nil {
		return err
	}
	if b == nil {
		if event.AggregateProof != nil {
			return ErrInvalidAgentTask
		}
		return nil
	}
	if event.Kind == "completed" {
		var present bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM work_plan_aggregate_attempt_proofs WHERE attempt_id=$1 AND plan_id=$2)`,
			attempt.ID, b.PlanID).Scan(&present)
		if err == nil && !present {
			return ErrInvalidAgentTask
		}
		return err
	}
	proof := event.AggregateProof
	if proof == nil || !proof.Valid() || proof.GroupSHA != b.GroupSHA() || len(proof.Heads) != len(b.Members) {
		return ErrInvalidAgentTask
	}
	for i, member := range b.Members {
		head := proof.Heads[i]
		if member.Key != head.Key || (member.Key == b.Role &&
			(head.AttemptID != attempt.ID || head.HeadSHA != event.HeadSHA || head.PatchSHA != event.PatchSHA256)) {
			return ErrInvalidAgentTask
		}
		var eligible bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM agent_task_attempts a JOIN agent_task_plans plan ON plan.id=a.plan_id
			WHERE a.id=$1 AND a.task_id=$2 AND plan.id=$3 AND a.adapter_started_at IS NOT NULL
			AND ((a.state='running' AND a.locked_until>=now())
			  OR (a.state='succeeded' AND a.head_sha=$4 AND a.patch_sha256=$5)))`,
			head.AttemptID, member.TaskID, member.PlanID, head.HeadSHA, head.PatchSHA).Scan(&eligible)
		if err != nil {
			return err
		}
		if !eligible {
			return ErrInvalidAgentTask
		}
	}
	raw, _ := json.Marshal(proof)
	digest := proof.SHA256()
	if _, err = tx.Exec(ctx, `INSERT INTO work_plan_aggregate_proofs(plan_id,proof_sha,evidence) VALUES($1,$2,$3)
		ON CONFLICT DO NOTHING`, b.PlanID, digest, raw); err != nil {
		return err
	}
	var bound string
	err = tx.QueryRow(ctx, `INSERT INTO work_plan_aggregate_attempt_proofs(attempt_id,plan_id,proof_sha) VALUES($1,$2,$3)
		ON CONFLICT(attempt_id) DO UPDATE SET attempt_id=excluded.attempt_id RETURNING proof_sha`, attempt.ID, b.PlanID, digest).Scan(&bound)
	if err == nil && bound != digest {
		return ErrInvalidAgentTask
	}
	return err
}
