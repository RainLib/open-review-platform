// The worker gets only a per-Run Unix socket. The trusted process owns
// the exchange and a read-only, repository-exclusive proposal pool.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/RainLib/open-review-platform/internal/agentadapter"
	"github.com/RainLib/open-review-platform/internal/agentnode"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/orcafleet"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type request struct {
	Attempt, Base string
	Files         map[string]string
	Create        []string
}
type proposalControl interface {
	ClaimProposal(context.Context, uuid.UUID, uuid.UUID, string) error
	BindProposal(context.Context, uuid.UUID, uuid.UUID, string, string) error
	FinishProposal(context.Context, uuid.UUID, uuid.UUID, bool) error
}
type service struct {
	q         *orcafleet.Queue
	pool      *agentnode.Pool
	allowed   map[string]bool
	slots     chan struct{}
	db        proposalControl
	instance  uuid.UUID
	creatable map[string]bool
}

func (s *service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var in request
	if r.Method != "POST" || r.URL.Path != "/propose" || json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&in) != nil || len(in.Files) == 0 || len(in.Files)+len(in.Create) > 32 {
		w.WriteHeader(400)
		return
	}
	for path := range in.Files {
		if !s.allowed[path] {
			w.WriteHeader(403)
			return
		}
	}
	seen := map[string]bool{}
	for _, path := range in.Create {
		if !s.creatable[path] || seen[path] {
			w.WriteHeader(403)
			return
		}
		seen[path] = true
	}
	p, e := s.q.Proposal(in.Attempt)
	if e != nil || p.Ticket.StartSHA() != in.Base {
		w.WriteHeader(409)
		return
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		w.WriteHeader(429)
		return
	}
	ctx, stop := context.WithDeadline(r.Context(), p.Ticket.Deadline)
	defer stop()
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if p.Live() != nil {
					stop()
					return
				}
			}
		}
	}()
	op := uuid.NewString()
	plan, e := json.Marshal(map[string]any{"operation": op, "requirements": p.Ticket.Plan + p.Ticket.Skills.Prompt(), "files": in.Files, "create": in.Create, "criteria": p.Ticket.Criteria, "diagnostics": p.Ticket.Diagnostics, "plan_sha256": p.Ticket.PlanSHA})
	if e != nil || len(plan) > 128<<10 {
		w.WriteHeader(413)
		return
	}
	j := domain.AnalysisJob{SessionReceipt: domain.SessionReceipt{SessionID: uuid.New()}, BaseSHA: in.Base, Purpose: "patch", Plan: string(plan)}
	if s.db == nil {
		w.WriteHeader(503)
		return
	}
	attempt := uuid.MustParse(in.Attempt)
	finished := false

	if s.db.ClaimProposal(ctx, s.instance, attempt, p.Receipt.Dispatch) != nil {
		w.WriteHeader(409)
		return
	}
	defer func() {
		if !finished {
			cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = s.db.FinishProposal(cleanup, s.instance, attempt, false)
		}
	}()
	bind := func(thread, turn string) error {
		if e := p.Bind(thread, turn); e != nil {
			return e
		}
		return s.db.BindProposal(ctx, s.instance, attempt, thread, turn)
	}
	metered := ctx
	if recorder, ok := s.db.(interface {
		RecordProposalUsage(context.Context, uuid.UUID, uuid.UUID, string, int64) error
	}); ok {
		metered = agentnode.WithUsage(ctx, func(model string, tokens int64) {
			write, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			if recorder.RecordProposalUsage(write, s.instance, attempt, model, tokens) != nil {
				log.Print("proposal usage unavailable")
			}
		})
	}
	state, text := s.pool.Run(metered, j, bind)
	_, validation := agentadapter.ProposalBatch(in.Files, in.Create, op, text)
	if state != "completed" || p.Live() != nil || ctx.Err() != nil || validation != nil {
		w.WriteHeader(409)
		return
	}

	if s.db.FinishProposal(ctx, s.instance, attempt, true) != nil {
		w.WriteHeader(409)
		return
	}
	finished = true
	w.Header().Set("X-Orca-Operation", op)
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, text)
}
func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
func run() error {
	if len(os.Args) < 2 {
		return errors.New("use serve, propose or implement")
	}
	f := flag.NewFlagSet("threads", flag.ContinueOnError)
	addr := f.String("socket", "/run/openreview/proposals.sock", "private Unix socket")
	files := f.String("files", "", "exact source paths")
	additions := f.String("create", "", "explicit comma-separated new source paths")
	attempt := f.String("attempt", "", "approved attempt")
	base := f.String("base", "", "frozen SHA")
	route := f.String("route", "", "route profile")
	node := f.String("node", "", "fleet member")
	root := f.String("exchange", "", "private root")
	binary := f.String("codex", "", "dedicated binary")
	cap := f.Int("capacity", 4, "maximum simultaneous Turns")
	if e := f.Parse(os.Args[2:]); e != nil {
		return e
	}
	paths := strings.Split(*files, ",")
	if len(paths) > 32 || !filepath.IsAbs(*addr) {
		return errors.New("invalid scope")
	}
	allowed := map[string]bool{}
	for _, path := range paths {
		if !agentadapter.ProposalSource(path) || allowed[path] {
			return errors.New("invalid path")
		}
		allowed[path] = true
	}
	var create []string
	creatable := map[string]bool{}
	if *additions != "" {
		create = strings.Split(*additions, ",")
		if len(paths)+len(create) > 32 {
			return errors.New("too many paths")
		}
		for _, path := range create {
			if !agentadapter.ProposalSource(path) || allowed[path] || creatable[path] {
				return errors.New("invalid creation path")
			}
			creatable[path] = true
		}
	}
	if os.Args[1] == "propose" || os.Args[1] == "implement" {
		head, err := exec.Command("git", "rev-parse", "HEAD").Output()
		if err != nil || strings.TrimSpace(string(head)) != *base {
			return errors.New("worktree base changed")
		}
		m, e := agentadapter.ProposalFiles(paths)
		if e != nil {
			return e
		}
		dir, e := os.Getwd()
		if e != nil {
			return e
		}
		if os.Args[1] == "implement" && workerReady(context.Background(), dir, *attempt, *base, m, create...) != nil {
			return errWorktree
		}
		b, e := json.Marshal(request{*attempt, *base, m, create})
		if e != nil {
			return e
		}
		client := http.Client{Timeout: 2 * time.Minute, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", *addr)
		}}}
		resp, e := client.Post("http://local/propose", "application/json", bytes.NewReader(b))
		if e != nil {
			return e
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return fmt.Errorf("no proposal, HTTP %d", resp.StatusCode)
		}
		if os.Args[1] == "implement" {
			raw, err := io.ReadAll(io.LimitReader(resp.Body, 16385))
			if err != nil || len(raw) > 16384 {
				return errWorktree
			}
			return implement(dir, *attempt, *base, resp.Header.Get("X-Orca-Operation"), m, string(raw), create...)
		}
		_, err = io.Copy(os.Stdout, io.LimitReader(resp.Body, 16384))
		return err
	}
	if os.Args[1] != "serve" || *cap < 1 || *cap > 16 || !filepath.IsAbs(*binary) {
		return errors.New("invalid launch settings")
	}
	q, e := orcafleet.OpenQueue(*root, *route)
	if e != nil {
		return e
	}
	q, e = q.NodeQueue(*node)
	if e != nil || q.Route().Agent != "codex" {
		return errors.New("dedicated Codex Run required")
	}
	home, e := os.MkdirTemp("", "orca-thread-home-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(home)
	model := agentnode.Model{Name: q.Route().Model, BaseURL: os.Getenv("ORCA_THREAD_MODEL_API"), Key: os.Getenv("ORCA_THREAD_MODEL_KEY")}
	pool, e := agentnode.StartPatch(model, "", func(token string, args []string) *exec.Cmd {
		c := exec.Command(*binary, args...)
		c.Dir = home
		c.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + home, "CODEX_HOME=" + home, "OPENREVIEW_MODEL_CAPABILITY=" + token}
		return c
	})
	if e != nil {
		return e
	}
	defer pool.Close()
	listener, e := net.Listen("unix", *addr)
	if e != nil {
		return e
	}
	defer listener.Close()
	if e = os.Chmod(*addr, 0600); e != nil {
		return e
	}
	if os.Getenv("CONTROL_DATABASE_URL") == "" {
		return errors.New("proposal control database required")
	}
	db, e := store.Open(context.Background(), os.Getenv("CONTROL_DATABASE_URL"))
	if e != nil {
		return errors.New("control unavailable")
	}
	defer db.Close()
	r := q.Route()
	host := store.ProposalHost{ID: uuid.New(), Installation: uuid.MustParse(r.Installation), Provider: string(r.Provider), API: r.APIBase, Repo: r.Name, Run: r.Run, Capacity: *cap}
	if e = db.RegisterProposals(context.Background(), host); e != nil {
		return errors.New("proposal registration failed")
	}
	defer func() {
		ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		_ = db.ProposalHeartbeat(ctx, host.ID, true)
	}()
	srv := http.Server{Handler: &service{q, pool, allowed, make(chan struct{}, *cap), db, host.ID, creatable}, ReadTimeout: 10 * time.Second, WriteTimeout: 2 * time.Minute}
	done := make(chan struct{})
	defer close(done)
	go func() {
		tick := time.NewTicker(8 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-pool.Done():
				_ = srv.Close()
				return
			case <-tick.C:
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				err := db.ProposalHeartbeat(ctx, host.ID, false)
				cancel()
				if err != nil {
					_ = srv.Close()
					return
				}
			}
		}
	}()
	return srv.Serve(listener)
}
