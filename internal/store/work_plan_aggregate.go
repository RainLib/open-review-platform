package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type registeredWorkPlanRepo struct {
	domain.WorkPlanRepoRoute
	ProviderRepositoryID string `json:"provider_repository_id"`
}

func (s *PostgresStore) SaveWorkPlanAggregateGroup(ctx context.Context, actor, slug string, input domain.WorkPlanAggregateGroup) (domain.WorkPlanAggregateGroup, error) {
	if len(input.PlannerLabel) > 100 || strings.TrimSpace(input.PlannerLabel) != input.PlannerLabel || strings.ContainsAny(input.PlannerLabel, "\r\n\x00") {
		return input, ErrInvalidWorkPlan
	}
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
	if err = tx.QueryRow(ctx, `INSERT INTO work_plan_repository_groups(tenant_id,parent_installation_id,parent_repository,parent_provider_repository_id,members,planner_label)
		VALUES($1,$2,$3,$4,$5,coalesce(nullif($6,''),'openreview:plan')) ON CONFLICT(tenant_id,parent_installation_id,parent_repository)
		DO UPDATE SET parent_provider_repository_id=excluded.parent_provider_repository_id,members=excluded.members,
        planner_label=coalesce(nullif($6,''),work_plan_repository_groups.planner_label)
        RETURNING planner_label`,
		tenant, input.Parent.InstallationID, input.Parent.Repository, parent.RepositoryID, raw, input.PlannerLabel).Scan(&input.PlannerLabel); err != nil {
		return input, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO audit_events(tenant_id,actor_subject,action,target,metadata)
		VALUES($1,$2,'work_plan.aggregate_group_saved',$3,jsonb_build_object('installation_id',$4::uuid::text,'members',$5::int,'planner_label',$6::text))`,
		tenant, actor, input.Parent.Repository, input.Parent.InstallationID, len(registered), input.PlannerLabel); err != nil {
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
	list, label, err := loadRegisteredAggregateMembers(ctx, tx, tenant, parent, repository.RepositoryID)
	if err != nil {
		return group, err
	}
	group.PlannerLabel = label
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

func loadRegisteredAggregateMembers(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, parent domain.WorkPlanRepoRoute, providerID string) ([]registeredWorkPlanRepo, string, error) {
	var label string
	var out []registeredWorkPlanRepo
	err := tx.QueryRow(ctx, `SELECT members,planner_label FROM work_plan_repository_groups WHERE tenant_id=$1 AND parent_installation_id=$2
	  AND parent_repository=$3 AND parent_provider_repository_id=$4 FOR SHARE`, tenant, parent.InstallationID, parent.Repository, providerID).Scan(&out, &label)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	return out, label, err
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
	registered, _, err := loadRegisteredAggregateMembers(ctx, tx, tenant, domain.WorkPlanRepoRoute{InstallationID: p.InstallationID, Repository: p.Repository}, p.ProviderRepoID)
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
	var same bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM work_plan_aggregates WHERE plan_id=$1 AND analysis_id=$2 AND analysis_revision=$3
		AND source_revision=$4 AND installation_id=$5 AND provider_repository_id=$6)`, planID, input.AnalysisID, input.Revision,
		p.SnapshotRevision, p.InstallationID, p.ProviderRepoID).Scan(&same); err != nil {
		return err
	}
	if !same {
		return ErrConflict
	}
	return validateRegisteredWorkPlanMembers(ctx, tx, tenant, planID, p)
}

// Parent Issues are link and status metadata only. Resolve them from the
// approved ledger, never from editable Issue text or a provider callback.
func (s *PostgresStore) loadWorkPlanParent(ctx context.Context, task domain.AgentTask) (*domain.WorkPlanAggregateSource, error) {
	var parent domain.WorkPlanAggregateSource
	err := s.pool.QueryRow(ctx, `SELECT a.source
		FROM work_plan_aggregates a JOIN work_plans p ON p.id=a.plan_id
		JOIN work_plan_items i ON i.plan_id=p.id
		JOIN agent_tasks root ON root.id=i.agent_task_id AND root.tenant_id=p.tenant_id
		WHERE root.tenant_id=$1 AND root.execution_branch=$2 AND p.state='approved' AND p.draft ? 'parent_issue'`,
		task.TenantID, task.ExecutionBranch).Scan(&parent)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !parent.Valid() {
		return nil, ErrInvalidAgentTask
	}
	return &parent, nil
}

func plannerOwnsIssueTx(ctx context.Context, tx pgx.Tx, inst domain.Installation, repository string, labels []string) (bool, error) {
	if len(labels) == 0 {
		return false, nil
	}
	var parent bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM work_plan_repository_groups
 WHERE tenant_id=$1 AND parent_installation_id=$2 AND parent_repository=$3 AND planner_label=ANY($4::text[]))`,
		inst.TenantID, inst.ID, repository, labels).Scan(&parent)
	return parent, err
}

func (s *PostgresStore) ConfigureParentReader(read func(context.Context, domain.ReviewJob, string, string) error) {
	s.parentReader = read
}

func (s *PostgresStore) verifyParent(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if s.parentReader == nil {
		return nil
	} // embedded/offline stores do not have a provider
	var j domain.ReviewJob
	var revision, label, scope string
	err := tx.QueryRow(ctx, `SELECT x.tenant_id,x.id,x.external_id,x.credential_ref,x.provider,x.api_base_url,x.repository_scope,b.repository,b.issue_number,a.source_revision,g.planner_label
 FROM work_plan_aggregates a JOIN work_plans p ON p.id=a.plan_id
 LEFT JOIN provider_issue_analysis_jobs b ON b.id=a.analysis_id AND b.revision=a.analysis_revision AND b.tenant_id=p.tenant_id AND b.installation_id=a.installation_id
 LEFT JOIN provider_installations x ON x.id=b.installation_id AND x.tenant_id=p.tenant_id AND x.active AND x.verification_state='verified'
 LEFT JOIN work_plan_repository_groups g ON g.tenant_id=p.tenant_id AND g.parent_installation_id=x.id AND g.parent_repository=b.repository AND g.parent_provider_repository_id=a.provider_repository_id
 WHERE a.plan_id=$1`, id).Scan(&j.TenantID, &j.InstallationID, &j.InstallationExternalID, &j.CredentialRef, &j.Provider, &j.APIBaseURL, &scope, &j.Repository, &j.ReviewNumber, &revision, &label)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil || !repositoryScopeAllows(scope, j.Repository) {
		return ErrConflict
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if s.parentReader(ctx, j, revision, label) != nil {
		return ErrConflict
	}
	return nil
}
