package main

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/RainLib/open-review-platform/internal/orcafleet"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// A trusted delivery host owns its private exchange. Consoles on other
// machines can request a pause/drain only against a fresh matching Run.
func (o operator) publish(ctx context.Context, q *orcafleet.Queue) error {
	tx, e := o.db.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	r := q.Route()
	var id string
	if e = tx.QueryRow(ctx, "SELECT p.id::text"+scopeSQL+" FOR SHARE OF p", o.tenant, r.Installation, r.Provider, r.APIBase, r.Name).Scan(&id); e != nil {
		return e
	}
	var cmd uuid.UUID
	var action, node, run string
	e = tx.QueryRow(ctx, `SELECT c.id,c.action,c.node,c.run_id FROM orca_pool_commands c JOIN memberships m ON m.subject=c.actor AND m.tenant_id=$3 AND m.active AND m.role IN ('owner','admin')
 WHERE c.policy_id=$1 AND c.installation_id=$2 AND c.applied_at IS NULL AND c.requested_at>now()-interval '1 minute' ORDER BY c.requested_at LIMIT 1 FOR UPDATE OF c SKIP LOCKED`, id, r.Installation, o.tenant).Scan(&cmd, &action, &node, &run)
	if e == nil {
		n, e := q.NodeQueue(node)
		if e == nil && n.Route().Run == run {
			if action == "pause" {
				e = n.Pause()
			} else {
				e = n.Drain()
			}
			if e != nil {
				return e
			}
			if _, e = tx.Exec(ctx, "UPDATE orca_pool_commands SET applied_at=now() WHERE id=$1", cmd); e != nil {
				return e
			}
		}
	} else if !errors.Is(e, pgx.ErrNoRows) {
		return e
	}
	report, e := q.Snapshot()
	if e != nil {
		return e
	}
	_, e = tx.Exec(ctx, `INSERT INTO orca_pool_reports(policy_id,installation_id,report) VALUES($1,$2,$3)
 ON CONFLICT(policy_id) DO UPDATE SET report=excluded.report,installation_id=excluded.installation_id,updated_at=now()`, id, r.Installation, report)
	if e != nil {
		return e
	}
	return tx.Commit(ctx)
}

func (o operator) collectReports() {
	for {
		for _, q := range o.pools {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			if e := o.publish(ctx, q); e != nil {
				log.Printf("publish pool: %v", e)
			}
			cancel()
		}
		time.Sleep(5 * time.Second)
	}
}

func (o operator) remote(ctx context.Context, tx pgx.Tx) ([]panel, error) {
	rows, e := tx.Query(ctx, `SELECT p.id::text,p.repository,p.provider,r.report,r.updated_at<now()-interval '30 seconds',i.policy_id IS NOT NULL,coalesce(i.shadow,false),coalesce(i.reconcile,false),coalesce(i.failures,0),coalesce(i.page_index,1),r.installation_id::text
 FROM orca_pool_reports r JOIN agent_task_policies p ON p.id=r.policy_id JOIN provider_installations x ON x.id=r.installation_id AND x.tenant_id=p.tenant_id AND x.provider=p.provider AND x.api_base_url=p.api_base_url AND x.active
 LEFT JOIN agent_issue_intake i ON i.policy_id=p.id
 WHERE p.tenant_id=$1 ORDER BY p.repository,p.id`, o.tenant)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var panels []panel
	for rows.Next() {
		p := panel{Index: -1}
		if e = rows.Scan(&p.ID, &p.Repo, &p.Provider, &p.Report, &p.Stale, &p.Configured, &p.Shadow, &p.Scan, &p.Failures, &p.Page, &p.Installation); e != nil {
			return nil, e
		}
		if p.Stale {
			for i := range p.Report.Nodes {
				p.Report.Nodes[i].State = "stale"
			}
		}
		panels = append(panels, p)
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	for i, p := range panels {
		if e = o.history(ctx, tx, &panels[i], p.Installation, p.Repo); e != nil {
			return nil, e
		}
	}
	return panels, nil
}
