// Local operator console. No worker, provider or publishing credentials.
package main

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"html/template"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/RainLib/open-review-platform/internal/orcafleet"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed dashboard.html
var dashboard string
var view = template.Must(template.New("dashboard").Parse(dashboard))

type operator struct {
	db                      *pgxpool.Pool
	tenant                  uuid.UUID
	subject, password, host string
	pools                   []*orcafleet.Queue
}
type panel struct {
	Stale                    bool
	Installation             string
	Index                    int
	Repo, Provider, ID       string
	Shadow, Scan, Configured bool
	Failures, Page           int
	Observations, Tasks      []string
	Report                   orcafleet.Report
}

func (o operator) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; form-action 'self'")
	user, pw, ok := r.BasicAuth()
	if r.Host != o.host || !ok || user != o.subject || subtle.ConstantTimeCompare([]byte(pw), []byte(o.password)) != 1 {
		w.Header().Set("WWW-Authenticate", `Basic realm="Orca operations"`)
		w.WriteHeader(401)
		return
	}
	if r.URL.Path != "/" || r.Method != "GET" && r.Method != "POST" {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	tx, e := o.db.Begin(ctx)
	if e != nil {
		w.WriteHeader(503)
		return
	}
	defer tx.Rollback(ctx)
	var role string
	if tx.QueryRow(ctx, "SELECT role FROM memberships WHERE tenant_id=$1 AND subject=$2 AND active FOR SHARE", o.tenant, o.subject).Scan(&role) != nil || role != "owner" && role != "admin" {
		w.WriteHeader(403)
		return
	}
	if r.Method == "POST" {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if r.Header.Get("Origin") != "http://"+o.host || r.ParseForm() != nil {
			w.WriteHeader(403)
			return
		}
		i, err := strconv.Atoi(r.PostForm.Get("pool"))
		if err != nil || (len(o.pools) == 0 && i != -1 || len(o.pools) > 0 && (i < 0 || i >= len(o.pools))) || o.change(ctx, tx, i, r) != nil || tx.Commit(ctx) != nil {
			w.WriteHeader(409)
			return
		}
		http.Redirect(w, r, "/", 303)
		return
	}
	var data []panel
	if len(o.pools) == 0 {
		data, e = o.remote(ctx, tx)
		if e != nil {
			w.WriteHeader(503)
			return
		}
	}
	for i, q := range o.pools {
		a, e := o.load(ctx, tx, q, i)
		if e != nil {
			log.Printf("pool %d: %v", i, e)
			w.WriteHeader(503)
			return
		}
		data = append(data, a)
	}
	if tx.Commit(ctx) != nil {
		w.WriteHeader(503)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := view.Execute(w, data); err != nil {
		log.Print(err)
	}
}

const scopeSQL = ` FROM agent_task_policies p JOIN provider_installations x ON x.tenant_id=p.tenant_id AND x.provider=p.provider AND x.api_base_url=p.api_base_url
 LEFT JOIN agent_issue_intake i ON i.policy_id=p.id
 WHERE p.tenant_id=$1 AND x.id=$2 AND p.provider=$3 AND p.api_base_url=$4 AND p.repository=$5 AND x.active AND (i.installation_id IS NULL OR i.installation_id=x.id)`

func (o operator) load(ctx context.Context, tx pgx.Tx, q *orcafleet.Queue, index int) (panel, error) {
	r := q.Route()
	p := panel{Index: index, Repo: r.Name, Provider: string(r.Provider)}
	err := tx.QueryRow(ctx, `SELECT p.id::text,i.policy_id IS NOT NULL,coalesce(i.shadow,false),coalesce(i.reconcile,false),coalesce(i.failures,0),coalesce(i.page_index,1)`+scopeSQL, o.tenant, r.Installation, r.Provider, r.APIBase, r.Name).Scan(&p.ID, &p.Configured, &p.Shadow, &p.Scan, &p.Failures, &p.Page)
	if err != nil {
		return p, err
	}
	if err = o.history(ctx, tx, &p, r.Installation, r.Name); err != nil {
		return p, err
	}
	p.Report, err = q.Snapshot()
	return p, err
}
func (o operator) history(ctx context.Context, tx pgx.Tx, p *panel, installation, repo string) error {
	var err error
	lines := func(sql string) ([]string, error) {
		rows, e := tx.Query(ctx, sql, installation, repo)
		if e != nil {
			return nil, e
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	}
	p.Observations, err = lines(`SELECT concat('#',issue_number,' · ',action,' · ',CASE WHEN assigned THEN '员工负责' WHEN selected THEN '命中' ELSE '未选中' END,CASE WHEN shadow THEN ' · 影子' ELSE '' END,CASE WHEN sender_verified THEN ' · 操作者已映射' ELSE ' · 操作者未确认' END) FROM agent_issue_observations WHERE installation_id=$1 AND repository=$2 ORDER BY observed_at DESC LIMIT 12`)
	if err != nil {
		return err
	}
	p.Tasks, err = lines(`SELECT concat('#',t.origin_number,' · ',t.state,' · ',coalesce(w.reason,b.account,'待分配'),' · ',left(t.id::text,8),coalesce(' · '||m.outcome,'')) FROM agent_tasks t LEFT JOIN orca_waiting w ON w.task_id=t.id AND w.revision=t.revision LEFT JOIN orca_task_routes b ON b.task_id=t.id LEFT JOIN LATERAL (SELECT outcome FROM agent_merge_previews WHERE task_id=t.id ORDER BY checked_at DESC LIMIT 1) m ON true WHERE t.installation_id=$1 AND t.repository=$2 ORDER BY t.updated_at DESC LIMIT 12`)
	return err
}
func (o operator) change(ctx context.Context, tx pgx.Tx, i int, req *http.Request) error {
	var q *orcafleet.Queue
	var r orcafleet.Route
	if i < 0 {
		if err := tx.QueryRow(ctx, `SELECT r.installation_id::text,p.provider,p.api_base_url,p.repository FROM orca_pool_reports r JOIN agent_task_policies p ON p.id=r.policy_id WHERE p.id=$1 AND p.tenant_id=$2`, req.PostForm.Get("policy"), o.tenant).Scan(&r.Installation, &r.Provider, &r.APIBase, &r.Name); err != nil {
			return err
		}
	} else {
		q = o.pools[i]
		r = q.Route()
	}
	var id string
	if err := tx.QueryRow(ctx, "SELECT p.id::text"+scopeSQL+" FOR UPDATE OF p", o.tenant, r.Installation, r.Provider, r.APIBase, r.Name).Scan(&id); err != nil {
		return err
	}
	f := req.PostForm
	op, node := f.Get("action"), f.Get("node")
	if id != f.Get("policy") {
		return errors.New("stale policy")
	}
	switch op {
	case "settings":
		tag, e := tx.Exec(ctx, `INSERT INTO agent_issue_intake(policy_id,installation_id,shadow,reconcile) VALUES($1,$2,$3,$4)
 ON CONFLICT(policy_id) DO UPDATE SET shadow=excluded.shadow,reconcile=excluded.reconcile,claim_id=NULL,next_poll=now()
 WHERE agent_issue_intake.installation_id=excluded.installation_id`, id, r.Installation, f.Has("shadow"), f.Has("scan"))
		if e != nil || tag.RowsAffected() != 1 {
			return errors.New("update failed")
		}
	case "drain", "pause":
		if q == nil {
			tag, e := tx.Exec(ctx, `INSERT INTO orca_pool_commands(policy_id,installation_id,node,run_id,action,actor)
 SELECT policy_id,installation_id,$3,$4,$5,$6 FROM orca_pool_reports
 WHERE policy_id=$1 AND installation_id=$2 AND updated_at>now()-interval '30 seconds'
 AND EXISTS(SELECT FROM jsonb_array_elements(report->'Nodes') n WHERE n->>'Name'=$3 AND n->>'Run'=$4)`, id, r.Installation, node, f.Get("run"), op, o.subject)
			if e != nil || tag.RowsAffected() != 1 {
				return errors.New("unknown or stale node")
			}
			break
		}
		n, e := q.NodeQueue(node)
		if e != nil {
			return e
		}
		if op == "drain" {
			e = n.Drain()
		} else {
			e = n.Pause()
		}
		if e != nil {
			return e
		}
	default:
		return errors.New("unknown action")
	}
	_, e := tx.Exec(ctx, `INSERT INTO audit_events(tenant_id,actor_subject,action,target,metadata) VALUES($1,$2,$3,$4,jsonb_build_object('node',$5::text,'shadow',$6::boolean,'scan',$7::boolean))`, o.tenant, o.subject, "orca.ops."+op, id, node, f.Has("shadow"), f.Has("scan"))
	return e
}
func main() {
	o := operator{subject: os.Getenv("ORCA_OPS_USER"), password: os.Getenv("ORCA_OPS_PASSWORD"), host: "127.0.0.1:9098"}
	var e error
	o.tenant, e = uuid.Parse(os.Getenv("ORCA_OPS_TENANT"))
	reporting := os.Getenv("ORCA_OPS_REPORT_ONLY") == "true"
	if e != nil || !reporting && (o.subject == "" || len(o.password) < 32) || os.Getenv("CONTROL_DATABASE_URL") == "" {
		log.Fatal("provide tenant UUID, administrator, local password and control database")
	}
	if reporting || os.Getenv("ORCA_OPS_POOLS") != "" {
		raw, e := os.ReadFile(os.Getenv("ORCA_OPS_POOLS"))
		var files []struct{ Exchange, Route string }
		if e != nil || json.Unmarshal(raw, &files) != nil || len(files) == 0 {
			log.Fatal("expected operator pool list")
		}
		for _, f := range files {
			q, e := orcafleet.OpenQueue(f.Exchange, f.Route)
			if e != nil {
				log.Fatal(e)
			}
			o.pools = append(o.pools, q)
		}
	}
	o.db, e = pgxpool.New(context.Background(), os.Getenv("CONTROL_DATABASE_URL"))
	if e != nil {
		log.Fatal(e)
	}
	defer o.db.Close()
	if reporting {
		o.collectReports()
		return
	}
	l, e := net.Listen("tcp", o.host)
	if e != nil {
		log.Fatal(e)
	}
	srv := http.Server{Handler: o, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	log.Fatal(srv.Serve(l))
}
