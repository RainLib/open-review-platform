package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type ConsoleNoteInput struct {
	Event    int64     `json:"event,string"`
	Revision int       `json:"revision"`
	Request  uuid.UUID `json:"request_id"`
	Text     string    `json:"text"`
}

func (s *PostgresStore) AddConsoleNote(ctx context.Context, actor, slug string, id uuid.UUID, in ConsoleNoteInput) error {
	text := strings.TrimSpace(in.Text)
	if in.Event <= 0 || in.Request == uuid.Nil || text == "" || len(text) > 2000 || strings.ContainsRune(text, 0) {
		return ErrInvalidAgentTask
	}
	tag, err := s.pool.Exec(ctx, `WITH current_duty AS (
 SELECT d.latest FROM agent_tasks t JOIN tenants o ON o.id=t.tenant_id JOIN memberships m ON m.tenant_id=o.id
 JOIN agent_duties d ON d.task_id=t.id
 WHERE o.slug=$1 AND m.subject=$2 AND m.active AND t.id=$3 AND t.revision=$4 AND d.latest=$5
 AND $2 IN (d.binding->>'assignee',d.binding->>'handler')
 AND d.binding=agent_duty_binding(agent_task_routing(t)) FOR UPDATE OF t,d)
 INSERT INTO agent_console_notes(event_seq,actor,request_id,body) SELECT latest,$2,$6,$7 FROM current_duty
 ON CONFLICT(event_seq,actor,request_id) DO UPDATE SET body=excluded.body WHERE agent_console_notes.body=excluded.body`, slug, actor, id, in.Revision, in.Event, in.Request, text)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrInvalidAgentTask
	}
	return nil
}

type PoolNode struct {
	Policy            uuid.UUID  `json:"policy"`
	Installation      uuid.UUID  `json:"installation"`
	Repository        string     `json:"repository"`
	Node              string     `json:"node"`
	Run               string     `json:"run"`
	State             string     `json:"state"`
	Active            int        `json:"active"`
	Capacity          int        `json:"capacity"`
	EffectiveCapacity int        `json:"effective_capacity"`
	Pressure          *int       `json:"pressure,omitempty"`
	Threads           *int       `json:"threads,omitempty"`
	Processes         *int       `json:"processes,omitempty"`
	Waiting           *int       `json:"waiting,omitempty"`
	Tests             *int       `json:"tests,omitempty"`
	RPM               *int       `json:"rpm,omitempty"`
	CPU               *int       `json:"cpu,omitempty"`
	Heartbeat         *time.Time `json:"heartbeat,omitempty"`
	Pending           string     `json:"pending,omitempty"`
}
type PoolCommand struct {
	Policy       uuid.UUID `json:"policy"`
	Installation uuid.UUID `json:"installation"`
	Node         string    `json:"node"`
	Run          string    `json:"run"`
	Action       string    `json:"action"`
}

const poolScope = ` FROM orca_pool_reports r JOIN agent_task_policies p ON p.id=r.policy_id
 JOIN provider_installations i ON i.id=r.installation_id AND i.tenant_id=p.tenant_id AND i.active
 AND i.provider=p.provider AND i.api_base_url=p.api_base_url
 JOIN tenants o ON o.id=p.tenant_id JOIN memberships m ON m.tenant_id=o.id
 CROSS JOIN LATERAL jsonb_array_elements(NULLIF(r.report->'Nodes','null')) n
 WHERE o.slug=$1 AND m.subject=$2 AND m.active AND m.role IN ('owner','admin') `

func (s *PostgresStore) ConsoleNodes(ctx context.Context, actor, slug string) ([]PoolNode, error) {
	_, role, err := s.authorizedTenant(ctx, actor, slug)
	if err != nil {
		return nil, err
	}
	if role != "owner" && role != "admin" {
		return nil, ErrForbidden
	}
	rows, err := s.pool.Query(ctx, `SELECT p.id,i.id,p.repository,n->>'Name',n->>'Run',
 CASE WHEN r.updated_at<=now()-interval '30 seconds' THEN 'stale' ELSE n->>'State' END,
 greatest((n->>'Active')::int,(n->'Metrics'->>'active')::int),(n->>'Capacity')::int,
 coalesce(nullif((n->>'EffectiveCapacity')::int,0),(n->>'Capacity')::int),
 CASE WHEN n->'Metrics' IS NOT NULL THEN (n->>'Pressure')::int END,
 (n->'Metrics'->>'threads')::int,(n->'Metrics'->>'processes')::int,
 (n->'Metrics'->>'waiting')::int,(n->'Metrics'->>'tests')::int,(n->'Metrics'->>'rpm')::int,
 (n->'Metrics'->>'cpu_percent')::int,(n->>'HeartbeatAt')::timestamptz,
 coalesce((SELECT c.action FROM orca_pool_commands c WHERE c.policy_id=p.id AND c.installation_id=i.id AND c.node=n->>'Name' AND c.run_id=n->>'Run' AND c.applied_at IS NULL AND c.requested_at>now()-interval '1 minute' ORDER BY c.requested_at DESC LIMIT 1),'')`+poolScope+` ORDER BY p.repository,p.id,n->>'Name'`, slug, actor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []PoolNode{}
	for rows.Next() {
		var n PoolNode
		if err = rows.Scan(&n.Policy, &n.Installation, &n.Repository, &n.Node, &n.Run, &n.State, &n.Active, &n.Capacity, &n.EffectiveCapacity, &n.Pressure, &n.Threads, &n.Processes, &n.Waiting, &n.Tests, &n.RPM, &n.CPU, &n.Heartbeat, &n.Pending); err != nil {
			return nil, err
		}
		items = append(items, n)
	}
	return items, rows.Err()
}

// Only enqueue requests. The delivery host independently rechecks membership and Run.
func (s *PostgresStore) QueuePoolCommand(ctx context.Context, actor, slug string, c PoolCommand) error {
	if c.Node == "" || c.Run == "" || (c.Action != "drain" && c.Action != "pause") {
		return ErrInvalidAgentTask
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var id uuid.UUID
	err = tx.QueryRow(ctx, `SELECT p.id`+poolScope+` AND p.id=$3 AND i.id=$4 AND n->>'Name'=$5 AND n->>'Run'=$6 AND r.updated_at>now()-interval '30 seconds' FOR UPDATE OF r FOR SHARE OF m`, slug, actor, c.Policy, c.Installation, c.Node, c.Run).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrInvalidAgentTask
	}
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO orca_pool_commands(policy_id,installation_id,node,run_id,action,actor)
 SELECT $1,$2,$3,$4,$5,$6 WHERE NOT EXISTS(SELECT FROM orca_pool_commands WHERE policy_id=$1 AND installation_id=$2 AND node=$3 AND run_id=$4 AND applied_at IS NULL AND requested_at>now()-interval '1 minute')`, id, c.Installation, c.Node, c.Run, c.Action, actor)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrInvalidAgentTask
	}
	return tx.Commit(ctx)
}
