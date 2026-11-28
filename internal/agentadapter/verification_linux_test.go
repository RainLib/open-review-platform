//go:build linux

package agentadapter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/workspacedeps"
)

func TestApprovedVerificationRunsWithoutNetworkOrAdapterSecrets(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("workspace ownership test requires a disposable root container")
	}
	root, err := os.MkdirTemp("", "openreview-verifier-fixture-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	if err := os.Chmod(root, 0o711); err != nil {
		t.Fatal(err)
	}
	attempt := filepath.Join(root, "agent-task-142")
	if err := os.Mkdir(attempt, 0o700); err != nil {
		t.Fatal(err)
	}
	dependencySource := t.TempDir()
	commit := strings.Repeat("d", 40)
	if err := os.WriteFile(filepath.Join(dependencySource, "contract.proto"), []byte("fixture contract\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dependencySource, workspacedeps.Marker), []byte(commit+"\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dependencySource, 0o555); err != nil {
		t.Fatal(err)
	}
	profile := testVerificationProfile()
	profile.CriterionReportRequired = true
	profile.WorkspaceDependencies = []workspacedeps.Snapshot{{Pin: workspacedeps.Pin{Directory: "proto", CommitSHA: commit}, Path: dependencySource}}
	workspace, pins, err := prepareAttemptWorkspace(attempt, &profile)
	if err != nil || len(pins) != 1 || workspace != filepath.Join(attempt, "checkout") {
		t.Fatalf("verifier workspace dependencies were not staged: %s %+v %v", workspace, pins, err)
	}
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	argsFile := filepath.Join(t.TempDir(), "docker-args")
	inputFile := filepath.Join(t.TempDir(), "verification-input")
	imageID := "sha256:" + strings.Repeat("a", 64)
	scriptPath := filepath.Join(t.TempDir(), "fixture-docker")
	script := `#!/bin/sh
set -eu
case "$1:$2" in
  network:inspect) printf '%s\n' true ;;
  volume:inspect) printf '%s\n' agent-workspaces ;;
  image:inspect) printf '%s\n' '` + imageID + `' ;;
  run:*)
    test -z "${AGENT_ADAPTER_GITHUB_TOKEN+x}"
    test -z "${AGENT_ADAPTER_CODEX_MODEL_API_KEY+x}"
    test -z "${AGENT_TASK_ADAPTER_SECRET+x}"
    printf '%s\n' "$@" > '` + argsFile + `'
    until [ "$1" = --workdir ]; do shift; done
    test "$(cat "$2/../proto/contract.proto")" = 'fixture contract'
    if command -v setpriv >/dev/null; then
      setpriv --reuid 10002 --regid 10002 --clear-groups sh -ec '
        cd "$1"
        test -r ../proto/contract.proto
        test ! -w ../proto && test ! -w ../proto/contract.proto
        test ! -e ../proto/.git
      ' _ "$2"
    fi
    cat > '` + inputFile + `'
    printf '%s\n' 'verified command passed'
    printf '%s\n' 'OPENREVIEW_CRITERION_RESULT {"criterion":"Retry twice","status":"passed","evidence":"TestRetryLimits passed"}'
    ;;
  rm:*) printf '%s\n' removed ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	pool, err := NewExecutorIdentityPool(10002, 1)
	if err != nil {
		t.Fatal(err)
	}
	pipeline := Pipeline{WorkspaceRoot: root, ExecutorIdentityPool: pool, verificationCriteria: []string{"Retry twice"}, DockerSandbox: &DockerSandboxConfig{
		DockerBinary: scriptPath, ImageID: imageID, InternalNetwork: "agent-internal",
		WorkspaceVolume: "agent-workspaces", AdapterHost: "agent-adapter",
	}}
	t.Setenv("AGENT_ADAPTER_GITHUB_TOKEN", "must-stay-in-adapter")
	t.Setenv("AGENT_ADAPTER_CODEX_MODEL_API_KEY", "must-stay-in-adapter")
	t.Setenv("AGENT_TASK_ADAPTER_SECRET", "must-stay-in-adapter")
	evidence, err := pipeline.runVerification(context.Background(), workspace, profile)
	if err != nil {
		t.Fatal(err)
	}
	output := "verified command passed\nOPENREVIEW_CRITERION_RESULT {\"criterion\":\"Retry twice\",\"status\":\"passed\",\"evidence\":\"TestRetryLimits passed\"}\n"
	outputSHA := sha256.Sum256([]byte(output))
	if evidence.OutputSHA256 != hex.EncodeToString(outputSHA[:]) || evidence.OutputBytes != int64(len(output)) || len(evidence.ProfileSHA256) != 64 || !domain.CriteriaVerified(pipeline.verificationCriteria, evidence.Criteria) {
		t.Fatalf("verification evidence was not bounded and hashed: %+v", evidence)
	}
	input, err := os.ReadFile(inputFile)
	if err != nil || string(input) != "{\"acceptance_criteria\":[\"Retry twice\"]}\n" {
		t.Fatalf("verifier did not receive approved criteria: %q %v", input, err)
	}
	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	joined := "\n" + string(args)
	for _, required := range []string{
		"\n--network\nnone\n", "\n--read-only\n", "\n--cap-drop\nALL\n",
		"\n--entrypoint\n/usr/local/go/bin/go\n", "\n--workdir\n" + workspace + "\n",
		"\n--mount\ntype=volume,src=agent-workspaces,dst=" + root + "\n",
	} {
		if !strings.Contains(joined, required) {
			t.Fatalf("verification container lacks %q: %s", required, joined)
		}
	}
	if strings.Contains(joined, "must-stay-in-adapter") {
		t.Fatal("adapter secret entered the verification container arguments")
	}
	info, err := os.Stat(workspace)
	if err != nil || info.Sys() == nil {
		t.Fatalf("workspace ownership was not restored: %v", err)
	}
	if owner := info.Sys().(*syscall.Stat_t).Uid; owner != 0 {
		t.Fatalf("verification workspace remains owned by the child UID %d", owner)
	}
}
