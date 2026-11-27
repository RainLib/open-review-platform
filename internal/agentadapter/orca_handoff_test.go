package agentadapter

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
