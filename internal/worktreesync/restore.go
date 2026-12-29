package worktreesync

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// SameRemote accepts a conventional Git origin for exactly the selected
// provider instance, including a self-hosted GitLab subdirectory.
func SameRemote(apiURL, repository, remote string) bool {
	api, e := url.Parse(apiURL)
	if e != nil || api.Host == "" {
		return false
	}
	if strings.HasPrefix(remote, "git@") {
		h, r, ok := strings.Cut(remote[4:], ":")
		if !ok {
			return false
		}
		remote = "ssh://git@" + h + "/" + r
	}
	u, e := url.Parse(remote)
	if e != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "ssh") {
		return false
	}
	host := api.Host
	if host == "api.github.com" {
		host = "github.com"
	}
	prefix := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(api.Path, "/"), "/api/v3"), "/api/v4")
	return strings.EqualFold(host, u.Host) && strings.TrimSuffix(u.Path, ".git") == prefix+"/"+repository
}

// RepositoryReady identifies the exact registered checkout without publishing its path.
func RepositoryReady(ctx context.Context, dir, api, repository string) bool {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == "/" {
		return false
	}
	r := repo{dir: dir}
	if api != "" {
		remote, e := r.git(ctx, nil, 2048, "config", "--local", "--get", "remote.origin.url")
		if e != nil || !SameRemote(api, repository, strings.TrimSpace(string(remote))) {
			return false
		}
	}
	prefix, e := r.git(ctx, nil, 512, "rev-parse", "--show-prefix")
	if e != nil || strings.TrimSpace(string(prefix)) != "" {
		return false
	}
	return true
}

// Prepare never checks out files or updates a ref. The adapter and the
// selected node independently construct the same unreachable starting commit
// with a temporary index. Only Orca creates a worktree from that commit.
func (s Snapshot) Prepare(ctx context.Context, dir, api, repository string) (string, error) {
	if !s.Valid() || !RepositoryReady(ctx, dir, api, repository) {
		return "", ErrSnapshot
	}
	temp, e := os.MkdirTemp("", "orca-sync-")
	if e != nil {
		return "", e
	}
	defer os.RemoveAll(temp)
	r := repo{dir: dir, index: filepath.Join(temp, "index")}
	if _, e = r.git(ctx, nil, 0, "read-tree", s.Base); e != nil {
		return "", e
	}
	for _, set := range [][]File{s.Committed, s.Pending} {
		if len(set) == 0 {
			continue
		}
		// NUL framing preserves Unicode and whitespace. Stage only validated regular
		// blobs into the private index, without applying checkout filters.
		old, e := r.git(ctx, nil, listingLimit, "ls-files", "--stage", "-z")
		if e != nil {
			return "", e
		}
		modes := map[string]string{}
		for _, row := range bytes.Split(old, []byte{0}) {
			if len(row) == 0 {
				continue
			}
			header, name, ok := bytes.Cut(row, []byte{'\t'})
			if !ok || len(header) < 6 {
				return "", ErrSnapshot
			}
			modes[string(name)] = string(header[:6])
		}
		var paths strings.Builder
		n := 0
		for i, f := range set {
			mode := modes[f.Path]
			if mode != "" && mode != "100644" || mode == "" && f.Delete {
				return "", ErrSnapshot
			}
			for _, parent := range parents(f.Path) {
				if modes[parent] != "" {
					return "", ErrSnapshot
				}
			}
			if f.Delete {
				continue
			}
			name := filepath.Join(temp, fmt.Sprintf("blob-%d", i))
			if strings.ContainsAny(name, "\r\n") || os.WriteFile(name, f.Data, 0600) != nil {
				return "", ErrSnapshot
			}
			paths.WriteString(name + "\n")
			n++
		}
		var hashes []string
		if n > 0 {
			data, err := r.git(ctx, []byte(paths.String()), n*42, "hash-object", "-w", "--no-filters", "--stdin-paths")
			hashes = strings.Fields(string(data))
			if err != nil || len(hashes) != n {
				return "", ErrSnapshot
			}
		}
		var records strings.Builder
		for _, f := range set {
			if f.Delete {
				records.WriteString("0 " + strings.Repeat("0", 40) + "\t" + f.Path + "\x00")
				continue
			}
			if !oid.MatchString(hashes[0]) {
				return "", ErrSnapshot
			}
			records.WriteString("100644 " + hashes[0] + "\t" + f.Path + "\x00")
			hashes = hashes[1:]
		}
		if _, e = r.git(ctx, []byte(records.String()), 0, "update-index", "-z", "--index-info"); e != nil {
			return "", e
		}
	}
	raw, e := r.git(ctx, nil, 64, "write-tree")
	tree := strings.TrimSpace(string(raw))
	if e != nil || !oid.MatchString(tree) {
		return "", ErrSnapshot
	}
	// Deterministic identity and timestamp, independent of the developer's machine.
	const ident = "Open Review <sync@openreview.invalid> 946684800 +0000"
	content := fmt.Sprintf("tree %s\nparent %s\nauthor %s\ncommitter %s\n\nOrca handback %s\n", tree, s.Base, ident, ident, s.Digest())
	raw, e = r.git(ctx, []byte(content), 64, "hash-object", "-t", "commit", "-w", "--stdin")
	result := strings.TrimSpace(string(raw))
	if e != nil || !oid.MatchString(result) {
		return "", ErrSnapshot
	}
	return result, nil
}
