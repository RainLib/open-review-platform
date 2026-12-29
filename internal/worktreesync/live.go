package worktreesync

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Live sessions have a frozen, explicitly selected file list. A missing file
// and an empty file have distinct fingerprints.
type LiveRequest struct {
	Challenge  string   `json:"challenge,omitempty"`
	Discard    bool     `json:"discard,omitempty"`
	Confirm    string   `json:"confirm,omitempty"`
	Repository bool     `json:"repository,omitempty"`
	Worker     bool     `json:"worker,omitempty"`
	Scan       bool     `json:"scan,omitempty"`
	Remote     string   `json:"resolve_remote,omitempty"`
	Side       string   `json:"side"`
	Version    int64    `json:"version"`
	Files      []File   `json:"files,omitempty"`
	Base       []string `json:"base,omitempty"`
	Resolve    string   `json:"resolve,omitempty"`
}
type LiveReply struct {
	Challenge string            `json:"challenge,omitempty"`
	Waiting   bool              `json:"waiting,omitempty"`
	Paths     []string          `json:"paths,omitempty"`
	Restore   []string          `json:"restore,omitempty"`
	Version   int64             `json:"version"`
	Refresh   bool              `json:"refresh,omitempty"`
	Apply     []File            `json:"apply,omitempty"`
	Conflicts map[string]string `json:"conflicts,omitempty"`
}
type LivePeer struct {
	Workspace string
	Branch    string
	Head      string
	Known     []string
	Offered   map[string]string `json:",omitempty"`
	Conflicts map[string]string
}
type LiveState struct {
	Files    []File
	Personal LivePeer
	Cloud    LivePeer
}

func (f File) Hash() string {
	if f.Delete {
		return "-"
	}
	return fmt.Sprintf("%x", sha256.Sum256(f.Data))
}
func Hashes(files []File) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.Hash()
	}
	return out
}

// SelectionDigest lets the second terminal reject a mismatched allowlist
// before reading or uploading any source. The paths are sorted by the caller.
func SelectionDigest(paths []string) string {
	b, _ := json.Marshal(paths)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func ValidSelection(paths []string) bool {
	if len(paths) == 0 || len(paths) > 32 {
		return false
	}
	seen := map[string]bool{}
	for i, p := range paths {
		k := strings.ToLower(p)
		if !validPath(p) || seen[k] || i > 0 && paths[i-1] >= p {
			return false
		}
		seen[k] = true
	}
	for p := range seen {
		for i, c := range p {
			if c == '/' && seen[p[:i]] {
				return false
			}
		}
	}
	return true
}
func ValidLiveFiles(files []File) bool {
	paths := make([]string, len(files))
	for i, f := range files {
		paths[i] = f.Path
	}
	return ValidSelection(paths) && validFiles(files, nil)
}
func (s *LiveState) Peer(side string) *LivePeer {
	switch side {
	case "personal":
		return &s.Personal
	case "cloud":
		return &s.Cloud
	}
	return nil
}
func (s LiveState) ConflictCount() int { return len(s.Personal.Conflicts) + len(s.Cloud.Conflicts) }
func (s LiveState) Converged() bool {
	h := Hashes(s.Files)
	return len(s.Cloud.Offered) == 0 && len(s.Personal.Offered) == 0 && s.ConflictCount() == 0 && slices.Equal(h, s.Personal.Known) && slices.Equal(h, s.Cloud.Known)
}
func conflictToken(session, path, here, there string) string {
	b, _ := json.Marshal([]string{session, path, here, there})
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

// Exchange runs under the handoff lock. A download is acknowledged only
// after a subsequent scan observes it on disk. Never guess after a lost reply.
func (s *LiveState) Exchange(session string, req LiveRequest) (LiveReply, error) {
	var reply LiveReply
	peer := s.Peer(req.Side)
	if peer == nil || !ValidLiveFiles(req.Files) || len(s.Files) != len(req.Files) || len(peer.Known) != len(s.Files) {
		return reply, ErrSnapshot
	}
	var conflicts map[string]string
	resolved := false
	for i, f := range req.Files {
		current := s.Files[i]
		if current.Path != f.Path {
			return LiveReply{}, ErrSnapshot
		}
		here, there, known := f.Hash(), current.Hash(), peer.Known[i]
		// A peer may report an applied download after a newer save or undo.
		// Treat that hash as an acknowledgement, never a fresh upload.
		if here == peer.Offered[f.Path] {
			known = here
			peer.Known[i] = here
		}
		delete(peer.Offered, f.Path)
		switch {
		case here == there:
			peer.Known[i] = here
		case here == known:
			if peer.Offered == nil {
				peer.Offered = make(map[string]string)
			}
			peer.Offered[f.Path] = there
			reply.Apply = append(reply.Apply, current)
		case there == known:
			s.Files[i] = f
			peer.Known[i] = here
		default:
			token := conflictToken(session, f.Path, here, there)
			if req.Resolve == token && peer.Conflicts[f.Path] == token {
				s.Files[i] = f
				peer.Known[i] = here
				resolved = true
			} else {
				if conflicts == nil {
					conflicts = make(map[string]string)
				}
				conflicts[f.Path] = token
			}
		}
	}
	if req.Resolve != "" && !resolved || !ValidLiveFiles(s.Files) {
		return LiveReply{}, ErrSnapshot
	}
	peer.Conflicts = conflicts
	reply.Conflicts = conflicts
	return reply, nil
}
