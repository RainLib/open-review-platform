package agentnode

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

type place struct{ OrcaSessionID, Kind, State, WorktreeID string }
type envelope struct {
	OK     bool
	Result struct {
		OrcaSessionID  string
		Places, Agents []place
		Truncated      bool
	}
}

var selector = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,199}$`)

func readOrca(parent context.Context, binary string, args ...string) (envelope, error) {
	var response envelope
	if !filepath.IsAbs(binary) {
		return response, errors.New("absolute Orca binary required")
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, append(append([]string{"agent"}, args...), "--json")...)
	for _, v := range os.Environ() {
		k, _, _ := strings.Cut(v, "=")
		if k == "HOME" || k == "PATH" || k == "USER" || k == "TMPDIR" || k == "XDG_RUNTIME_DIR" || strings.HasPrefix(k, "ORCA_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return response, err
	}
	if err = cmd.Start(); err != nil {
		return response, err
	}
	raw, err := io.ReadAll(io.LimitReader(out, 8<<20+1))
	_ = out.Close()
	if cmd.Wait() != nil || err != nil || len(raw) > 8<<20 || json.Unmarshal(raw, &response) != nil || !response.OK {
		return envelope{}, errors.New("Orca status unavailable")
	}
	return response, nil
}

func observed(b store.OrcaBinding, places []place) string {
	state := "unavailable"
	found := false
	for _, p := range places {
		if p.OrcaSessionID != b.Native {
			continue
		}
		if found || p.WorktreeID != b.Worktree || p.Kind != "chat" && p.Kind != "terminal" {
			return "ambiguous"
		}
		found = true
		switch p.State {
		case "working", "waiting", "blocked", "done":
			state = p.State
		default:
			state = "unknown"
		}
	}
	return state
}

func Attach(ctx context.Context, s *store.PostgresStore, n domain.AnalysisNode, binary string, task uuid.UUID, b store.OrcaBinding) (uuid.UUID, error) {
	if !selector.MatchString(b.Native) || b.Worktree == "" || task == uuid.Nil {
		return uuid.Nil, errors.New("task, Orca session and worktree are required")
	}
	r, err := readOrca(ctx, binary, "show", b.Native)
	if err != nil {
		return uuid.Nil, err
	}
	state := observed(b, r.Result.Places)
	if r.Result.OrcaSessionID != b.Native || state == "ambiguous" || state == "unavailable" {
		return uuid.Nil, errors.New("expected a single matching Orca workspace")
	}
	return s.AttachOrca(ctx, n, task, b, state)
}

// Poll once per host, regardless of the number of attached conversations.
// Unlisted, moved or ambiguous agents are never treated as completed.
func Watch(ctx context.Context, s *store.PostgresStore, n domain.AnalysisNode, binary string) error {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		bindings, err := s.OrcaBindings(ctx, n)
		if err != nil {
			return err
		}
		if len(bindings) > 0 {
			r, err := readOrca(ctx, binary, "list")
			for _, b := range bindings {
				state := "unavailable"
				if err == nil && !r.Result.Truncated {
					state = observed(b, r.Result.Agents)
				}
				if err == nil && r.Result.Truncated && selector.MatchString(b.Native) {
					if one, e := readOrca(ctx, binary, "show", b.Native); e == nil && one.Result.OrcaSessionID == b.Native {
						state = observed(b, one.Result.Places)
					}
				}
				if e := s.RecordOrca(ctx, b, state); e != nil {
					return e
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}
