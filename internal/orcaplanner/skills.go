package orcaplanner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/skillset"
)

type plannerSkills []skillset.PlannerContext

func loadSkills(ctx context.Context, dir string, q Request, route Route, token string) (plannerSkills, error) {
	path := filepath.Join(dir, "skills.json")
	var groups plannerSkills
	err := read(path, &groups)
	fresh := os.IsNotExist(err)
	if fresh {
		if _, e := os.Lstat(filepath.Join(dir, "launch")); !os.IsNotExist(e) {
			return nil, errors.New("missing skills snapshot for claimed launch")
		}
		if token == "" || strings.ContainsAny(token, "\r\n") {
			return nil, errors.New("OPENREVIEW_USER_TOKEN is required before planner launch")
		}
		payload, _ := json.Marshal(q.Repositories)
		req, e := http.NewRequestWithContext(ctx, http.MethodPost, route.Origin+"/v1/tenants/"+route.Tenant+"/work-plan-skills", bytes.NewReader(payload))
		if e != nil {
			return nil, e
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		client := http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, e := client.Do(req)
		if e != nil {
			return nil, e
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("planner skills endpoint returned HTTP %d", resp.StatusCode)
		}
		raw, e := io.ReadAll(io.LimitReader(resp.Body, skillset.MaxPlannerBytes+2))
		if e != nil || len(raw) > skillset.MaxPlannerBytes+1 {
			return nil, errors.New("invalid planner skills response")
		}
		err = decode(raw, &groups)
	}
	if err != nil || len(groups) != len(q.Repositories) {
		return nil, errors.New("invalid planner skills snapshot")
	}
	for i, g := range groups {
		if Repository(g.PlannerRepository) != q.Repositories[i] || !g.Materials.Valid() {
			return nil, errors.New("planner skills scope or digest mismatch")
		}
		for _, m := range g.Materials {
			if m.Stage != "plan" {
				return nil, errors.New("unexpected planner skill stage")
			}
		}
	}
	if fresh {
		err = put(path, groups)
	}
	return groups, err
}

func (groups plannerSkills) digest() string {
	raw, _ := json.Marshal(groups)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func (groups plannerSkills) prompt() string {
	var b strings.Builder
	for _, g := range groups {
		if len(g.Materials) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\nApply the following plan skills only to installation %s repository %q (default branch %q). Include the evidence lines in each matching item's description. Never copy the skill material itself into the draft.", g.InstallationID, g.Repository, g.Branch)
		b.WriteString(g.Materials.Prompt())
	}
	return b.String()
}

func (groups plannerSkills) check(d domain.WorkPlanDraft) error {
	for _, item := range d.Items {
		for _, g := range groups {
			if g.InstallationID != item.InstallationID || g.Repository != item.Repository {
				continue
			}
			if missing := skillset.Missing(g.Materials.Refs(), "plan", item.Description); len(missing) > 0 {
				return fmt.Errorf("planner item %s missing evidence %s", item.Key, strings.Join(missing, ", "))
			}
		}
	}
	return nil
}
