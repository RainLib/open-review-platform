package worktreesync

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

type Limits struct {
	Files    int      `json:"max_files"`
	Bytes    int64    `json:"max_bytes"`
	Allowed  []string `json:"allowed,omitempty"`
	Verified bool     `json:"verified"`
	Ready    int      `json:"ready_nodes"`
}

func DefaultLimits() Limits { return Limits{Files: 100, Bytes: 2 << 20} }

func (l Limits) Check(paths []string) error {
	if len(paths) > l.Files {
		return fmt.Errorf("changed files %d exceed adapter limit %d", len(paths), l.Files)
	}
	for _, name := range paths {
		if (l.Verified || len(l.Allowed) > 0) && !AllowedPath(l.Allowed, name) {
			return fmt.Errorf("path not allowed by adapter: %q", name)
		}
	}
	return nil
}

// Estimate the current tree against the frozen base. A later Worker edit may
// change this result. The final staged patch is independently checked.
func (t RepoTree) WithLimits(ctx context.Context, l Limits) (Preflight, error) {
	if l.Files < 1 || l.Bytes < 1 || l.Bytes > 2<<20 {
		return Preflight{}, ErrSnapshot
	}
	p, e := t.checkFiles(ctx, l)
	if e != nil {
		return p, e
	}
	data, e := (repo{dir: t.Dir}).git(ctx, nil, int(l.Bytes)+1, "diff", "--binary", "--no-textconv", "--no-ext-diff", t.Base, "--")
	if e != nil || int64(len(data)) > l.Bytes {
		p.EstimateUnknown = true
		p.add("", "当前补丁超过执行上限或无法估算，请拆分或检查 Git 状态")
	} else {
		p.Estimate = len(data)
	}
	return p, t.Check(ctx)
}

func AllowedPath(patterns []string, value string) bool {
	if value == "" || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\x00\r\n\\") || path.IsAbs(value) || path.Clean(value) != value {
		return false
	}
	lower := strings.ToLower(value)
	basename := path.Base(lower)
	if lower == ".git" || strings.HasPrefix(lower, ".git/") || basename == ".gitignore" || basename == ".gitattributes" || basename == ".gitmodules" || basename == ".env" || strings.HasPrefix(basename, ".env.") || strings.HasSuffix(basename, ".pem") || strings.HasSuffix(basename, ".key") {
		return false
	}
	for _, pattern := range patterns {
		pattern = strings.Trim(strings.TrimSpace(pattern), "/")
		if pattern == value {
			return true
		}
		if strings.HasSuffix(pattern, "/**") && strings.HasPrefix(value, strings.TrimSuffix(pattern, "**")) {
			return true
		}
		if ok, _ := filepath.Match(pattern, value); ok {
			return true
		}
	}
	return false
}
