package store

import (
	"context"
	"encoding/json"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/skillset"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// PlannerSkills resolves the admitted catalog against one inventory and policy
// snapshot. Never accept a provider address or a branch from the requirement.
func (s *PostgresStore) PlannerSkills(ctx context.Context, actor, slug string, repositories []skillset.PlannerRepository) ([]skillset.PlannerContext, error) {
	if len(repositories) == 0 || len(repositories) > 100 {
		return nil, ErrSkillPolicy
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	tenant, role, err := authorizedTenantTx(ctx, tx, actor, slug)
	if err != nil {
		return nil, err
	}
	if !canManageAgentTasks(role) {
		return nil, ErrForbidden
	}
	if e := allowUnstartedAttempt(ctx, tx, tenant); e != nil {
		return nil, ErrConflict
	}
	var boundary plannerBoundary
	seen := map[skillset.PlannerRepository]bool{}
	out := make([]skillset.PlannerContext, 0, len(repositories))
	size := 1
	for _, repo := range repositories {
		if seen[repo] {
			return nil, ErrSkillPolicy
		}
		seen[repo] = true
		r, err := resolveWorkPlanRepoTx(ctx, tx, tenant, domain.WorkPlanItemInput{InstallationID: repo.InstallationID, Repository: repo.Repository}, false)
		if err != nil {
			return nil, err
		}
		if err := boundary.check(ctx, tx, tenant, repo.Repository, r); err != nil {
			return nil, err
		}
		item, err := plannerContextTx(ctx, tx, tenant, repo, r)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(item)
		if err != nil {
			return nil, err
		}
		size += len(raw) + 1
		if size > skillset.MaxPlannerBytes {
			return nil, ErrSkillPolicy
		}
		out = append(out, item)
	}
	return out, tx.Commit(ctx)
}

func plannerContextTx(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, repo skillset.PlannerRepository, r workPlanRepo) (skillset.PlannerContext, error) {
	item := skillset.PlannerContext{PlannerRepository: repo}
	err := tx.QueryRow(ctx, `SELECT coalesce(default_branch,'') FROM provider_repository_inventory WHERE installation_id=$1 AND name=$2 AND NOT archived`, repo.InstallationID, repo.Repository).Scan(&item.Branch)
	if err != nil {
		return item, err
	}
	if item.Branch == "" {
		var scoped bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM policy_skill_bindings WHERE tenant_id=$1 AND active AND stage='plan' AND branch<>'' AND (repository='' OR (provider=$2 AND api_base_url=$3 AND repository=$4)))`, tenant, r.Provider, r.APIBase, repo.Repository).Scan(&scoped)
		if err != nil {
			return item, err
		}
		if scoped {
			return item, ErrConflict
		}
	}
	scope := domain.ReviewConfigScope{Kind: domain.ReviewConfigRepositoryScope, Provider: r.Provider, APIBaseURL: r.APIBase, Ref: repo.Repository}
	refs, err := stageSkillRefs(ctx, tx, tenant, scope, item.Branch, "plan", 0)
	if err != nil {
		return item, err
	}
	item.Materials, item.Skipped, err = readMaterials(ctx, tx, tenant, refs)
	if err != nil {
		return item, err
	}

	return item, nil
}

func checkPlannerEvidence(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, node domain.WorkPlanItemInput, r workPlanRepo) error {
	item, err := plannerContextTx(ctx, tx, tenant, skillset.PlannerRepository{InstallationID: node.InstallationID, Repository: node.Repository}, r)
	if err != nil {
		return err
	}
	if len(skillset.Missing(item.Materials.Refs(), "plan", node.Description)) > 0 {
		return ErrInvalidWorkPlan
	}
	return nil
}

type plannerBoundary struct {
	name string
	seen bool
}

func (b *plannerBoundary) check(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, repository string, r workPlanRepo) error {
	var name string
	err := tx.QueryRow(ctx, `SELECT coalesce((SELECT planner_domain FROM agent_task_policies
 WHERE tenant_id=$1 AND provider=$2 AND api_base_url=$3 AND repository=$4 FOR SHARE),'')`, tenant, r.Provider, r.APIBase, repository).Scan(&name)
	if err != nil {
		return err
	}
	if b.seen && b.name != name {
		return ErrConflict
	}
	b.name, b.seen = name, true
	return nil
}
