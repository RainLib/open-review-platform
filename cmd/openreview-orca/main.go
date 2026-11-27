// openreview-orca is an operator-side tool for an explicitly configured
// handoff. It never reads the control-plane database or provider credentials.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/RainLib/open-review-platform/internal/orcaexec"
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
		return fmt.Errorf("usage: openreview-orca start|status|recover|import --attempt-dir DIR [options]")
	}
	action := args[0]
	if action != "start" && action != "status" && action != "recover" && action != "import" {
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
	var value string
	switch action {
	case "start":
		flags.StringVar(&value, "routes", "", "Operator-owned exact repository-to-Orca mapping")
	case "recover":
		flags.StringVar(&value, "dispatch", "", "Original Dispatch ID confirmed in the retained Orca Run")
	case "import":
		flags.StringVar(&value, "patch", "", "Git diff exported from the exact Orca worktree and frozen base")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *dir == "" || flags.NArg() != 0 || (action != "status" && value == "") {
		return fmt.Errorf("attempt directory and action-specific option are required")
	}
	client, err := orcaexec.NewClient(*orca)
	if err != nil {
		return err
	}
	out := json.NewEncoder(os.Stdout)
	switch action {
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
