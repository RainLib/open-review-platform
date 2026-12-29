// openreview-orca is an operator-side tool for an explicitly configured
// handoff. Standby and collaborative bridges use the control database.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/RainLib/open-review-platform/internal/godeps"
	"github.com/RainLib/open-review-platform/internal/orcaexec"
	"github.com/RainLib/open-review-platform/internal/orcaplanner"
	"github.com/RainLib/open-review-platform/internal/workspacedeps"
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
		return fmt.Errorf("usage: openreview-orca desktop|personal|collect|receive|restore|fleet|check|register|nodes|metrics|drain|pause|resume|serve|verifier|intake|plan|follow|start|status|recover|import|snapshot-dependency|go-deps [options]")
	}
	action := args[0]
	switch action {
	case "go-deps":
		return goDeps(args[1:], os.Stdout)
	case "desktop":
		result, err := desktop(ctx, args[1:], os.Stdin)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(result)
	case "personal":
		if len(args) > 1 && (args[1] == "login" || args[1] == "refresh" || args[1] == "logout") {
			if os.Getenv("OPENREVIEW_DESKTOP") == "1" {
				return fmt.Errorf("use desktop pair, switch or forget for device logins")
			}
			return personalLogin(ctx, args[1:], os.Stdin)
		}
		p, err := loadPersonalProfile()
		if err != nil {
			return err
		}
		result, err := personal(ctx, p, args[1:])
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(result)
	case "collect", "receive", "restore", "serve", "check", "verifier", "pause", "resume", "fleet", "nodes", "drain", "metrics", "register":
		return runDelivery(ctx, args)
	case "recover", "status":
		for _, arg := range args {
			if arg == "-attempt" || arg == "--attempt" || strings.HasPrefix(arg, "-attempt=") || strings.HasPrefix(arg, "--attempt=") {
				return runDelivery(ctx, args)
			}
		}
	}
	if action == "intake" {
		flags := flag.NewFlagSet(action, flag.ContinueOnError)
		source := flags.String("source", "", "Operator-owned aggregate Issue source JSON")
		route := flags.String("route", "", "Operator-owned planner route JSON")
		state := flags.String("state-dir", "", "Private operator-owned state directory")
		binary := os.Getenv("ORCA_CLI_COMMAND")
		if binary == "" {
			binary = "orca"
			if runtime.GOOS == "linux" {
				binary = "orca-ide"
			}
		}
		orca := flags.String("orca", binary, "Installed Orca CLI")
		once := flags.Bool("once", false, "Scan one bounded batch and exit")
		interval := flags.Duration("interval", 30*time.Second, "Interval between scans (minimum 10 seconds)")
		if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *interval < 10*time.Second {
			return fmt.Errorf("invalid intake arguments")
		}
		out := json.NewEncoder(os.Stdout)
		return orcaplanner.IntakeLoop(ctx, *source, *route, *state, *orca, os.Getenv("OPENREVIEW_USER_TOKEN"), os.Getenv("OPENREVIEW_PROVIDER_READ_TOKEN"), *once, *interval, func(event orcaplanner.IntakeEvent) error { return out.Encode(event) })
	}
	if action == "plan" {
		flags := flag.NewFlagSet(action, flag.ContinueOnError)
		request := flags.String("request", "", "Structured intake JSON")
		route := flags.String("route", "", "Operator-owned planner route JSON")
		state := flags.String("state-dir", "", "Private operator-owned state directory")
		binary := os.Getenv("ORCA_CLI_COMMAND")
		if binary == "" {
			binary = "orca"
			if runtime.GOOS == "linux" {
				binary = "orca-ide"
			}
		}
		orca := flags.String("orca", binary, "Installed Orca CLI")
		follow := flags.Bool("follow", false, "Wait for this Planner and save its draft")
		if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
			return fmt.Errorf("invalid plan arguments")
		}
		result, err := orcaplanner.PlanWithFollow(ctx, *request, *route, *state, *orca, os.Getenv("OPENREVIEW_USER_TOKEN"), *follow)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(result)
	}
	if action == "snapshot-dependency" {
		flags := flag.NewFlagSet(action, flag.ContinueOnError)
		source := flags.String("source", "", "Authorized HTTPS/SSH source or absolute local Git mirror")
		sha := flags.String("commit", "", "Exact Git commit to export")
		out := flags.String("out", "", "Absolute destination in an operator-owned dependency directory")
		if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
			return fmt.Errorf("invalid snapshot-dependency arguments")
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		if err := workspacedeps.Fetch(ctx, "git", *source, *sha, *out); err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]string{"commit_sha": *sha, "snapshot_path": *out})
	}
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
		flags.StringVar(&follow.CollectRoot, "collect-root", "", "Trusted local parent directory containing the assigned worktree")
		flags.StringVar(&follow.CollectRepo, "collect-repo", "", "Exact allowlisted Orca repository ID for automatic collection")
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

func goDeps(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("go-deps", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	base := flags.String("base", "", "Original go.mod file")
	candidate := flags.String("candidate", "", "Proposed go.mod file")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *base == "" || *candidate == "" {
		return errors.New("usage: openreview-orca go-deps -base old.mod -candidate new.mod")
	}
	before, err := os.ReadFile(*base)
	if err != nil {
		return fmt.Errorf("read base: %w", err)
	}
	after, err := os.ReadFile(*candidate)
	if err != nil {
		return fmt.Errorf("read candidate: %w", err)
	}
	changes, err := godeps.Diff(before, after)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(changes)
}
