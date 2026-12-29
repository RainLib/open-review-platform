package worktreesync

import (
	"bytes"
	"context"
	"strconv"
	"strings"
)

// Preflight describes local file eligibility. It never returns blob data or
// grants permission to submit a snapshot.
type Preflight struct {
	Limits          Limits   `json:"limits"`
	EstimateUnknown bool     `json:"estimate_unknown,omitempty"`
	Estimate        int      `json:"estimated_bytes"`
	Paths           int      `json:"paths"`
	Issues          []string `json:"issues"`
	Truncated       bool     `json:"truncated"`
	Committed       int      `json:"committed"`
	Pending         int      `json:"pending"`
}

func (p *Preflight) add(name, reason string) {
	if len(p.Issues) >= 32 {
		p.Truncated = true
		return
	}
	if len(name) > 256 {
		name = name[:256] + "…"
	}
	if name != "" {
		reason = strconv.QuoteToGraphic(name) + " · " + reason
	}
	p.Issues = append(p.Issues, reason)
}

// Only split a failed batch. Keep pathological repositories bounded even
// when the first invalid object is near the end of a large layer.
func (p *Preflight) explain(ctx context.Context, r repo, raw []byte, local bool) {
	parts := bytes.Split(raw, []byte{0})
	if len(parts) > RepoPaths*2+1 {
		p.add("", "单层超过 4096 个路径")
		return
	}
	layer := "已提交"
	if local {
		layer = "工作区"
	}
	var visit func([][]byte)
	visit = func(rows [][]byte) {
		if len(rows) < 2 || p.Truncated {
			return
		}
		files, err := r.files(ctx, append(bytes.Join(rows, []byte{0}), 0), local)
		if err == nil && ValidRepoFiles(files) {
			return
		}
		if len(rows) > 2 {
			before := len(p.Issues)
			m := len(rows) / 4 * 2
			visit(rows[:m])
			visit(rows[m:])
			if len(p.Issues) == before {
				p.add("", layer+"总量超过 8 MiB 或路径冲突")
			}
			return
		}
		name := string(rows[1])
		reason := "不是普通非可执行文件、超过 1 MiB 或不可读"
		switch {
		case !RepoPath(name):
			reason = "路径、敏感名称或扩展名受限"
		case err == nil && len(files) == 1 && ContainsSecret(string(files[0].Data)):
			reason = "内容疑似含凭据"
		case err == nil:
			reason = "二进制或非 UTF-8 文本"
		}
		p.add(name, layer+" · "+reason)
	}
	if len(parts)%2 == 0 {
		p.add("", layer+" Git 状态异常")
		return
	}
	visit(parts[:len(parts)-1])
}

func (t RepoTree) Preflight(ctx context.Context) (Preflight, error) {
	return t.WithLimits(ctx, DefaultLimits())
}
func (t RepoTree) checkFiles(ctx context.Context, l Limits) (Preflight, error) {
	p := Preflight{Issues: []string{}, Limits: l}
	if err := t.Check(ctx); err != nil {
		return p, err
	}
	r := repo{dir: t.Dir}
	s := Snapshot{Base: t.Base, Head: t.Head}
	var e error
	for _, local := range []bool{false, true} {
		before := len(p.Issues)
		files, err := r.layer(ctx, t.Base, t.Head, local, &p)
		if err != nil && len(p.Issues) == before && !p.Truncated {
			return p, err
		}
		if local {
			s.Pending = files
			p.Pending = len(files)
		} else {
			s.Committed = files
			p.Committed = len(files)
		}
	}
	paths := s.Paths()
	p.Paths = len(paths)
	if len(paths) > l.Files {
		p.add("", "变更路径 "+strconv.Itoa(len(paths))+" 个，超过执行上限 "+strconv.Itoa(l.Files)+" 个")
	}
	for _, name := range paths {
		if (l.Verified || len(l.Allowed) > 0) && !AllowedPath(l.Allowed, name) {
			p.add(name, "超出执行器允许路径")
		}
	}
	if t.Head == t.Base {
		p.add("", "回交前需提交并回报新 HEAD")
	} else if len(p.Issues) == 0 && !s.Valid() {
		p.add("", "没有文件变更或两层路径冲突")
	}
	raw, e := r.git(ctx, nil, listingLimit, "ls-files", "--others", "--exclude-standard", "-z")
	if e != nil {
		return p, e
	}
	for _, name := range strings.Split(string(raw), "\x00") {
		if name == "" {
			continue
		}
		if RepoPath(name) {
			p.add(name, "未跟踪，回交前请核对并暂存")
		} else {
			p.add(name, "未跟踪且路径或类型受限")
		}
		if p.Truncated {
			break
		}
	}
	return p, t.Check(ctx)
}
