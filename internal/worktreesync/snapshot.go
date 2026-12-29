// Package worktreesync moves a bounded set of source files, never an entire
// checkout, personal Git directory, environment or commit history.
package worktreesync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

var ErrSnapshot = errors.New("invalid or unsupported personal worktree snapshot")

const MaxBytes = 192 << 10 // Explicit file selection protocol.
const SnapshotBody = RepoBody * 2
const SubmissionBody = SnapshotBody + (1 << 20)

var oid = regexp.MustCompile("^[a-f0-9]{40}$")
var source = regexp.MustCompile(`^([a-zA-Z0-9_][a-zA-Z0-9_.-]*/)*[a-zA-Z0-9_][a-zA-Z0-9_.-]*\.(go|ts|tsx|js|jsx|java|kt|rs|py|cs|vue|css|md|html|swift|rb|cpp|h)$`)

type File struct {
	Change string `json:"change,omitempty"`
	Path   string `json:"path"`
	Delete bool   `json:"delete,omitempty"`
	Data   []byte `json:"data,omitempty"`
}
type Snapshot struct {
	Base      string `json:"base"`
	Head      string `json:"head"`
	Committed []File `json:"committed"`
	Pending   []File `json:"pending,omitempty"`
}

func (s Snapshot) Digest() string {
	raw, _ := json.Marshal(s)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}
func (s Snapshot) CommittedDigest() string { s.Pending = nil; return s.Digest() }
func (s Snapshot) Marker() string          { return "Worktree SHA-256 " + s.Digest() + "." }
func (s Snapshot) Paths() []string {
	var list []string
	for _, files := range [][]File{s.Committed, s.Pending} {
		for _, f := range files {
			list = append(list, f.Path)
		}
	}
	slices.Sort(list)
	return slices.Compact(list)
}
func validPath(p string) bool {
	return len(p) <= 180 && source.MatchString(p) && !strings.EqualFold(path.Base(p), "AGENTS.md") && !strings.EqualFold(path.Base(p), "SKILL.md")
}
func (s Snapshot) Valid() bool {
	if !oid.MatchString(s.Base) || !oid.MatchString(s.Head) || s.Head == s.Base || len(s.Committed)+len(s.Pending) == 0 {
		return false
	}
	if !ValidRepoFiles(s.Committed) || !ValidRepoFiles(s.Pending) {
		return false
	}
	// A path may be edited twice. Do not allow case or file/directory aliases.
	for _, files := range [][]File{s.Committed, s.Pending} {
		for _, f := range files {
			if f.Change != "" && (f.Delete || f.Change != "add" && f.Change != "modify") {
				return false
			}
		}
	}
	names := map[string]string{}
	for _, name := range s.Paths() {
		key := strings.ToLower(name)
		if names[key] != "" {
			return false
		}
		names[key] = name
	}
	for k := range names {
		for _, p := range parents(k) {
			if names[p] != "" {
				return false
			}
		}
	}
	return true
}

func validFiles(committed, pending []File) bool {
	total := 0
	aliases := map[string]string{}
	for _, files := range [][]File{committed, pending} {
		last := ""
		for _, f := range files {
			total += len(f.Data)
			key := strings.ToLower(f.Path)
			if f.Path <= last || !validPath(f.Path) || aliases[key] != "" && aliases[key] != f.Path || total > MaxBytes || f.Delete && len(f.Data) != 0 || !utf8.Valid(f.Data) || bytes.IndexByte(f.Data, 0) >= 0 || ContainsSecret(string(f.Data)) {
				return false
			}
			aliases[key] = f.Path
			last = f.Path
		}
	}
	return true
}

// Git plumbing uses an isolated environment. Never fetch missing objects,
// interpret a replacement ref or inherit an unrelated checkout/index.
type repo struct{ dir, index string }

func (r repo) git(ctx context.Context, input []byte, limit int, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "core.splitIndex=false", "-c", "core.sparseCheckout=false"}, args...)...)
	cmd.Dir = r.dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1", "GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0", "GIT_LITERAL_PATHSPECS=1", "GIT_OPTIONAL_LOCKS=0"}
	if r.index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+r.index)
	}
	if len(args) > 0 && args[0] == "check-ignore" {
		cmd.Env = append(cmd.Env, "GIT_LITERAL_PATHSPECS=0")
	}
	cmd.Stdin = bytes.NewReader(input)
	pipe, e := cmd.StdoutPipe()
	if e != nil || cmd.Start() != nil {
		return nil, ErrSnapshot
	}
	raw, e := io.ReadAll(io.LimitReader(pipe, int64(limit)+1))
	if e != nil || len(raw) > limit {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, ErrSnapshot
	}
	if err := cmd.Wait(); err != nil && !(len(args) > 0 && args[0] == "check-ignore" && cmd.ProcessState.ExitCode() == 1) {
		return nil, ErrSnapshot
	}
	return raw, nil
}

