package orcaplanner

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/skillset"
	"github.com/google/uuid"
)

func serveSkillFixture(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path != "/v1/tenants/acme/work-plan-skills" {
		return false
	}
	var repos []skillset.PlannerRepository
	if r.Method != "POST" || r.Header.Get("Authorization") == "" || json.NewDecoder(r.Body).Decode(&repos) != nil {
		w.WriteHeader(400)
		return true
	}
	var groups plannerSkills
	for _, repo := range repos {
		groups = append(groups, skillset.PlannerContext{PlannerRepository: repo})
	}
	json.NewEncoder(w).Encode(groups)
	return true
}

func fixtureSkill(repo Repository) plannerSkills {
	files := map[string]string{"SKILL.md": "Check API coverage."}
	m, _ := skillset.Build(skillset.Ref{ID: uuid.New(), Digest: skillset.Digest(files), Stage: "plan", Name: "docs", Required: true, Checks: []skillset.Check{{Key: "api", Contains: "API"}}}, files)
	return plannerSkills{{PlannerRepository: skillset.PlannerRepository(repo), Branch: "main", Materials: skillset.Bundle{m}}}
}

func TestSkillEvidencePerItem(t *testing.T) {
	repo := Repository{uuid.New(), "team/repo"}
	groups := fixtureSkill(repo)
	i := domain.WorkPlanItemInput{InstallationID: repo.InstallationID, Repository: repo.Repository, Description: "[skill:docs:api] Check API coverage"}
	d := domain.WorkPlanDraft{Items: []domain.WorkPlanItemInput{i, i}}
	d.Items[0].Description = "API"
	if groups.check(d) == nil {
		t.Fatal("sibling evidence counted")
	}
	d.Items[0].Repository = "team/other"
	if err := groups.check(d); err != nil {
		t.Fatal(err)
	}
}

func TestPlannerRejectsUnusableMaterialsBeforeLaunch(t *testing.T) {
	repo := Repository{uuid.New(), "team/repo"}
	for _, mode := range []string{"wrong-installation", "wrong-stage", "changed-text", "missing", "unavailable", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/tenants/acme/work-plan-skills" {
					t.Error("unexpected redirect")
					w.WriteHeader(500)
					return
				}
				groups := fixtureSkill(repo)
				switch mode {
				case "wrong-installation":
					groups[0].InstallationID = uuid.New()
				case "wrong-stage":
					ref := groups[0].Materials[0].Ref
					ref.Stage = "develop"
					groups[0].Materials[0], _ = skillset.Build(ref, map[string]string{"SKILL.md": "Check API coverage."})
				case "changed-text":
					groups[0].Materials[0].Text = "different"
				case "missing":
					groups = nil
				case "unavailable":
					w.WriteHeader(409)
					return
				case "redirect":
					http.Redirect(w, r, "/different", 307)
					return
				}
				json.NewEncoder(w).Encode(groups)
			}))
			defer server.Close()
			_, err := loadSkills(t.Context(), dir, Request{Repositories: []Repository{repo}}, Route{Origin: server.URL, Tenant: "acme"}, "fixture")
			if err == nil {
				t.Fatal("unexpectedly accepted response")
			}
			if _, err = os.Stat(filepath.Join(dir, "skills.json")); !os.IsNotExist(err) {
				t.Fatal("saved invalid snapshot")
			}
		})
	}
}
