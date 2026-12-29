// openreview-orca supervises one approved repository on a dedicated Orca host.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/agentadapter"
	"github.com/RainLib/open-review-platform/internal/orcafleet"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

func runDelivery(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: openreview-orca verifier|check|serve|status|recover|pause|resume|drain|nodes|metrics [flags]")
	}
	action := args[0]
	flags := flag.NewFlagSet(action, flag.ContinueOnError)
	addr := flags.String("listen", "127.0.0.1:9089", "receiver loopback address behind TLS proxy")
	endpoint := flags.String("endpoint", "", "trusted HTTPS receiver origin")
	remote := flags.Bool("remote-collection", false, "require authenticated node uploads")
	previous := flags.String("previous", "", "revoked attempt")
	source := flags.String("source-node", "", "previous fleet node")
	sha := flags.String("sha", "", "confirmed checkpoint hash")
	html := flags.Bool("html", false, "render private node snapshot as HTML")
	ha := flags.Bool("standby", false, "use fenced shared exchange and PostgreSQL election")
	syncRepo := flags.String("sync-repository", "", "absolute path to this node’s registered Orca Git repository for worktree sync")
	collab := flags.Bool("collaborate", false, "enable opt-in editing of local Orca worktrees on this trusted bridge")
	edits := flags.Bool("thread-edits", false, "enable bounded edits in isolated Codex worktrees")
	proposals := flags.Bool("thread-proposals", false, "offer the node-scoped proposal socket to native Workers")
	questions := flags.Bool("questions", false, "relay marked Orca business questions")
	node := flags.String("node", "", "fleet node name")
	metrics := flags.String("file", "", "fresh resource sample JSON")
	route := flags.String("route", os.Getenv("AGENT_ADAPTER_ORCA_ROUTE"), "absolute route file")
	exchange := flags.String("exchange", os.Getenv("AGENT_ADAPTER_ORCA_EXCHANGE"), "private trusted ticket directory")
	binary := flags.String("orca", os.Getenv("ORCA_CLI_COMMAND"), "Orca executable")
	mount := flags.String("mount", os.Getenv("ORCA_CANDIDATE_MOUNT"), "read-only mirror of the configured worktree root")
	verifier := flags.String("profiles", "", "private verification catalog")
	attempt := flags.String("attempt", "", "exact Open Review attempt UUID")
	dispatch := flags.String("dispatch", "", "confirmed existing Orca Dispatch")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	token := os.Getenv("ORCA_COLLECTOR_TOKEN")
	if action == "collect" {
		c := orcafleet.Collector{Endpoint: *endpoint, Root: *mount, Token: token, MetricsFile: *metrics}
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			if e := c.Collect(ctx); e != nil {
				log.Printf("collection unavailable: %v", e)
			}
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
			}
		}
	}
	if action == "verifier" {
		h, err := agentadapter.VerificationDigest(*verifier)
		if err == nil {
			fmt.Println(h)
		}
		return err
	}
	q, err := orcafleet.OpenQueue(*exchange, *route)
	if err != nil {
		return err
	}
	if action == "nodes" || action == "fleet" {
		report, err := q.Snapshot()
		if err != nil {
			return err
		}
		if *html {
			return nodeView.Execute(os.Stdout, report)
		}
		return json.NewEncoder(os.Stdout).Encode(report)
	}
	pool := q
	if *node != "" || action != "pause" && action != "resume" {
		q, err = q.NodeQueue(*node)
		if err != nil {
			return err
		}
	}
	var vault *orcafleet.Vault
	if action == "receive" || action == "restore" || *remote {
		vault, err = orcafleet.NewVault(os.Getenv("ORCA_SNAPSHOT_KEY"))
		if err != nil {
			return err
		}
	}
	switch action {
	case "restore":
		old, e := pool.NodeQueue(*source)
		if e != nil {
			return e
		}
		return vault.Restore(old, q, *previous, *attempt, *sha)
	case "receive":
		if !strings.HasPrefix(*addr, "127.0.0.1:") {
			return fmt.Errorf("receiver requires loopback")
		}
		handler, e := vault.Receiver(q, token)
		if e != nil {
			return e
		}
		server := http.Server{Addr: *addr, Handler: handler, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: time.Minute}
		go func() { <-ctx.Done(); server.Close() }()
		if e = server.ListenAndServe(); e != http.ErrServerClosed {
			return e
		}
		return nil
	case "drain":
		return q.Drain()
	case "metrics":
		return q.UpdateMetrics(*metrics)
	}
	if action == "pause" {
		return q.Pause()
	}
	if action == "check" {
		// An explicitly empty -profiles must fail validation, unlike an omitted flag.
		var profilesSet bool
		flags.Visit(func(f *flag.Flag) {
			if f.Name == "profiles" {
				profilesSet = true
			}
		})
		if profilesSet {
			digest, err := agentadapter.VerificationDigest(*verifier)
			if err != nil {
				return fmt.Errorf("cannot read or validate verification profile")
			}
			if digest != q.Route().Verifier {
				return fmt.Errorf("Orca verification binding does not match the selected route")
			}
		}
	}
	c, err := orcafleet.NewClientForEnvironment(*binary, q.Route().Environment)
	if err != nil {
		return err
	}
	switch action {
	case "register":
		return c.Register(ctx, q)
	case "check", "resume":
		if err := c.Preflight(ctx, q.Route()); err != nil {
			return err
		}
		if action == "resume" {
			return q.Resume()
		}
		fmt.Println("Orca Run and repository confirmed")
		return nil
	case "serve":
		if *collab {
			if *remote || q.Route().WorktreeRoot != *mount || os.Getenv("CONTROL_DATABASE_URL") == "" {
				return fmt.Errorf("collaboration requires the local writable route root and a control database")
			}
			db, err := store.Open(ctx, os.Getenv("CONTROL_DATABASE_URL"))
			if err != nil {
				return err
			}
			defer db.Close()
			c.Collaboration = db
		}
		c.Questions = *questions
		c.ThreadProposals = *proposals
		c.ThreadEdits = *edits
		c.SyncRepository = *syncRepo
		c.Vault = vault
		if *ha {
			return standby(ctx, c, q, *mount)
		}
		return c.Serve(ctx, q, *mount)
	case "status", "recover":
		id, err := uuid.Parse(*attempt)
		if err != nil || id.String() != *attempt {
			return fmt.Errorf("canonical attempt UUID required")
		}
		dir := q.AttemptDir(*attempt)
		if action == "recover" {
			r, err := c.Recover(ctx, dir, *dispatch)
			if err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(r)
		}
		s, err := c.Status(ctx, dir)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(s)
	default:
		return fmt.Errorf("unsupported action")
	}
}
