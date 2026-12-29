package agentadapter

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/goverify"
)

func goProfile() VerificationProfile {
	p := testVerificationProfile()
	p.Argv = []string{"/verify-go"}
	p.CriterionReportRequired = true
	p.GoTask = &goverify.Task{
		Repository: p.Repository, Base: strings.Repeat("a", 40), Package: "./cmd/tool",
		Files:     []string{"cmd/tool/main.go", "cmd/tool/main_test.go"},
		Criterion: []string{"Reject invalid input", "Run regression tests"},
	}
	return p
}

func TestGoVerificationBinding(t *testing.T) {
	p := goProfile()
	cat := writeVerificationCatalog(t, []VerificationProfile{p})
	first, err := VerificationDigest(cat)
	if err != nil {
		t.Fatal(err)
	}
	var s Submission
	s.Task.Provider = p.Provider
	s.Task.APIBaseURL = p.APIBaseURL
	s.Task.Repository = p.Repository
	s.Task.SourceBaseSHA = p.GoTask.Base
	s.Plan.AcceptanceCriteria = p.GoTask.Criterion
	if _, err := loadVerificationProfile(cat, s); err != nil {
		t.Fatal(err)
	}
	s.Task.SourceBaseSHA = strings.Repeat("b", 40)
	if _, err := loadVerificationProfile(cat, s); err == nil {
		t.Fatal("accepted a different base")
	}
	p.GoTask.Base = s.Task.SourceBaseSHA
	second, err := VerificationDigest(writeVerificationCatalog(t, []VerificationProfile{p}))
	if err != nil || first == second {
		t.Fatalf("missing base in verification digest: %v", err)
	}
	s.Task.SourceBaseSHA = strings.Repeat("a", 40)
	s.Plan.AcceptanceCriteria = []string{"Run regression tests", "Reject invalid input"}
	if _, err := loadVerificationProfile(cat, s); err == nil {
		t.Fatal("criteria order changed")
	}
	legacy, _ := json.Marshal(testVerificationProfile())
	if strings.Contains(string(legacy), "go_task") {
		t.Fatal("legacy profile fingerprint changed")
	}
}

func TestGoVerificationRejectsUnboundProfiles(t *testing.T) {
	for name, change := range map[string]func(*VerificationProfile){
		"repository":          func(p *VerificationProfile) { p.GoTask.Repository = "other/project" },
		"revision":            func(p *VerificationProfile) { p.GoTask.Base = "main" },
		"arguments":           func(p *VerificationProfile) { p.Argv = append(p.Argv, "--other") },
		"no report":           func(p *VerificationProfile) { p.CriterionReportRequired = false },
		"no test":             func(p *VerificationProfile) { p.GoTask.Files = p.GoTask.Files[:1] },
		"outside package":     func(p *VerificationProfile) { p.GoTask.Files[0] = "cmd/lib/helper.go" },
		"path traversal":      func(p *VerificationProfile) { p.GoTask.Files[0] = "cmd/tool/../main.go" },
		"package traversal":   func(p *VerificationProfile) { p.GoTask.Package = "./cmd/.." },
		"duplicate file":      func(p *VerificationProfile) { p.GoTask.Files[0] = p.GoTask.Files[1] },
		"duplicate criterion": func(p *VerificationProfile) { p.GoTask.Criterion[0] = p.GoTask.Criterion[1] },
	} {
		t.Run(name, func(t *testing.T) {
			p := goProfile()
			change(&p)
			if _, err := VerificationDigest(writeVerificationCatalog(t, []VerificationProfile{p})); err == nil {
				t.Fatal("invalid deployment accepted")
			}
		})
	}
}

func TestGoVerificationRequiresExactValidatedPatch(t *testing.T) {
	p := goProfile()
	pipeline := Pipeline{verifyCommand: func(_ context.Context, _ string, _ VerificationProfile) (VerificationEvidence, error) {
		t.Fatal("ran verifier on mismatched paths")
		return VerificationEvidence{}, nil
	}}
	for _, files := range [][]string{p.GoTask.Files[:1], append(p.GoTask.Files, "cmd/tool/other.go")} {
		_, _, _, _, err := pipeline.verifyAndRepair(t.Context(), t.TempDir(), Submission{}, p, [32]byte{}, files, 0, "")
		if err == nil || !strings.Contains(err.Error(), "changed paths") {
			t.Fatal(err)
		}
	}
}
