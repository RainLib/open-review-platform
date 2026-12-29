package worktreesync

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorktreeSync(t *testing.T) {
	ctx := t.Context()
	src, dst := t.TempDir(), t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ALLOW_PROTOCOL=file"}
		raw, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v %s", args, raw)
		}
		return strings.TrimSpace(string(raw))
	}
	write := func(p, data string) {
		t.Helper()
		if e := os.WriteFile(filepath.Join(src, p), []byte(data), 0600); e != nil {
			t.Fatal(e)
		}
	}
	commit := func() string {
		git(src, "add", "-A")
		git(src, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "fixture")
		return git(src, "rev-parse", "HEAD")
	}
	git(src, "init", "--template=", "-q")
	write("old.go", "old\n")
	write("a.go", "initial\n")
	write("untouched.go", "remain\n")
	base := commit()
	git(src, "clone", "--no-local", src, dst)
	git(dst, "remote", "set-url", "origin", "git@forge.invalid:sub/team/repo.git")
	git(src, "rm", "old.go")
	write("a.go", "committed\n")
	write("b.go", "new\n")
	head := commit()
	clean, e := Capture(ctx, src, base, head, false)
	if e != nil || len(clean.Committed) != 3 {
		t.Fatal(clean, e)
	}
	write("a.go", "work in progress\n")
	write("add.go", "staged\n")
	git(src, "add", "add.go")
	git(src, "rm", "b.go")
	before := git(src, "status", "--porcelain")
	snap, e := Capture(ctx, src, base, head, true)
	if e != nil || len(snap.Pending) != 3 || snap.Digest() == clean.Digest() || snap.CommittedDigest() != clean.Digest() {
		t.Fatal(snap, e)
	}
	api := "https://forge.invalid/sub/api/v4"
	git(src, "remote", "add", "origin", "git@forge.invalid:sub/team/repo.git")
	tree := RepoTree{WatchTree: WatchTree{Dir: src, Head: head, API: api, Repository: "team/repo"}, Base: base}
	report, err := tree.Preflight(ctx)
	if err != nil || len(report.Issues) != 0 || report.Pending != 3 || report.Committed != 3 {
		t.Fatal(report, err)
	}
	write("新文件.sql", "untracked")
	write("add.go", "binary\x00bytes")
	report, err = tree.Preflight(ctx)
	if err != nil || !strings.Contains(strings.Join(report.Issues, " "), "新文件.sql") || !strings.Contains(strings.Join(report.Issues, " "), "二进制") {
		t.Fatal(report, err)
	}
	write("add.go", "staged\n")
	if err = os.Remove(filepath.Join(src, "新文件.sql")); err != nil {
		t.Fatal(err)
	}
	if _, e = snap.Prepare(ctx, dst, api, "other/repo"); e == nil {
		t.Fatal("wrong remote")
	}
	git(dst, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "status", "--porcelain")
	start, e := snap.Prepare(ctx, dst, api, "team/repo")
	if e != nil {
		t.Fatal(e)
	}
	again, e := snap.Prepare(ctx, src, "", "")
	if e != nil || again != start || git(src, "status", "--porcelain") != before || git(dst, "status", "--porcelain") != "" || git(dst, "rev-parse", "HEAD") != base || git(dst, "rev-parse", start+"^") != base {
		t.Fatal("checkout modified or commit is not reproducible", e)
	}
	if git(dst, "ls-tree", "--name-only", start) != "a.go\nadd.go\nuntouched.go" || git(dst, "show", start+":a.go") != "work in progress" || git(dst, "show", start+":add.go") != "staged" {
		t.Fatal("missing content")
	}
	for _, bad := range []File{{Path: "../x.go"}, {Path: ".env"}, {Path: "AGENTS.md"}, {Path: "dir/.git/a.go"}, {Path: "link.go", Data: []byte{0}}, {Path: "large.ts", Data: bytes.Repeat([]byte{'x'}, RepoFileBytes+1)}, {Path: "file.ts", Data: []byte("sk-" + strings.Repeat("a", 32))}} {
		check := *clean
		check.Committed = []File{bad}
		if check.Valid() {
			t.Fatal("invalid data allowed", bad.Path)
		}
	}
	for i := 0; i < 45; i++ {
		write(fmt.Sprintf("引用%d.ts", i), strings.Repeat("x", 7000))
	}
	write("迁移.sql", "select 1;")
	next := commit()
	large, e := Capture(ctx, src, base, next, false)
	if e != nil {
		t.Fatal(e)
	}
	if !large.Valid() || len(large.Paths()) < 45 {
		t.Fatal("missing large snapshot")
	}
	recovered, e := large.Prepare(ctx, dst, api, "team/repo")
	if e != nil || git(dst, "rev-parse", recovered+"^{tree}") != git(src, "rev-parse", next+"^{tree}") {
		t.Fatal("restore differs from mirror", e)
	}
	head = next
	if err := os.Symlink("untouched.go", filepath.Join(src, "link.go")); err != nil {
		t.Fatal(err)
	}
	git(src, "add", "link.go")
	if _, e = Capture(ctx, src, base, head, true); e == nil {
		t.Fatal("symlink allowed")
	}
}
