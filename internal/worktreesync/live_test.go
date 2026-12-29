package worktreesync

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorktreeWatch(t *testing.T) {
	for _, paths := range [][]string{{"A.go", "a.go"}, {"a.go", "a.go/x.go"}, {"../x.go"}, {"x.go", "x.go"}, {".git/x.go"}, {"*.go"}, {"AGENTS.md"}} {
		if ValidSelection(paths) {
			t.Fatal("unsafe selection", paths)
		}
	}
	if (File{}).Hash() == (File{Delete: true}).Hash() {
		t.Fatal("empty file is not a deletion")
	}
	file := func(value string) File { return File{Path: "demo.go", Data: []byte(value)} }
	state := LiveState{Files: []File{file("original")}}
	state.Personal.Known = Hashes(state.Files)
	state.Cloud.Known = Hashes(state.Files)
	exchange := func(side, content, resolve string) (LiveReply, error) {
		return state.Exchange("session", LiveRequest{Side: side, Files: []File{file(content)}, Resolve: resolve})
	}
	if _, e := exchange("personal", "new", ""); e != nil {
		t.Fatal(e)
	}
	if r, e := exchange("cloud", "original", ""); e != nil || len(r.Apply) != 1 || state.Converged() {
		t.Fatal("lost response should not acknowledge download")
	}
	if _, e := exchange("personal", "original", ""); e != nil || state.Converged() {
		t.Fatal("undo with outstanding download", e)
	}
	if r, e := exchange("cloud", "new", ""); e != nil || len(r.Apply) != 1 || r.Apply[0].Hash() != file("original").Hash() {
		t.Fatal("delayed acknowledgement resurrected an undone edit", e)
	}
	if _, e := exchange("cloud", "original", ""); e != nil || !state.Converged() {
		t.Fatal("reverted download not acknowledged", e)
	}
	if _, e := exchange("personal", "new", ""); e != nil {
		t.Fatal(e)
	}
	r, e := exchange("cloud", "local", "")
	key := r.Conflicts["demo.go"]
	if e != nil || key == "" || len(r.Apply) > 0 {
		t.Fatal("concurrent edit")
	}
	if _, e = exchange("cloud", "newer", key); e == nil {
		t.Fatal("stale conflict confirmation")
	}
	if _, e = exchange("cloud", "local", key); e != nil || state.ConflictCount() != 0 {
		t.Fatal("explicit resolution", e)
	}
	if _, e = exchange("personal", "local", ""); e != nil || !state.Converged() {
		t.Fatal("did not converge")
	}
	ctx := t.Context()
	dir := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(b))
		}
		return strings.TrimSpace(string(b))
	}
	put := func(p, data string) {
		if err := os.WriteFile(filepath.Join(dir, p), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "--template=", "-b", "demo")
	put("demo.go", "original")
	put(".gitignore", "ignored.go\n")
	git("add", "-A")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "base")
	tree := WatchTree{Dir: dir, Head: git("rev-parse", "HEAD"), Branch: "demo", Paths: []string{"ignored.go"}}
	if tree.Check(ctx) == nil {
		t.Fatal("ignored file")
	}
	tree.Paths = []string{"link/x.go"}
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if _, e = tree.Scan(); e == nil {
		t.Fatal("symlink parent")
	}
	tree.Paths = []string{"demo.go"}
	before, e := tree.Scan()
	if e != nil {
		t.Fatal(e)
	}
	put("demo.go", "concurrent")
	updates := []File{file("incoming")}
	if e = tree.Apply(ctx, before, updates); !errors.Is(e, ErrEdited) {
		t.Fatal("concurrent save", e)
	}
	if e = tree.Apply(ctx, before, []File{{Path: "other.go"}}); e == nil {
		t.Fatal("unsolicited file")
	}
	after, e := tree.Scan()
	if e != nil || after[0].Hash() != file("concurrent").Hash() {
		t.Fatal("lost edit")
	}
	git("checkout", "-qb", "other")
	if tree.Apply(ctx, after, updates) == nil {
		t.Fatal("changed branches")
	}
}
