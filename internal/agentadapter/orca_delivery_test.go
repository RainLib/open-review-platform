package agentadapter

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/orcafleet"
	"github.com/google/uuid"
)

// A disposable CLI fixture implements the installed Orca JSON protocol.
// Git applies the candidate and pushes to a real, local bare repository.
func setupOrcaFixture(t *testing.T, p *Pipeline, s *Submission, fleet bool) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, body string, mode os.FileMode) string {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	s.AttemptID = uuid.NewString()
	s.Plan.SHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(s.Plan.Summary)))
	s.Plan.AcceptanceCriteria = []string{"README includes the verified fix"}
	s.Limits.Workflow = domain.AgentWorkflowPolicy{Enabled: true, RequireCriterionEvidence: true, MaxTaskAttempts: 3, MaxRepairCycles: 2, RequiredChecks: []string{"CI / docs"}}
	s.Limits.DeadlineAt = time.Now().Add(45 * time.Second).UTC().Format(time.RFC3339Nano)
	p.GitLabAllowHTTP = false
	p.CodeModelBroker = ModelBrokerConfig{}
	p.CodexBinary = "/must/never/run"
	p.WorkspaceRoot, err = filepath.EvalSymlinks(p.WorkspaceRoot)
	if err != nil {
		t.Fatal(err)
	}
	if s.Task.OriginKind == "pull_request" {
		p.ExecutorIdentityPool, err = NewExecutorIdentityPool(10002, 1)
		if err != nil {
			t.Fatal(err)
		}
		profile := testVerificationProfile()
		profile.Provider, profile.Repository, profile.APIBaseURL = s.Task.Provider, s.Task.Repository, s.Task.APIBaseURL
		profile.CriterionReportRequired = true
		p.DockerSandbox = &DockerSandboxConfig{ImageID: profile.ImageID, InternalNetwork: "fixture-internal", WorkspaceVolume: "fixture-workspaces", AdapterHost: "fixture-adapter"}
		config, err := json.Marshal(verificationProfileFile{Version: 1, Entries: []VerificationProfile{profile}})
		if err != nil {
			t.Fatal(err)
		}
		p.VerificationProfileFile = write("feedback-verifier.json", string(config), 0600)
		p.verifyCommand = func(_ context.Context, workspace string, _ VerificationProfile) (VerificationEvidence, error) {
			data, e := os.ReadFile(filepath.Join(workspace, "README.md"))
			if e != nil || string(data) != "Baseline\nValidated fix\nFeedback checked\n" {
				return VerificationEvidence{}, fmt.Errorf("expected feedback regression")
			}
			h, _ := profile.evidenceHash()
			return VerificationEvidence{ProfileSHA256: h, OutputSHA256: strings.Repeat("e", 64), OutputBytes: 12, Criteria: []domain.AgentCriterionResult{{Criterion: s.Plan.AcceptanceCriteria[0], Status: "passed", Evidence: "Checked feedback result in README"}}}, nil
		}
	}
	p.DockerSandbox.DockerBinary = write("fixture-docker", `#!/bin/sh
case "$1" in
 network) echo true;;
 volume|image) echo "$5";;
 *) exit 1;;
esac
`, 0700)
	verifier, err := VerificationDigest(p.VerificationProfileFile)
	if err != nil {
		t.Fatal(err)
	}
	route := orcafleet.Route{Repository: deliveryRepository(*s), Run: "run_fixture", OrcaRepo: "project", Environment: "isolated", Coordinator: "coordinator", Model: "model-one", Agent: "codex", Installation: s.Task.InstallationID, Verifier: verifier, WorktreeRoot: "/worktrees"}
	raw, _ := json.Marshal(route)
	if fleet {
		n := orcafleet.Node{Name: "first", Account: "shared", Capacity: 1, AccountLimit: 1, DailyTokens: 30, ReserveTokens: 30, DailyMicros: 10, ReserveMicros: 10, Route: route}
		other := n
		other.Name = "offline"
		other.Route.Environment = "absent"
		other.Route.Run = "run_absent"
		raw, _ = json.Marshal(orcafleet.Fleet{Mode: "active", Nodes: []orcafleet.Node{other, n}})
	}
	exchange := filepath.Join(root, "exchange")
	if err := os.Mkdir(exchange, 0700); err != nil {
		t.Fatal(err)
	}
	q, err := orcafleet.OpenQueue(exchange, write("route.json", string(raw), 0600))
	if err != nil {
		t.Fatal(err)
	}
	p.OrcaDelivery = q
	if fleet {
		q, err = q.NodeQueue("first")
		if err != nil {
			t.Fatal(err)
		}
	}
	name := "openreview-" + s.AttemptID
	mount := filepath.Join(root, "mirror")
	if err := os.MkdirAll(filepath.Join(mount, name), 0700); err != nil {
		t.Fatal(err)
	}
	write("mirror/"+name+"/.openreview-candidate.patch", `diff --git a/README.md b/README.md
--- a/README.md
+++ b/README.md
@@ -1 +1,2 @@
 Baseline
+Validated fix
`, 0600)
	if s.Task.OriginKind == "pull_request" {
		write("mirror/"+name+"/.openreview-candidate.patch", `diff --git a/README.md b/README.md
--- a/README.md
+++ b/README.md
@@ -1,2 +1,3 @@
 Baseline
 Validated fix
+Feedback checked
`, 0600)
	}
	cli := write("fixture-orca", strings.NewReplacer("127.0.0.1/team/project", "127.0.0.1/"+s.Task.Repository, "WORKTREE", name, "BASESHA", s.Task.SourceBaseSHA).Replace(`#!/bin/sh
set -eu
case "$2" in
add) echo '{"ok":true,"result":{}}' ;;
run-show) echo '{"ok":true,"result":{"run":{"id":"run_fixture","coordinator_handle":"coordinator"}}}' ;;
list) echo '{"ok":true,"result":{"repos":[{"id":"project","kind":"git","gitRemoteIdentity":{"canonicalKey":"127.0.0.1/team/project"}}]}}' ;;
worker-start)
 grep -q 'README includes the verified fix'
 echo '{"ok":true,"result":{"dispatchId":"ctx_one","taskId":"task_one","runId":"run_fixture","workspace":"project::/worktrees/WORKTREE","state":"ready"}}' ;;
worker-show)
 echo '{"ok":true,"result":{"dispatch":{"id":"ctx_one","taskId":"task_one","runId":"run_fixture","hostScope":{"kind":"local"},"status":"completed"},"worker":{"state":"succeeded","dispatchId":"ctx_one","worktreeId":"project::/worktrees/WORKTREE","startOptions":{"name":"WORKTREE","agent":"codex","baseBranch":"BASESHA","launch":{"effective":{"agent":"codex","model":"model-one"}}}},"projection":{"outcome":"succeeded","evidence":{"durable":true}}}}' ;;
*) exit 2 ;;
esac
`), 0700)
	client, err := orcafleet.NewClientForEnvironment(cli, route.Environment)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- client.Serve(ctx, q, mount) }()
	t.Cleanup(func() { cancel(); <-done })
	// A cold fixture CLI can take several seconds under concurrent race builds.
	// Surface a registration failure immediately instead of masking it as offline.
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	for q.Ready() != nil {
		select {
		case err := <-done:
			done <- err
			t.Fatalf("fixture bridge stopped before readiness: %v", err)
		case <-deadline.C:
			t.Fatalf("fixture readiness timed out: %v", q.Ready())
		case <-time.After(20 * time.Millisecond):
		}
	}
	if fleet && s.Task.OriginKind == "issue" {
		const secret = "0123456789abcdef0123456789abcdef"
		service, e := NewService(ServiceConfig{Secret: secret, CallbackURL: "https://example.invalid/events", StartGateURL: "https://example.invalid/starts", Executor: p, ReceiptDir: t.TempDir()})
		if e != nil {
			t.Fatal(e)
		}
		defer service.Close()
		server := httptest.NewServer(service.Handler())
		defer server.Close()
		probe, e := NewClient(server.URL, secret, server.URL, time.Second, true)
		if e != nil {
			t.Fatal(e)
		}
		scope := domain.OrcaRouteScope{Installation: uuid.MustParse(route.Installation), Provider: route.Provider, Repository: route.Name, APIBase: route.APIBase, Profile: route.Agent}
		got, e := probe.HandbackLimits(t.Context(), scope)
		if e != nil || !got.Verified || len(got.Allowed) != len(p.AllowedPaths) {
			t.Fatal("signed scope", got, e)
		}
		scope.Repository = "wrong/project"
		if _, e = probe.HandbackLimits(t.Context(), scope); e == nil {
			t.Fatal("wrong scope exposed")
		}
		t.Log("signed execution limits and rejected other project")
	}
	other := *s
	other.Task.InstallationID = uuid.NewString()
	if p.checkOrcaTask(other) == nil {
		t.Fatal("accepted another installation")
	}
}
