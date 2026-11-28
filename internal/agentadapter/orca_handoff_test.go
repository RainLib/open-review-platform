package agentadapter

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/orcaexec"
	"github.com/google/uuid"
)

func TestGovernedOrcaRouteCannotFallBackToOrdinaryCoding(t *testing.T) {
	for _, repo := range []domain.AggregateRepository{
		{Provider: domain.ProviderGitHub, APIBaseURL: "https://api.github.com", Repository: "team/fixture"},
		{Provider: domain.ProviderGitLab, APIBaseURL: "https://gitlab.example/forge/api/v4", Repository: "group/sub/fixture"},
	} {
		t.Run(string(repo.Provider), func(t *testing.T) {
			var s Submission
			s.Task.Provider, s.Task.APIBaseURL, s.Task.Repository = repo.Provider, repo.APIBaseURL, repo.Repository
			s.Task.OriginKind, s.Task.OriginNumber = "issue", 17
			s.Limits.Workflow.Enabled = true
			s.Task.WorkPlanOrca = &domain.WorkPlanOrcaBinding{PlanID: uuid.New(), ItemID: uuid.New(), ItemKey: "work", PlanSHA: strings.Repeat("b", 64),
				RunID: "run_approved", IssueNumber: 17, IssueURL: repo.NativeIssueURL(17)}
			if !validOrcaSubmission(s) {
				t.Fatal("valid native provider Issue did not bind")
			}
			if useOrca, err := (Pipeline{}).useOrcaExecution(s); err == nil || useOrca {
				t.Fatal("a missing Orca route was treated as ordinary coding")
			}
			dir := t.TempDir()
			if err := os.Chmod(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			allowlist := filepath.Join(dir, "repos.json")
			if err := os.WriteFile(allowlist, []byte(`[{"provider":"`+string(repo.Provider)+`","api_base_url":"`+repo.APIBaseURL+`","repository":"`+repo.Repository+`"}]`), 0o600); err != nil {
				t.Fatal(err)
			}
			queue, err := orcaexec.OpenQueue(dir, allowlist)
			if err != nil {
				t.Fatal(err)
			}
			pipeline := Pipeline{OrcaHandoff: queue}
			if useOrca, err := pipeline.useOrcaExecution(s); err != nil || !useOrca {
				t.Fatalf("unexpected execution route: %t %v", useOrca, err)
			}
			s.Task.WorkPlanOrca.IssueURL = "https://another.example/team/fixture/issues/17"
			if useOrca, err := pipeline.useOrcaExecution(s); err == nil || useOrca {
				t.Fatal("matching repository alone authorized a mismatched Issue")
			}
		})
	}
}

func TestOrcaCandidateEntersOrdinaryPatchPolicy(t *testing.T) {
	for _, name := range []string{"README.md", "not-approved.txt"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			work := filepath.Join(root, "checkout")
			runGitFixture(t, "init", "-q", work)
			if err := os.WriteFile(filepath.Join(work, name), []byte("before\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			runGitFixture(t, "-C", work, "add", "--", name)
			runGitFixture(t, "-C", work, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "base")
			ref := strings.TrimSpace(runGitFixture(t, "-C", work, "branch", "--show-current"))
			base := strings.TrimSpace(runGitFixture(t, "-C", work, "rev-parse", "HEAD"))
			meta, err := trustedGitConfig(work)
			if err != nil {
				t.Fatal(err)
			}
			pipeline := Pipeline{WorkspaceRoot: root, AllowedPaths: []string{"README.md"}}
			patch := "diff --git a/" + name + " b/" + name + "\n--- a/" + name + "\n+++ b/" + name + "\n@@ -1 +1 @@\n-before\n+after\n"
			if err := pipeline.applyOrcaCandidate(t.Context(), work, []byte(patch)); err != nil {
				t.Fatal(err)
			}
			if err := pipeline.verifyGitState(t.Context(), work, meta, ref, base); err != nil {
				t.Fatal(err)
			}
			files, count, dig, err := pipeline.validatePatch(t.Context(), work, Submission{})
			if name == "README.md" {
				if err != nil || len(files) != 1 || files[0] != name || count == 0 || len(dig) != 64 {
					t.Fatalf("approved patch did not validate: %v %d %s %v", files, count, dig, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "disallowed path") {
				t.Fatalf("unexpectedly admitted non-allowlisted change: %v", err)
			}
		})
	}
}
