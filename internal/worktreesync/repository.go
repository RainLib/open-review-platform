package worktreesync

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Repository sessions exchange the delta against an immutable shared Git
// commit. Absence from a complete scan means "at base", never "delete".
const (
	RepoBytes     = 8 << 20
	RepoFileBytes = 1 << 20
	RepoPaths     = 4096
	RepoBody      = 16 << 20
	atBase        = "="
)

var repoName = regexp.MustCompile(`^[\pL\pN_@+()-][\pL\pN_@+(). -]*$`)
var textSource = regexp.MustCompile(`\.(go|ts|tsx|js|jsx|mjs|cjs|java|kt|rs|py|cs|vue|css|scss|less|md|mdx|html|swift|rb|cpp|h|c|hpp|cc|proto|graphql|sql|json|yaml|yml|toml|xml|txt|svelte|dart|scala|php|lua|sh|gradle|mod|sum|lock)$`)
var sensitiveName = regexp.MustCompile(`(?i)(^|[-_.])(secrets?|credentials?|passwords?|tokens?|private[-_]?key|kubeconfig|auth|id_rsa|env)([-_.]|$)`)

func RepoPath(p string) bool {
	if len(p) > 256 || !utf8.ValidString(p) {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if !repoName.MatchString(part) || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
		switch strings.ToLower(part) {
		case "node_modules", "dist", "build", "vendor", "target", "coverage", "__pycache__", "out", "agents.md", "skill.md", "claude.md", "gemini.md":
			return false
		}
	}
	name := strings.ToLower(path.Base(p))
	if sensitiveName.MatchString(name) {
		return false
	}
	return textSource.MatchString(name) || name == "makefile" || name == "dockerfile" || name == "license" || name == "readme"
}

func ValidRepoFiles(files []File) bool {
	if len(files) > RepoPaths {
		return false
	}
	size := 0
	last := ""
	names := map[string]bool{}
	for _, f := range files {
		size += len(f.Data)
		k := strings.ToLower(f.Path)
		if !RepoPath(f.Path) || f.Path <= last || names[k] || size > RepoBytes || len(f.Data) > RepoFileBytes || f.Delete && len(f.Data) != 0 || !utf8.Valid(f.Data) || bytes.IndexByte(f.Data, 0) >= 0 || ContainsSecret(string(f.Data)) {
			return false
		}
		names[k] = true
		last = f.Path
	}
	for k := range names {
		for _, p := range parents(k) {
			if names[p] {
				return false
			}
		}
	}
	return true
}

func RepoDigest(files []File) string {
	h := sha256.New()
	for _, f := range files {
		fmt.Fprintf(h, "%s\x00%s\x00", f.Path, f.Hash())
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

type RepoPeer struct {
	Workspace, Branch, Head string
	Files                   []File
	// Hashes offered for download, pending a subsequent on-disk observation.
	Offered map[string]string `json:",omitempty"`
}
type RepoState struct {
	Personal, Cloud RepoPeer
	Common          map[string]string
	Conflicts       map[string]string
	Winners         map[string]string
}

func (s *RepoState) Peer(side string) *RepoPeer {
	switch side {
	case "personal":
		return &s.Personal
	case "cloud":
		return &s.Cloud
	}
	return nil
}
func (s *RepoState) Converged() bool {
	return s.Cloud.Workspace != "" && len(s.Conflicts) == 0 && len(s.Personal.Offered) == 0 && len(s.Cloud.Offered) == 0 && RepoDigest(s.Personal.Files) == RepoDigest(s.Cloud.Files)
}
func fileMap(files []File) map[string]File {
	m := make(map[string]File, len(files))
	for _, f := range files {
		m[f.Path] = f
	}
	return m
}
func repoHash(f File) string {
	if f.Path == "" {
		return atBase
	}
	return f.Hash()
}
func (s *RepoState) Count() int {
	m := fileMap(s.Personal.Files)
	for _, f := range s.Cloud.Files {
		m[f.Path] = f
	}
	return len(m)
}

// Each endpoint retains its own unmerged bytes. A choice is valid for exactly
// the two observed contents, regardless of which side detected the conflict.
func (s *RepoState) Exchange(session string, req LiveRequest) (LiveReply, error) {
	var reply LiveReply
	me := s.Peer(req.Side)
	if me == nil || !ValidRepoFiles(req.Files) || req.Resolve != "" && req.Remote != "" {
		return reply, ErrSnapshot
	}
	other := &s.Cloud
	if me == other {
		other = &s.Personal
	}
	me.Files = req.Files
	if s.Common == nil {
		s.Common = map[string]string{}
	}
	if s.Winners == nil {
		s.Winners = map[string]string{}
	}
	if me.Offered == nil {
		me.Offered = map[string]string{}
	}
	mine, theirs := fileMap(me.Files), fileMap(other.Files)
	names := map[string]bool{}
	for p := range mine {
		names[p] = true
	}
	for p := range theirs {
		names[p] = true
	}
	for _, m := range []map[string]string{s.Common, me.Offered, other.Offered, s.Conflicts} {
		for p := range m {
			names[p] = true
		}
	}
	paths := make([]string, 0, len(names))
	lower := map[string]bool{}
	for p := range names {
		k := strings.ToLower(p)
		if lower[k] {
			return reply, ErrSnapshot
		}
		lower[k] = true
		paths = append(paths, p)
	}
	for k := range lower {
		for _, parent := range parents(k) {
			if lower[parent] {
				return reply, ErrSnapshot
			}
		}
	}
	slices.Sort(paths)
	conflicts := map[string]string{}
	resolved := false
	for _, p := range paths {
		a, b := repoHash(mine[p]), repoHash(theirs[p])
		common := s.Common[p]
		if common == "" {
			common = atBase
		}
		if me.Offered[p] == a {
			// This is an acknowledgement, including when the sender has since undone the edit.
			common = a
			s.Common[p] = a
		}
		delete(me.Offered, p)
		if a == b {
			if a == atBase {
				delete(s.Common, p)
			} else {
				s.Common[p] = a
			}
			delete(s.Winners, p)
			continue
		}
		if a != common && b != common {
			first, second := a, b
			if req.Side == "cloud" {
				first, second = b, a
			}
			token := conflictToken(session, p, first, second)
			conflicts[p] = token
			if s.Conflicts[p] != token {
				delete(s.Winners, p)
			} else if req.Resolve == token || req.Remote == token {
				winner := req.Side
				if req.Remote == token {
					if winner == "personal" {
						winner = "cloud"
					} else {
						winner = "personal"
					}
				}
				s.Winners[p] = winner
				resolved = true
			}
			if s.Winners[p] == "" {
				continue
			}
			if s.Winners[p] == req.Side {
				continue
			}
		} else {
			delete(s.Winners, p)
			if a != common {
				continue
			}
		}
		if b == atBase {
			reply.Restore = append(reply.Restore, p)
		} else {
			reply.Apply = append(reply.Apply, theirs[p])
		}
		me.Offered[p] = b
	}
	if (req.Resolve != "" || req.Remote != "") && !resolved {
		return LiveReply{}, ErrSnapshot
	}
	s.Conflicts = conflicts
	reply.Conflicts = map[string]string{}
	for p, token := range conflicts {
		if s.Winners[p] == "" {
			reply.Conflicts[p] = token
		}
	}
	return reply, nil
}

func (s *RepoState) Marshal() []byte { b, _ := json.Marshal(s); return b }
