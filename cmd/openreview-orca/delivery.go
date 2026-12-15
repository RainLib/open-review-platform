// openreview-orca supervises one approved repository on a dedicated Orca host.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/RainLib/open-review-platform/internal/agentadapter"
	"github.com/RainLib/open-review-platform/internal/orcafleet"
	"github.com/google/uuid"
)

func runDelivery(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: openreview-orca verifier|check|serve|status|recover|pause|resume|drain|nodes|metrics [flags]")
	}
	action := args[0]
	flags := flag.NewFlagSet(action, flag.ContinueOnError)
	html := flags.Bool("html", false, "render private node snapshot as HTML")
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
	if *node != "" || action != "pause" && action != "resume" {
		q, err = q.NodeQueue(*node)
		if err != nil {
			return err
		}
	}
	switch action {
	case "drain":
		return q.Drain()
	case "metrics":
		return q.UpdateMetrics(*metrics)
	}
	if action == "pause" {
		return q.Pause()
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
		c.Questions = *questions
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
