package store

import (
	"context"
	"errors"
	"github.com/RainLib/open-review-platform/internal/worktreesync"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/agenttasksource/identity"
	"github.com/google/uuid"
)

// MirrorSource is supplied by a trusted scheduler, never by a browser.
// Only the explicit local fixture mode accepts a filesystem source.
type MirrorSource struct {
	identity.RepositoryIdentity
	Tenant uuid.UUID `json:"tenant"`
	Local  string    `json:"local,omitempty"`
	Helper string    `json:"credential_helper,omitempty"`
}

func (s MirrorSource) origin(local bool) (string, error) {
	if !s.Valid() || s.Tenant == uuid.Nil || !strings.HasPrefix(s.APIBaseURL, "https://") {
		return "", ErrSkillPolicy
	}
	if local {
		if !filepath.IsAbs(s.Local) || s.Helper != "" {
			return "", ErrSkillPolicy
		}
		return s.Local, nil
	}
	if s.Local != "" || s.Helper != "" && (!filepath.IsAbs(s.Helper) || strings.ContainsAny(s.Helper, " \t\n\r;&|$<>\x60'\"()\\*?[]{}")) {
		return "", ErrSkillPolicy
	}
	base := strings.TrimSuffix(s.APIBaseURL, "/api/v4")
	if s.Provider == "github" {
		if s.APIBaseURL == "https://api.github.com" {
			base = "https://github.com"
		} else if strings.HasSuffix(s.APIBaseURL, "/api/v3") {
			base = strings.TrimSuffix(s.APIBaseURL, "/api/v3")
		} else {
			return "", ErrSkillPolicy
		}
	} else if base == s.APIBaseURL {
		return "", ErrSkillPolicy
	}
	return base + "/" + s.Repository + ".git", nil
}

type mirrorGit func(...string) (string, error)

func SyncOrcaMirror(ctx context.Context, root string, source MirrorSource, local bool, db *PostgresStore) error {
	origin, e := source.origin(local)
	if e != nil || !filepath.IsAbs(root) {
		return ErrSkillPolicy
	}
	dir := filepath.Join(root, source.Tenant.String(), skillMirrorKey(source.APIBaseURL, source.Repository))
	if e = os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	run := func(args ...string) (string, error) {
		protocol := "https"
		if local {
			protocol = "file"
		}
		flags := []string{"-c", "core.hooksPath=/dev/null", "-c", "http.followRedirects=false", "-c", "gc.auto=0", "-c", "credential.useHttpPath=true", "-c", "credential.helper=" + source.Helper}
		cmd := exec.CommandContext(ctx, "git", append(flags, args...)...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1", "GIT_ALLOW_PROTOCOL=" + protocol, "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CEILING_DIRECTORIES=" + filepath.Dir(dir)}
		b, err := cmd.Output()
		return strings.TrimSpace(string(b)), err
	}
	if _, e = os.Stat(filepath.Join(dir, "HEAD")); errors.Is(e, os.ErrNotExist) {
		if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
			return ErrSkillPolicy
		}
		if _, e = run("init", "--bare", "--template=", "."); e != nil {
			return e
		}
	}
	if bare, e := run("rev-parse", "--is-bare-repository"); e != nil || bare != "true" {
		return ErrSkillPolicy
	}
	// Fetch only into a private ref namespace. Never rewrite imported versions.
	if _, e = run("fetch", "--atomic", "--prune", "--no-tags", "--no-recurse-submodules", "--no-write-fetch-head", "--", origin, "+refs/heads/*:refs/openreview/heads/*", "+refs/tags/*:refs/openreview/tags/*"); e != nil {
		return e
	}
	if db != nil {
		return db.checkPersonalMirror(ctx, source, dir, run)
	}
	return nil
}

func (s *PostgresStore) checkPersonalMirror(ctx context.Context, scope MirrorSource, dir string, run mirrorGit) error {
	rows, e := s.pool.Query(ctx, `SELECT DISTINCT ON (h.id) r.id,h.task_id,r.branch,r.head_sha,b.head_sha,coalesce(t.source_base_sha,'')
 FROM orca_personal_receipts r JOIN agent_handoff_requests h ON h.id=r.handoff_id
 JOIN orca_personal_receipts b ON b.handoff_id=h.id AND b.action='bind' AND b.branch=r.branch
 JOIN agent_tasks t ON t.id=h.task_id JOIN provider_installations i ON i.id=t.installation_id AND i.active
 WHERE h.state='ready' AND r.action='report' AND t.tenant_id=$1 AND t.provider=$2 AND t.api_base_url=$3 AND t.repository=$4
 ORDER BY h.id,r.created_at DESC,r.id DESC`, scope.Tenant, scope.Provider, scope.APIBaseURL, scope.Repository)
	if e != nil {
		return e
	}
	type receipt struct {
		id, task                 uuid.UUID
		branch, head, bind, base string
	}
	var list []receipt
	for rows.Next() {
		var r receipt
		if e = rows.Scan(&r.id, &r.task, &r.branch, &r.head, &r.bind, &r.base); e != nil {
			rows.Close()
			return e
		}
		list = append(list, r)
	}
	if e = rows.Err(); e != nil {
		return e
	}
	for _, r := range list {
		state := "head_mismatch"
		ref := "refs/openreview/heads/" + r.branch
		if _, err := run("check-ref-format", ref); err == nil {
			if head, err := run("rev-parse", "--verify", ref+"^{commit}"); err == nil && head == r.head {
				state = "base_mismatch"
				if personalHead.MatchString(r.base) {
					if _, err = run("merge-base", "--is-ancestor", r.base, r.bind); err == nil {
						if _, err = run("merge-base", "--is-ancestor", r.bind, r.head); err == nil {
							state = "matched"
						}
					}
				} else {
					state = "base_unknown"
				}
			}
		}
		var manifest *string
		if state == "matched" {
			if snap, err := worktreesync.Capture(ctx, dir, r.base, r.head, false); err == nil {
				hash := snap.CommittedDigest()
				manifest = &hash
			}
		}
		_, e = s.pool.Exec(ctx, `WITH prior AS (SELECT id,mirror_state FROM orca_personal_receipts WHERE id=$1 FOR UPDATE),
 checked AS(UPDATE orca_personal_receipts r SET mirror_state=$2,mirror_checked_at=now(),mirror_manifest=$5 FROM prior p WHERE r.id=p.id RETURNING p.mirror_state)
 INSERT INTO orca_operations_events(tenant_id,task_id,object_id,kind,state,actor)
 SELECT $3,$4,$1,'personal',$2,'system:mirror' FROM checked WHERE mirror_state<>$2`, r.id, state, scope.Tenant, r.task, manifest)
		if e != nil {
			return e
		}
	}
	return nil
}
