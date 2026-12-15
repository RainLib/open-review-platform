package workspacedeps

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFetchAndStageIndependentPinnedSiblings(t *testing.T) {
	root := t.TempDir()
	t.Cleanup(func() { removeSnapshot(root) })
	repo := filepath.Join(root, "source")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", repo}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git fixture: %s: %v", out, err)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-qb", "main")
	var versions []string
	for _, data := range []string{"contract A\n", "contract B\n"} {
		if err := os.WriteFile(filepath.Join(repo, "contract.proto"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", "contract.proto")
		git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-qm", data)
		versions = append(versions, git("rev-parse", "HEAD"))
	}
	// On the fake HTTPS host, Git rewrites the fixture URL to a private local
	// repository. This exercises the pinned fetch argv without any network or
	// system credential helper. The other version exercises the local mirror.
	config := filepath.Join(root, "gitconfig")
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	git("config", "--global", "url.file://"+repo+".insteadOf", "https://fixture.invalid/proto.git")
	git("config", "--global", "protocol.file.allow", "always")
	for i, input := range []string{repo, "https://fixture.invalid/proto.git"} {
		snapshot := filepath.Join(root, []string{"snapshot-a", "snapshot-b"}[i])
		if err := Fetch(t.Context(), "git", input, versions[i], snapshot); err != nil {
			t.Fatal(err)
		}
		if err := Fetch(t.Context(), "git", input, versions[i], snapshot); err != nil {
			t.Fatalf("same-version reuse: %v", err)
		}
		if err := Fetch(t.Context(), "git", input, versions[1-i], snapshot); err == nil {
			t.Fatal("another commit overwrote an immutable snapshot")
		}
		attempt := filepath.Join(root, []string{"attempt-a", "attempt-b"}[i])
		if err := os.Mkdir(attempt, 0o711); err != nil {
			t.Fatal(err)
		}
		pin := Pin{Directory: "proto", CommitSHA: versions[i]}
		if err := Stage(attempt, []Snapshot{{Pin: pin, Path: snapshot}}); err != nil {
			t.Fatal(err)
		}
		sibling := filepath.Join(attempt, "proto")
		checked, err := os.ReadFile(filepath.Join(sibling, "contract.proto"))
		if err != nil || string(checked) != []string{"contract A\n", "contract B\n"}[i] {
			t.Fatalf("unexpected contract: %s %v", checked, err)
		}
		if info, err := os.Stat(filepath.Join(sibling, "contract.proto")); err != nil || info.Mode().Perm() != 0o444 {
			t.Fatalf("staged sibling permissions: %v %v", info, err)
		}
		if _, err := os.Stat(filepath.Join(sibling, ".git")); !os.IsNotExist(err) {
			t.Fatal("dependency was staged as a writable Git repository")
		}
		pin.CommitSHA = versions[1-i]
		if err := Stage(attempt, []Snapshot{{Pin: pin, Path: snapshot}}); err == nil {
			t.Fatal("another dependency revision was accepted")
		}
	}
}

func TestDependencyPinRejectsTraversalAndDeliveryDirectory(t *testing.T) {
	sha := strings.Repeat("a", 40)
	for _, pins := range [][]Pin{
		{{Directory: "../proto", CommitSHA: sha}}, {{Directory: ".git", CommitSHA: sha}},
		{{Directory: "Checkout", CommitSHA: sha}}, {{Directory: "proto", CommitSHA: "main"}},
		{{Directory: "proto", CommitSHA: sha}, {Directory: "PROTO", CommitSHA: sha}},
	} {
		if ValidPins(pins) {
			t.Fatalf("unsafe dependency pins accepted: %+v", pins)
		}
	}
}
