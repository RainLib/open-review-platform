// openreview-orca is an operator-side tool for an explicitly configured
// handoff. It never reads the control-plane database or provider credentials.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"syscall"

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
		return fmt.Errorf("usage: openreview-orca follow --handoff-root DIR --routes FILE --plan ID --run ID --from HANDLE; or start|status|recover|import --attempt-dir DIR [options]")
	}
	action := args[0]
	if action != "start" && action != "status" && action != "recover" && action != "import" && action != "follow" {
		return fmt.Errorf("unknown openreview-orca action")
	}
	flags := flag.NewFlagSet(action, flag.ContinueOnError)
	dir := flags.String("attempt-dir", "", "Private attempt directory containing ticket.json")
	binary := os.Getenv("ORCA_CLI_COMMAND")
	if binary == "" {
		binary = "orca"
		if runtime.GOOS == "linux" {
			binary = "orca-ide"
		}
	}
	orca := flags.String("orca", binary, "Installed, version-matched Orca CLI")
	environment := flags.String("environment", "local", "Local or operator's saved paired Orca environment")
	var value string
	var follow orcaexec.FollowOptions
	var planID string
	switch action {
	case "start":
		flags.StringVar(&value, "routes", "", "Operator-owned exact repository-to-Orca mapping")
	case "recover":
		flags.StringVar(&value, "dispatch", "", "Original Dispatch ID confirmed in the retained Orca Run")
	case "import":
		flags.StringVar(&value, "patch", "", "Git diff exported from the exact Orca worktree and frozen base")
	case "follow":
		flags.StringVar(&follow.Root, "handoff-root", "", "Absolute private adapter exchange, never mounted into agent workspaces")
		flags.StringVar(&follow.Routes, "routes", "", "Operator-owned exact repository-to-Orca mapping")
		flags.StringVar(&planID, "plan", "", "Stored Work Plan UUID")
		flags.StringVar(&follow.Run, "run", "", "Exact Orca Run in the approved draft")
		flags.StringVar(&follow.From, "from", os.Getenv("ORCA_TERMINAL_HANDLE"), "Native Run coordinator handle")
		flags.BoolVar(&follow.Once, "once", false, "Process currently active tickets and exit")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || action != "follow" && (*dir == "" || action != "status" && value == "") {
		return fmt.Errorf("attempt directory and action-specific option are required")
	}
	client, err := orcaexec.NewClientForEnvironment(*orca, *environment)
	if err != nil {
		return err
	}
	out := json.NewEncoder(os.Stdout)
	switch action {
	case "follow":
		follow.Plan, err = uuid.Parse(planID)
		if err != nil {
			return fmt.Errorf("a Work Plan UUID is required")
		}
		err = client.Follow(ctx, follow, func(event orcaexec.FollowEvent) error { return out.Encode(event) })
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	case "start":
		receipt, err := client.Start(ctx, *dir, value)
		if err != nil {
			return err
		}
		return out.Encode(receipt)
	case "status":
		status, err := client.Status(ctx, *dir)
		if err != nil {
			return err
		}
		return out.Encode(status)
	case "recover":
		receipt, err := client.Recover(ctx, *dir, value)
		if err != nil {
			return err
		}
		return out.Encode(receipt)
	default:
		if err := client.Import(ctx, *dir, value); err != nil {
			return err
		}
		return out.Encode(map[string]string{"state": "candidate_imported"})
	}
}
