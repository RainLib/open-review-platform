package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/agentadapter"
)

// Run the real CLI entry point in a subprocess so tests observe its exit status and output.
func TestDeliveryCLI(t *testing.T) {
	if flag.Arg(0) != "openreview-orca" {
		return
	}
	os.Args = flag.Args()
	main()
	os.Exit(0)
}

func TestDeliveryCheckProfiles(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exchange := filepath.Join(root, "exchange")
	if err := os.Mkdir(exchange, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const catalog = `{"version":1,"entries":[{
		"provider":"github","api_base_url":"https://api.github.com","repository":"team/repo",
		"image_id":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"argv":["/private-verifier"],"criterion_report_required":true,"timeout_seconds":%d
	}]}`
	profiles := write("profiles.json", fmt.Sprintf(catalog, 60))
	changed := write("changed.json", fmt.Sprintf(catalog, 61))
	malformed := write("malformed.json", `{"private-verifier":`)
	digest, err := agentadapter.VerificationDigest(profiles)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := agentadapter.VerificationDigest(changed); err != nil || other == digest {
		t.Fatalf("expected a valid distinct timeout digest, got %q, %v", other, err)
	}
	route := write("route.json", fmt.Sprintf(`{"mode":"fixed","nodes":[{
		"name":"node1","account":"test","capacity":1,"account_limit":1,
		"daily_tokens":10,"reserve_tokens":1,"daily_micros":10,"reserve_micros":1,
		"route":{
			"provider":"github","api_base_url":"https://api.github.com","repository":"team/repo",
			"installation_id":"11111111-1111-4111-8111-111111111111","environment":"test",
			"run_id":"run_test","coordinator":"owner","orca_repository_id":"repo1",
			"worktree_root":"/worktrees","agent":"codex","model":"test","verification_profile_sha256":%q
		}
	}]}`, digest))

	command := func(t *testing.T, args ...string) *exec.Cmd {
		return exec.CommandContext(t.Context(), os.Args[0], append([]string{"-test.run=^TestDeliveryCLI$", "--", "openreview-orca"}, args...)...)
	}
	t.Run("verifier", func(t *testing.T) {
		out, err := command(t, "verifier", "-profiles", profiles).CombinedOutput()
		if err != nil || string(out) != digest+"\n" {
			t.Fatalf("verifier output = %q, error = %v", out, err)
		}
	})

	const runCall = "orchestration run-show\n"
	const bothCalls = runCall + "repo list\n"
	const success = "Orca Run and repository confirmed\n"
	check := func(t *testing.T, flags []string, run, repo, wantCalls, wantError string) {
		t.Helper()
		orca := filepath.Join(t.TempDir(), "orca")
		script := fmt.Sprintf(`#!/bin/sh
echo "$1 $2" >> "$0.calls"
case "$1 $2" in
  "orchestration run-show") echo '{"ok":true,"result":{"run":{"id":"%s","coordinator_handle":"owner"}}}' ;;
  "repo list") echo '{"ok":true,"result":{"repos":[{"id":"repo1","kind":"git","gitRemoteIdentity":{"canonicalKey":"%s"}}]}}' ;;
  *) exit 1 ;;
esac
`, run, repo)
		if err := os.WriteFile(orca, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		args := []string{"check", "-node", "node1", "-route", route, "-exchange", exchange, "-orca", orca}
		cmd := command(t, append(args, flags...)...)
		out, err := cmd.CombinedOutput()
		if wantError == "" {
			if err != nil || string(out) != success {
				t.Errorf("check output = %q, error = %v", out, err)
			}
		} else if cmd.ProcessState.ExitCode() != 1 || !strings.Contains(string(out), wantError) ||
			strings.Contains(string(out), success) || strings.Contains(string(out), "private-verifier") {
			t.Errorf("expected failure containing %q, got %q, error = %v", wantError, out, err)
		}
		calls, err := os.ReadFile(orca + ".calls")
		if wantCalls == "" && os.IsNotExist(err) {
			return
		}
		if err != nil || string(calls) != wantCalls {
			t.Errorf("Orca calls = %q, error = %v, want %q", calls, err, wantCalls)
		}
	}
	const repo = "github.com/team/repo"
	for _, tc := range []struct{ name, path, wantError string }{
		{"missing", filepath.Join(root, "missing.json"), "verification profile"},
		{"empty", "", "verification profile"},
		{"malformed", malformed, "verification profile"},
		{"timeout", changed, "verification binding"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check(t, []string{"-profiles", tc.path}, "run_test", repo, "", tc.wantError)
		})
	}
	for _, tc := range []struct {
		name  string
		flags []string
	}{
		{"matching", []string{"-profiles=" + profiles}},
		{"omitted", nil},
	} {
		t.Run(tc.name+"/success", func(t *testing.T) {
			check(t, tc.flags, "run_test", repo, bothCalls, "")
		})
		t.Run(tc.name+"/wrong-run", func(t *testing.T) {
			check(t, tc.flags, "run_other", repo, runCall, "Orca Run coordinator not confirmed")
		})
		t.Run(tc.name+"/wrong-repo", func(t *testing.T) {
			check(t, tc.flags, "run_test", "github.com/team/other", bothCalls, "Orca repository identity not confirmed")
		})
	}
}