func Capture(ctx context.Context, dir, base, head string, include bool) (*Snapshot, error) {
	if !oid.MatchString(base) || !oid.MatchString(head) || head == base {
		return nil, ErrSnapshot
	}
	r := repo{dir: dir}
	s := &Snapshot{Base: base, Head: head}
	var e error
	s.Committed, e = r.layer(ctx, base, head, false, nil)
	if e != nil {
		return nil, e
	}
	if include {
		s.Pending, e = r.layer(ctx, base, head, true, nil)
		if e != nil {
			return nil, e
		}
	}
	if !s.Valid() {
		return nil, ErrSnapshot
	}
	return s, nil
}

func (r repo) layer(ctx context.Context, base, head string, local bool, report *Preflight) ([]File, error) {
	args := []string{"diff-tree", "--raw", "-z", "-r", "--no-renames", "--no-abbrev", "--no-commit-id", base, head, "--"}
	if local {
		args = []string{"diff-index", "--raw", "-z", "--no-renames", "--no-abbrev", "--ignore-submodules=none", head, "--"}
	}
	raw, e := r.git(ctx, nil, listingLimit, args...)
	if e != nil {
		return nil, e
	}
	files, e := r.files(ctx, raw, local)
	if report != nil && (e != nil || !ValidRepoFiles(files)) {
		report.explain(ctx, r, raw, local)
	}
	return files, e
}

func (r repo) files(ctx context.Context, raw []byte, local bool) ([]File, error) {
	var out []File
	left := RepoBytes
	parts := bytes.Split(raw, []byte{0})
	if len(parts)%2 != 1 || len(parts) > RepoPaths*2+1 || len(parts[len(parts)-1]) != 0 {
		return nil, ErrSnapshot
	}
	var input strings.Builder
	var blobs []string
	for i := 0; i+1 < len(parts); i += 2 {
		fields := strings.Fields(string(parts[i]))
		p := string(parts[i+1])
		if len(fields) != 5 || !RepoPath(p) || fields[0] != ":100644" && fields[0] != ":000000" || fields[1] != "100644" && fields[1] != "000000" || !slices.Contains([]string{"A", "M", "D"}, fields[4]) {
			return nil, ErrSnapshot
		}
		f := File{Path: p, Delete: fields[4] == "D"}
		if !f.Delete {
			f.Change = "modify"
			if fields[0] == ":000000" {
				f.Change = "add"
			}
		}
		if !f.Delete {
			if local {
				var e error
				f.Data, e = readLocal(r.dir, p, min(left, RepoFileBytes))
				if e != nil {
					return nil, e
				}
				left -= len(f.Data)
			} else {
				if !oid.MatchString(fields[3]) {
					return nil, ErrSnapshot
				}
				blobs = append(blobs, fields[3])
				input.WriteString(fields[3] + "\n")
			}
		}
		out = append(out, f)
	}
	// Batch immutable object reads. Reject oversized or unexpected records before
	// slicing the response. No path or revision expression enters the batch.
	if len(blobs) > 0 {
		data, e := r.git(ctx, []byte(input.String()), RepoBytes+128*len(blobs), "cat-file", "--batch")
		if e != nil {
			return nil, e
		}
		for i := range out {
			if out[i].Delete {
				continue
			}
			header, body, ok := bytes.Cut(data, []byte{'\n'})
			fields := strings.Fields(string(header))
			if !ok || len(fields) != 3 || fields[0] != blobs[0] || fields[1] != "blob" {
				return nil, ErrSnapshot
			}
			n, e := strconv.Atoi(fields[2])
			if e != nil || n < 0 || n > min(left, RepoFileBytes) || len(body) <= n || body[n] != '\n' {
				return nil, ErrSnapshot
			}
			out[i].Data = body[:n:n]
			data = body[n+1:]
			blobs = blobs[1:]
			left -= n
		}
		if len(data) != 0 {
			return nil, ErrSnapshot
		}
	}
	slices.SortFunc(out, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}
func readLocal(dir, p string, limit int) ([]byte, error) {
	root, e := os.OpenRoot(dir)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	for name := p; name != "."; name = path.Dir(name) {
		st, e := root.Lstat(name)
		if e != nil || st.Mode()&os.ModeSymlink != 0 || name == p && (!st.Mode().IsRegular() || st.Mode().Perm()&0111 != 0 || st.Size() > int64(limit)) {
			return nil, ErrSnapshot
		}
	}
	f, e := root.Open(p)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() {
		return nil, ErrSnapshot
	}
	data, e := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if e != nil || len(data) > limit {
		return nil, ErrSnapshot
	}
	return data, nil
}

var agentPatchSecretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
	regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{30,}`),
	regexp.MustCompile(`github_pat_[A-Za-z0-9_]{40,}`),
	regexp.MustCompile(`glpat-[A-Za-z0-9_-]{20,}`),
	regexp.MustCompile(`sk-[A-Za-z0-9_-]{20,}`),
}

func ContainsSecret(added string) bool {
	if strings.Contains(added, "-----BEGIN ") && strings.Contains(added, "PRIVATE KEY-----") {
		return true
	}
	for _, pattern := range agentPatchSecretPatterns {
		if pattern.MatchString(added) {
			return true
		}
	}
	return false
}
