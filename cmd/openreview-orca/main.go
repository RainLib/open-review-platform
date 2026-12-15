// openreview-orca supervises one approved repository on a dedicated Orca host.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/RainLib/open-review-platform/internal/agentadapter"
	"github.com/RainLib/open-review-platform/internal/orcaexec"
	"github.com/google/uuid"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: openreview-orca verifier|check|serve|status|recover|pause|resume [flags]")
	}
	action := args[0]
	flags := flag.NewFlagSet(action, flag.ContinueOnError)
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
	q, err := orcaexec.OpenQueue(*exchange, *route)
	if err != nil {
		return err
	}
	if action == "pause" {
		return q.Pause()
	}
	c, err := orcaexec.NewClientForEnvironment(*binary, q.Route().Environment)
	if err != nil {
		return err
	}
	switch action {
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
		return c.Serve(ctx, q, *mount)
	case "status", "recover":
		id, err := uuid.Parse(*attempt)
		if err != nil || id.String() != *attempt {
			return fmt.Errorf("canonical attempt UUID required")
		}
		dir := filepath.Join(*exchange, *attempt)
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
