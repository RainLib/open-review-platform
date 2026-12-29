package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

var errDraft = errors.New("requires the matching reported commit, verified mirror and explicit --confirm HEAD")

type forgeCall func(string, ...string) ([]byte, error)

// A developer uses their local forge login. Never push a branch or retry an
// uncertain creation. The normal review and acceptance checks still apply.
func draftRequest(t personalTask, branch, head, confirm string, call forgeCall) (json.RawMessage, error) {
	if t.Transfer != "ready" || t.Receipt != "report" || t.Mirror != "matched" || t.Decision != "" || t.CloudRequested != "" || head != confirm || t.Head != head || t.Branch != branch ||
		!regexp.MustCompile("^[0-9a-f]{40}$").MatchString(head) || branch == t.BaseRef || t.BaseRef == "" || strings.HasPrefix(branch, "agent/") {
		return nil, errDraft
	}
	api, e := url.Parse(t.API)
	if e != nil || api.Scheme != "https" || api.User != nil || api.Hostname() == "" || api.RawQuery != "" || api.Fragment != "" || api.ForceQuery || api.RawPath != "" || strings.Contains(t.API, "#") {
		return nil, errDraft
	}
	for _, s := range []string{branch, t.BaseRef, t.Repository} {
		if !regexp.MustCompile("^[A-Za-z0-9_][A-Za-z0-9_./-]*$").MatchString(s) || strings.Contains(s, "..") || strings.Contains(s, "//") {
			return nil, errDraft
		}
	}
	host := api.Host
	title := "Open Review " + t.ID.String()
	if t.Provider == "github" {
		if host == "api.github.com" {
			host = "github.com"
		} else if strings.TrimSuffix(api.Path, "/") != "/api/v3" {
			return nil, errDraft
		}
		repo := "repos/" + t.Repository
		data, e := call("gh", "api", "--hostname", host, repo+"/git/ref/heads/"+branch)
		var ref struct{ Object struct{ SHA string } }
		if e != nil || json.Unmarshal(data, &ref) != nil || ref.Object.SHA != head {
			return nil, errDraft
		}
		data, e = call("gh", "api", "--hostname", host, "--method", "POST", repo+"/pulls", "-f", "head="+branch, "-f", "base="+t.BaseRef, "-f", "title="+title, "-F", "draft=true")
		var result struct {
			Draft  bool
			Number int
			Head   struct{ SHA string }
			Base   struct{ Ref string }
		}
		if e == nil && json.Unmarshal(data, &result) == nil && result.Draft && result.Number > 0 && result.Head.SHA == head && result.Base.Ref == t.BaseRef {
			return json.Marshal(map[string]any{"number": result.Number, "head": head})
		}
	} else if t.Provider == "gitlab" {
		// Absolute URLs preserve the registered instance even when multiple
		// installations share one glab hostname and the same project path.
		path := strings.TrimSuffix(api.Path, "/")
		if !strings.HasSuffix(path, "/api/v4") || strings.Trim(t.Repository, "/") != t.Repository || strings.Contains(t.Repository, "/./") {
			return nil, errDraft
		}
		prefix := strings.TrimSuffix(path, "/api/v4")
		for _, part := range strings.Split(strings.TrimPrefix(prefix, "/"), "/") {
			if prefix != "" && (!regexp.MustCompile("^[A-Za-z0-9._~-]+$").MatchString(part) || part == "." || part == "..") {
				return nil, errDraft
			}
		}
		origin := "https://" + host
		repo := origin + path + "/projects/" + url.PathEscape(t.Repository)
		project := origin + prefix + "/" + t.Repository + "/-/"
		data, e := call("glab", "api", "--hostname", host, repo+"/repository/branches/"+url.PathEscape(branch))
		var ref struct {
			Commit struct {
				ID  string
				URL string `json:"web_url"`
			}
			Name string
		}
		if e != nil || json.Unmarshal(data, &ref) != nil || ref.Commit.ID != head || ref.Name != branch || ref.Commit.URL != project+"commit/"+head {
			return nil, errDraft
		}
		endpoint := repo + "/merge_requests"
		data, e = call("glab", "api", "--hostname", host, "--method", "POST", endpoint, "-f", "source_branch="+branch, "-f", "target_branch="+t.BaseRef, "-f", "title=Draft: "+title)
		var created struct {
			IID int
			URL string `json:"web_url"`
		}
		if e == nil && json.Unmarshal(data, &created) == nil && created.IID > 0 && created.URL == fmt.Sprintf("%smerge_requests/%d", project, created.IID) {
			data, e = call("glab", "api", "--hostname", host, fmt.Sprintf("%s/%d", endpoint, created.IID))
			var result struct {
				Draft  bool
				IID    int
				SHA    string
				Source string `json:"source_branch"`
				Target string `json:"target_branch"`
				URL    string `json:"web_url"`
			}
			if e == nil && json.Unmarshal(data, &result) == nil && result.Draft && result.IID == created.IID && result.SHA == head && result.Source == branch && result.Target == t.BaseRef && result.URL == created.URL {
				return json.Marshal(map[string]any{"number": result.IID, "head": head})
			}
		}

	} else {
		return nil, errDraft
	}
	return nil, errors.New("creation unconfirmed, check existing drafts before retrying")
}
func forgeClient(ctx context.Context) forgeCall {
	return func(tool string, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		var gitlabHost string
		if tool == "glab" && len(args) > 3 && args[0] == "api" && args[1] == "--hostname" && strings.Contains(args[2], ":") {
			gitlabHost = "https://" + args[2]
			args = append([]string{"api"}, args[3:]...)
		}
		cmd := exec.CommandContext(ctx, tool, args...)
		cmd.Env = []string{"HOME=" + os.Getenv("HOME"), "PATH=" + os.Getenv("PATH"), "GH_PROMPT_DISABLED=1", "GLAB_NO_PROMPT=1", "GLAB_SEND_TELEMETRY=false", "GLAB_CHECK_UPDATE=false"}
		if gitlabHost != "" {
			cmd.Env = append(cmd.Env, "GITLAB_HOST="+gitlabHost)
		}
		cmd.Dir = os.TempDir()
		data, e := cmd.Output()
		if e != nil {
			return nil, fmt.Errorf("%s request unavailable", tool)
		}
		return data, nil
	}
}
