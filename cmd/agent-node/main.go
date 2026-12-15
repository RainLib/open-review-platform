// agent-node hosts a scoped read-only pool or observes explicitly bound Orca sessions.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/RainLib/open-review-platform/internal/agentnode"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}
func run(ctx context.Context) error {
	var c agentnode.Config
	var b store.OrcaBinding
	var tenant, installation, task, mode string
	n := &c.Scope
	flag.StringVar(&mode, "mode", "", "serve, status, drain, resume, attach or watch")
	flag.StringVar(&n.Name, "node", "", "stable node name")
	flag.StringVar(&tenant, "tenant", "", "tenant UUID")
	flag.StringVar(&installation, "installation", "", "provider installation UUID")
	flag.StringVar(&n.Repository, "repo", "", "exact repository")
	flag.IntVar(&n.Capacity, "capacity", 4, "max active read-only Turns (1-32)")
	flag.StringVar(&c.Root, "state-dir", "", "private absolute runtime state root")
	flag.StringVar(&c.Account, "account", "", "non-secret account profile name")
	flag.StringVar(&c.Binary, "binary", "", "absolute Codex (serve) or Orca (attach/watch) path")
	flag.StringVar(&b.Native, "session", "", "Orca session ID to observe")
	flag.StringVar(&b.Worktree, "worktree", "", "expected Orca worktree ID")
	flag.StringVar(&task, "task", "", "Open Review task UUID")
	flag.Parse()
	var err error
	if n.TenantID, err = uuid.Parse(tenant); err != nil {
		return errors.New("tenant UUID required")
	}
	if n.InstallationID, err = uuid.Parse(installation); err != nil {
		return errors.New("installation UUID required")
	}
	if (mode != "status" && (n.Name == "" || (mode != "drain" && mode != "resume" && c.Binary == ""))) || n.Repository == "" || os.Getenv("CONTROL_DATABASE_URL") == "" {
		return errors.New("node, repo, binary and CONTROL_DATABASE_URL required")
	}
	s, err := store.Open(ctx, os.Getenv("CONTROL_DATABASE_URL"))
	if err != nil {
		return errors.New("cannot open database")
	}
	defer s.Close()
	switch mode {
	case "drain", "resume":
		return s.PauseNode(ctx, *n, mode == "drain")
	case "status":
		status, err := s.AnalysisStatus(ctx, *n)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(status)
	case "serve":
		c.Model = agentnode.Model{BaseURL: os.Getenv("ANALYSIS_API_BASE_URL"), Name: os.Getenv("ANALYSIS_MODEL"), Key: os.Getenv("ANALYSIS_API_KEY")}
		return agentnode.Serve(ctx, s, c)
	case "attach":
		id, err := uuid.Parse(task)
		if err != nil {
			return errors.New("task UUID required")
		}
		bound, err := agentnode.Attach(ctx, s, *n, c.Binary, id, b)
		if err == nil {
			fmt.Println(bound)
		}
		return err
	case "watch":
		return agentnode.Watch(ctx, s, *n, c.Binary)
	}
	return errors.New("expected -mode serve, status, drain, resume, attach or watch")
}
