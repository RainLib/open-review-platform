package orcaplanner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

func TestRetainedIssueIntakeHTTP(t *testing.T) {
	for _, scenario := range []string{"success", "label-added-later", "older-page", "unlabelled", "closed", "stale", "child", "revoked", "changed-during-follow", "label-removed-during-follow", "superseded-during-follow"} {
		t.Run(scenario, func(t *testing.T) {
			root, _ := filepath.EvalSymlinks(t.TempDir())
			home := filepath.Join(root, "home")
			os.MkdirAll(filepath.Join(home, "Library/Caches"), 0700)
			os.MkdirAll(filepath.Join(home, ".cache"), 0700)
			t.Setenv("HOME", home)
			t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
			oldHome := intakeHome
			intakeHome = func() (string, error) { return home, nil }
			defer func() { intakeHome = oldHome }()
			state, tree := filepath.Join(root, "state"), filepath.Join(root, "tree")
			os.Mkdir(state, 0700)
			os.Mkdir(tree, 0700)
			install := uuid.New()
			recent := domain.ProviderIssueAnalysisSummary{ID: uuid.New(), UpdatedAt: time.Now().UTC(), Repository: "org/aggregate"}
			members := []Repository{{uuid.New(), "org/api"}, {uuid.New(), "org/web"}}
			parent := domain.WorkPlanRepoRoute{InstallationID: install, Repository: "org/aggregate"}
			body := "Acceptance criteria: retain evidence."
			summary := domain.ProviderIssueAnalysisSummary{ID: uuid.New(), InstallationID: install, Provider: domain.ProviderGitHub, Repository: parent.Repository, IssueNumber: 42, Revision: 4, Title: "Build intake", Labels: []string{"planner"}, Action: "opened"}
			if scenario == "label-added-later" {
				summary.Labels = []string{"enhancement"}
			}
			wt := "repo::" + tree
			posts, launches := 0, filepath.Join(root, "launches")
			providerReads := 0
			detailReads := 0
			var endpoint string
			var route Route
			var expected domain.WorkPlanDraft
			id := uuid.New()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if serveSkillFixture(w, r) {
					return
				}
				if strings.HasPrefix(r.URL.Path, "/v1/") {
					if r.Header.Get("Authorization") != "Bearer user-token" {
						t.Error("wrong control plane auth")
					}
				} else if r.Header.Get("Authorization") != "Bearer provider-token" {
					t.Error("wrong provider auth")
				}
				switch {
				case r.URL.Path == "/v1/tenants/acme/provider-issues":
					if scenario == "older-page" && r.URL.Query().Get("before_id") == "" {
						json.NewEncoder(w).Encode(domain.ProviderIssueAnalysisPage{Items: []domain.ProviderIssueAnalysisSummary{recent}, Next: &domain.ProviderIssuePosition{ID: recent.ID, UpdatedAt: recent.UpdatedAt}})
						return
					}
					if scenario == "older-page" && (r.URL.Query().Get("before_id") != recent.ID.String() || r.URL.Query().Get("before_updated_at") != recent.UpdatedAt.Format(time.RFC3339Nano)) {
						t.Error("intake lost the saved position")
					}
					json.NewEncoder(w).Encode(domain.ProviderIssueAnalysisPage{Items: []domain.ProviderIssueAnalysisSummary{summary}})
				case r.URL.Path == "/v1/tenants/acme/provider-issues/"+summary.ID.String():
					detailReads++
					d := domain.ProviderIssueAnalysisDetail{ProviderIssueAnalysisSummary: summary, Body: &body, RetryReadiness: domain.ProviderIssueRetryReadiness{InstallationReady: true}}
					if scenario == "superseded-during-follow" && detailReads >= 3 {
						d.Revision++
					}
					json.NewEncoder(w).Encode(d)
				case r.URL.Path == "/v1/tenants/acme/work-plan-repository-groups":
					group := domain.WorkPlanAggregateGroup{Parent: parent}
					if scenario != "revoked" {
						for _, m := range members {
							group.Members = append(group.Members, domain.WorkPlanRepoRoute{InstallationID: m.InstallationID, Repository: m.Repository})
						}
					}
					json.NewEncoder(w).Encode(group)
				case r.URL.Path == "/repos/org/aggregate/issues/42":
					providerReads++
					labels := []map[string]string{{"name": "planner"}}
					liveBody := body
					liveState := "open"
					if scenario == "unlabelled" || scenario == "label-removed-during-follow" && providerReads >= 3 {
						labels = nil
					}
					if scenario == "stale" || scenario == "changed-during-follow" && providerReads >= 3 {
						liveBody = "changed"
					}
					if scenario == "closed" {
						liveState = "closed"
					}
					if scenario == "child" {
						liveBody += "\n" + domain.WorkPlanMarkerPrefix
					}
					json.NewEncoder(w).Encode(map[string]any{"number": 42, "state": liveState, "title": summary.Title, "body": liveBody, "labels": labels})
				case r.URL.Path == "/v1/tenants/acme/work-plans":
					posts++
					var d domain.WorkPlanDraft
					if err := json.NewDecoder(r.Body).Decode(&d); err != nil || d.SHA256() != expected.SHA256() {
						t.Errorf("unexpected submitted plan %v", err)
					}
					json.NewEncoder(w).Encode(domain.WorkPlanDetail{WorkPlanSummary: domain.WorkPlanSummary{ID: id}, Draft: d})
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			endpoint = server.URL
			summary.APIBaseURL = endpoint
			src := IntakeSource{Provider: domain.ProviderGitHub, APIBaseURL: endpoint, InstallationID: install, Repository: parent.Repository, PlannerLabel: "planner", BatchSize: 50, AllowLoopback: true}
			if scenario == "older-page" {
				src.BatchSize = 1
			}
			route = Route{Origin: endpoint, Tenant: "acme", AllowLoopback: true, Run: "run_fixture", From: "term_fixture", Worktree: "id:" + wt, WorktreePath: tree, Agent: "codex", Catalog: members}
			sourceFile, routeFile := filepath.Join(root, "source.json"), filepath.Join(root, "route.json")
			put(sourceFile, src)
			put(routeFile, route)
			detail := domain.ProviderIssueAnalysisDetail{ProviderIssueAnalysisSummary: summary, Body: &body}
			req, _ := requestFor(route, detail)
			expected, _ = domain.NormalizeWorkPlan(domain.WorkPlanDraft{IdempotencyKey: req.IdempotencyKey, ParentIssue: req.ParentIssue, OrcaRunID: route.Run, Title: "Implement aggregate requirement", Requirement: req.Requirement, Concurrency: 1, Items: []domain.WorkPlanItemInput{{Key: "api", InstallationID: members[0].InstallationID, Repository: members[0].Repository, Title: "Update API", Description: "Implement requested change", Scope: "API only", AcceptanceCriteria: []string{"Verify API behavior"}}}})
			artifact := filepath.Join(tree, ".openreview-planner-"+req.IdempotencyKey.String()+".json")
			fixture := filepath.Join(root, "draft.json")
			put(fixture, expected)
			launch := fmt.Sprintf(`{"ok":true,"result":{"dispatchId":"ctx_fixture","taskId":"task_fixture","runId":"run_fixture","workspace":%q,"state":"ready"}}`, wt)
			show := fmt.Sprintf(`{"ok":true,"result":{"dispatch":{"id":"ctx_fixture","taskId":"task_fixture","runId":"run_fixture","status":"completed","hostScope":{"kind":"local"}},"worker":{"dispatchId":"ctx_fixture","worktreeId":%q,"state":"succeeded"},"projection":{"outcome":"succeeded","evidence":{"durable":true}}}}`, wt)
			binary := filepath.Join(root, "orca")
			script := fmt.Sprintf("#!/bin/sh\nif [ -n \"$OPENREVIEW_PROVIDER_READ_TOKEN\" ] || [ -n \"$OPENREVIEW_USER_TOKEN\" ]; then exit 3; fi\nif [ \"$2\" = worker-start ]; then printf x >> '%s'; cp '%s' '%s'; printf '%%s' '%s'; else printf '%%s' '%s'; fi\n", launches, fixture, artifact, launch, show)
			initialScript := script
			if scenario == "superseded-during-follow" {
				initialScript = strings.Replace(script, `"status":"completed"`, `"status":"running"`, 1)
			}
			os.WriteFile(binary, []byte(initialScript), 0700)
			t.Setenv("OPENREVIEW_USER_TOKEN", "never-inherit")
			t.Setenv("OPENREVIEW_PROVIDER_READ_TOKEN", "never-inherit")
			var events []IntakeEvent
			emit := func(e IntakeEvent) error { events = append(events, e); return nil }
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			err := IntakeOnce(ctx, sourceFile, routeFile, state, binary, "user-token", "provider-token", emit)
			if scenario == "older-page" {
				if err != nil || posts != 0 || len(events) != 0 {
					t.Fatalf("first bounded page unexpectedly dispatched: posts=%d events=%v err=%v", posts, events, err)
				}
				err = IntakeOnce(ctx, sourceFile, routeFile, state, binary, "user-token", "provider-token", emit)
			}
			if scenario == "changed-during-follow" || scenario == "label-removed-during-follow" {
				launched, _ := os.ReadFile(launches)
				if err == nil || string(launched) != "x" || posts != 0 {
					t.Fatalf("changed Issue was submitted: %q posts=%d err=%v", launched, posts, err)
				}
				if _, statErr := os.Stat(filepath.Join(state, "intake-active.json")); statErr != nil {
					t.Fatal("active claim was lost")
				}
				return
			}
			if scenario == "superseded-during-follow" {
				if !errors.Is(err, errSupersededWorkerActive) || posts != 0 || len(events) != 1 || events[0].State != "awaiting_superseded_worker" {
					t.Fatalf("superseded but running worker: events=%+v posts=%d err=%v", events, posts, err)
				}
				if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
				err = IntakeOnce(ctx, sourceFile, routeFile, state, binary, "user-token", "provider-token", emit)
				launched, _ := os.ReadFile(launches)
				if err != nil || posts != 0 || string(launched) != "x" || len(events) != 2 || events[1].State != "superseded" || events[1].Dispatch != events[0].Dispatch {
					t.Fatalf("superseded worker completion: events=%+v launches=%q posts=%d err=%v", events, launched, posts, err)
				}
				if _, statErr := os.Stat(filepath.Join(state, "intake-active.json")); !os.IsNotExist(statErr) {
					t.Fatalf("finished superseded worker retained the active claim: %v", statErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			launched, _ := os.ReadFile(launches)
			if scenario == "success" || scenario == "older-page" || scenario == "label-added-later" {
				if string(launched) != "x" || posts != 1 || len(events) != 1 || events[0].PlanID != id {
					t.Fatalf("launch=%q posts=%d events=%+v", launched, posts, events)
				}
				if err := IntakeOnce(ctx, sourceFile, routeFile, state, binary, "user-token", "provider-token", emit); err != nil || posts != 1 {
					t.Fatalf("replay posts=%d err=%v", posts, err)
				}
				other := filepath.Join(root, "other")
				os.Mkdir(other, 0700)
				if err := IntakeOnce(ctx, sourceFile, routeFile, other, binary, "user-token", "provider-token", emit); err == nil {
					t.Fatal("same worktree accepted a different state directory")
				}
			} else if len(launched) != 0 || posts != 0 || len(events) != 1 || events[0].State != "skipped" {
				t.Fatalf("unsafe source accepted: launch=%q posts=%d events=%+v", launched, posts, events)
			}
		})
	}
}

func TestIntakeIdentityAndProviderTransport(t *testing.T) {
	s := IntakeSource{Provider: domain.ProviderGitLab, APIBaseURL: "http://gitlab.example/api/v4", InstallationID: uuid.New(), Repository: "org/group", PlannerLabel: "planner", BatchSize: 10}
	if validateSource(s) == nil {
		t.Fatal("unencrypted remote GitLab accepted")
	}
	s.APIBaseURL = "https://gitlab.example/api/v4"
	if err := validateSource(s); err != nil {
		t.Fatal(err)
	}
	a := domain.ProviderIssueAnalysisSummary{ID: uuid.New(), InstallationID: s.InstallationID, Provider: s.Provider, APIBaseURL: s.APIBaseURL, Repository: s.Repository, IssueNumber: 1, Revision: 1}
	base := issueKey("tenant-a", a)
	if base == issueKey("tenant-b", a) {
		t.Fatal("key did not bind tenant")
	}
	a.Revision++
	if base == issueKey("tenant-a", a) {
		t.Fatal("key did not bind revision")
	}
}
