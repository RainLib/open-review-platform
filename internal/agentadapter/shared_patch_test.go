package agentadapter

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/agentnode"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

func TestPatchRejectsUnboundEdits(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x.go"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err = os.Symlink("x.go", filepath.Join(dir, "link.go")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"link.go", "../x.go", ".git/x.go"} {
		if _, err = readSources(root, []string{p}); err == nil {
			t.Fatal(p)
		}
	}
	files, err := readSources(root, []string{"x.go"})
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{"operation":"wrong","edits":[{"path":"x.go","before":"old","after":"new"}]}`,
		`{"operation":"ok","edits":[{"path":"x.go","before":"old","after":"new"},{"path":"../bad","before":"a","after":"b"}]}`,
		`{"operation":"ok","edits":[{"path":"x.go","before":"missing","after":"new"}]}`,
		`{"operation":"ok","edits":[{"path":"x.go","before":"old","after":"new"}],"tools":["bogus"]}`,
	} {
		if applyProposal(context.Background(), root, files, "ok", raw) == nil {
			t.Fatal(raw)
		}
	}
	if raw, _ := root.ReadFile("x.go"); string(raw) != "old" {
		t.Fatal("partial edits")
	}
	p := Pipeline{DockerSandbox: &DockerSandboxConfig{DockerBinary: "docker", InternalNetwork: "internal", WorkspaceVolume: "work"}}
	cmd := p.patchCommand("fixture", "dummy", []string{"app-server"})
	args := strings.Join(cmd.Args, " ")
	if strings.Contains(args, "--mount") || strings.Contains(args, "dummy") || !strings.Contains(args, "--network internal --read-only") {
		t.Fatal(args)
	}
}

func TestInstalledSharedPatches(t *testing.T) {
	bin := os.Getenv("OPENREVIEW_TEST_CODEX_BINARY")
	volume := os.Getenv("OPENREVIEW_TEST_PATCH_VOLUME")
	if bin == "" && volume == "" {
		t.Skip("requires installed Codex or isolated Docker fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	var calls atomic.Int32
	ready := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input string
			Tools []any
		}
		var msg struct {
			Plan struct {
				Files                   map[string]string
				Operation, Requirements string
			}
		}
		if r.Header.Get("Authorization") != "Bearer fixture" || json.NewDecoder(r.Body).Decode(&req) != nil || json.Unmarshal([]byte(req.Input), &msg) != nil || len(req.Tools) > 0 || len(msg.Plan.Files) != 1 {
			t.Error("broker mismatch")
			w.WriteHeader(400)
			return
		}
		original := msg.Plan.Files["x.go"]
		if original != msg.Plan.Requirements || original == "" {
			t.Error("crossed evidence")
		}
		if calls.Add(1) == 2 {
			close(ready)
		}
		select {
		case <-ready:
		case <-r.Context().Done():
			return
		}
		text := fmt.Sprintf(`{"operation":%q,"edits":[{"path":"x.go","before":%q,"after":%q}]}`, msg.Plan.Operation, original, original+"-fixed")
		fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}`, text)
	}))
	defer server.Close()
	model := ModelBrokerConfig{APIBaseURL: server.URL, Model: "gpt-6-sol", APIKey: "fixture", HTTPClient: server.Client()}
	dir := t.TempDir()
	p := Pipeline{WorkspaceRoot: dir, CodeModelBroker: model, AllowedPaths: []string{"x.go"}, ExecutorKind: "codex", VerificationProfileFile: "fixture", DockerSandbox: &DockerSandboxConfig{DockerBinary: "docker", WorkspaceVolume: volume, AdapterHost: "adapter", InternalNetwork: os.Getenv("OPENREVIEW_TEST_PATCH_NETWORK"), ImageID: os.Getenv("OPENREVIEW_TEST_PATCH_IMAGE")}}
	p.ExecutorIdentityPool, _ = NewExecutorIdentityPool(10002, 2)
	inst := uuid.NewString()
	if err := p.EnableSharedPatches(inst, "team/repo", []string{"x.go"}, 2); err != nil {
		t.Fatal(err)
	}
	var pool *agentnode.Pool
	if volume == "" {
		home := t.TempDir()
		var err error
		pool, err = agentnode.StartPatch(agentnode.Model{BaseURL: model.APIBaseURL, Name: model.Model, Key: model.APIKey, Client: model.HTTPClient}, "", func(token string, args []string) *exec.Cmd {
			cmd := exec.Command(bin, args...)
			cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + home, "CODEX_HOME=" + home, "OPENREVIEW_MODEL_CAPABILITY=" + token}
			cmd.Dir = home
			cmd.Stderr = os.Stderr
			return cmd
		})
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
	} else {
		p.WorkspaceRoot = "/workspaces"
		p.sharedVerification = true
		defer p.CloseSharedPatches()
	}
	results := make(chan error, 2)
	for _, value := range []string{"left", "right"} {
		workspace, err := os.MkdirTemp(p.WorkspaceRoot, "agent-task-")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(workspace)
		if err = os.WriteFile(filepath.Join(workspace, "x.go"), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		go func() {
			var sub Submission
			sub.AttemptID = uuid.NewString()
			sub.Plan.Summary = value
			sub.Plan.SHA256 = strings.Repeat("a", 64)
			sub.Task.InstallationID = inst
			sub.Task.Repository = "team/repo"
			sub.Task.ExecutorProfile = "codex"
			sub.Limits.Workflow = domain.AgentWorkflowPolicy{Enabled: true, RequireCriterionEvidence: true}
			if pool != nil {
				root, e := os.OpenRoot(workspace)
				if e != nil {
					results <- e
					return
				}
				defer root.Close()
				results <- propose(ctx, pool, root, map[string]string{"x.go": value}, sub, "")
			} else {
				results <- p.runAgent(ctx, workspace, sub)
			}
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
			cancel()
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("model calls=%d", calls.Load())
	}
	dirs, _ := filepath.Glob(filepath.Join(p.WorkspaceRoot, "agent-task-*"))
	if len(dirs) != 2 {
		t.Fatal("expected isolated volume")
	}
	seen := map[string]bool{}
	for _, workspace := range dirs {
		data, e := os.ReadFile(filepath.Join(workspace, "x.go"))
		if e != nil {
			t.Fatal(e)
		}
		seen[string(data)] = true
		if volume != "" {
			_, e = p.runVerification(ctx, workspace, VerificationProfile{Provider: "github", Repository: "team/repo", APIBaseURL: "https://api.github.com", ImageID: p.DockerSandbox.ImageID, Argv: []string{"/bin/sh", "-c", `test -f x.go && test "$(ls -1 /workspaces | wc -l)" -eq 1 && test -z "$OPENREVIEW_MODEL_CAPABILITY"`}, TimeoutSeconds: 20})
			if e != nil {
				t.Fatal(e)
			}
		}
	}
	if !seen["left-fixed"] || !seen["right-fixed"] {
		t.Fatal(seen)
	}
}
