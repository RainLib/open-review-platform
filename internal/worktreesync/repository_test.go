package worktreesync

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepositorySync(t *testing.T) {
	for _, p := range []string{"../x.go", "a/.env", "config/secrets.yaml", ".git/config", "node_modules/x.js", "AGENTS.md", "x.png", "foo/CONTRIBUTING.md/../x.go", "token.json", "a/credentials.py"} {
		if RepoPath(p) {
			t.Fatal("excluded", p)
		}
	}
	for _, files := range [][]File{
		{{Path: "x.go", Data: []byte{0}}},
		{{Path: "x.ts", Data: []byte("sk-" + strings.Repeat("d", 50))}},
		{{Path: "x.ts", Data: bytes.Repeat([]byte{'a'}, RepoFileBytes+1)}},
		{{Path: "A.ts"}, {Path: "a.ts"}},
		{{Path: "a.ts"}, {Path: "a.ts/sub.ts"}},
	} {
		if ValidRepoFiles(files) {
			t.Fatal("unsupported delta", files[0].Path)
		}
	}
	f := func(text string) []File { return []File{{Path: "a.go", Data: []byte(text)}} }
	state := RepoState{Personal: RepoPeer{Workspace: "dev"}, Cloud: RepoPeer{Workspace: "node"}}
	exchange := func(side string, files []File) LiveReply {
		t.Helper()
		r, e := state.Exchange("test", LiveRequest{Side: side, Files: files})
		if e != nil {
			t.Fatal(e)
		}
		return r
	}
	exchange("personal", f("one"))
	if r := exchange("cloud", nil); len(r.Apply) != 1 {
		t.Fatal("expected addition")
	}
	exchange("personal", nil)
	if state.Converged() {
		t.Fatal("unacknowledged undo")
	}
	if r := exchange("cloud", f("one")); len(r.Restore) != 1 || len(r.Apply) > 0 {
		t.Fatal("resurrected late acknowledgement")
	}
	exchange("cloud", nil)
	if !state.Converged() {
		t.Fatal("failed to return to base")
	}
	exchange("personal", f("local"))
	key := exchange("cloud", f("remote")).Conflicts["a.go"]
	if key == "" || exchange("personal", f("local")).Conflicts["a.go"] != key {
		t.Fatal("no common conflict digest")
	}
	if _, e := state.Exchange("other", LiveRequest{Side: "personal", Files: f("local"), Resolve: key}); e == nil {
		t.Fatal("cross-session resolution")
	}
	key = exchange("cloud", f("newer")).Conflicts["a.go"]
	if _, e := state.Exchange("test", LiveRequest{Side: "personal", Files: f("local"), Resolve: key}); e != nil {
		t.Fatal(e)
	}
	if r := exchange("cloud", f("newer")); len(r.Apply) != 1 || string(r.Apply[0].Data) != "local" {
		t.Fatal("no local winner")
	}
	exchange("cloud", f("local"))
	if !state.Converged() {
		t.Fatal("unconfirmed resolution")
	}

	ctx := t.Context()
	dir := t.TempDir()
	git := func(args ...string) []byte {
		t.Helper()
		c := exec.CommandContext(ctx, "git", args...)
		c.Dir = dir
		c.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
		b, e := c.CombinedOutput()
		if e != nil {
			t.Fatal(e, string(b))
		}
		return b
	}
	put := func(p, v string) {
		if e := os.WriteFile(filepath.Join(dir, p), []byte(v), 0600); e != nil {
			t.Fatal(e)
		}
	}
	git("init", "-q", "--template=", "-b", "demo")
	put("a.go", "base\n")
	put(".gitignore", "ignored.go\n")
	git("add", "-A")
	git("-c", "user.name=Local", "-c", "user.email=dev@example.invalid", "commit", "-qm", "fixture")
	base := strings.TrimSpace(string(git("rev-parse", "HEAD")))
	tree := RepoTree{WatchTree: WatchTree{Dir: dir, Head: base, Branch: "demo"}, Base: base}
	put("a.go", "worker\n")
	put("ignored.go", "private\n")
	patch := git("diff", "--binary", base)
	changes, e := tree.Scan(ctx)
	if e != nil || len(changes) != 1 {
		t.Fatal("discovery", e)
	}
	if e = tree.VerifyPatch(ctx, patch, RepoDigest(changes)); e != nil {
		t.Fatal("valid candidate", e)
	}
	put("a.go", "late\n")
	late, e := tree.Scan(ctx)
	if e != nil || tree.VerifyPatch(ctx, patch, RepoDigest(late)) == nil {
		t.Fatal("stale export")
	}
	if tree.Apply(ctx, changes, LiveReply{Apply: f("late overwrite")}) == nil {
		t.Fatal("overwrote concurrent save")
	}
	if tree.Apply(ctx, late, LiveReply{Apply: []File{{Path: "ignored.go"}}}) == nil {
		t.Fatal("ignored target")
	}
	if e = tree.Apply(ctx, late, LiveReply{Restore: []string{"a.go"}}); e != nil {
		t.Fatal(e)
	}
	if out := git("status", "--porcelain"); len(out) != 0 {
		t.Fatal("index or file changed", string(out))
	}
	if e = os.Symlink("a.go", filepath.Join(dir, "link.go")); e != nil {
		t.Fatal(e)
	}
	if _, e = tree.Scan(ctx); e == nil {
		t.Fatal("symlink source")
	}
}
