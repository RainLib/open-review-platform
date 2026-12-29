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

func TestGoMultiPackageProfile(t *testing.T) {
	makeProfile := func() VerificationProfile {
		p := goProfile()
		p.GoTask.AdditionalPackages = []string{"./internal/parse", "./pkg/sub/model"}
		p.GoTask.Files = append(p.GoTask.Files, "go.mod", "go.sum", "internal/parse/parse.go", "internal/parse/parse_test.go", "pkg/sub/model/convert_test.go")
		p.GoTask.ModuleFiles = map[string]string{"go.mod": strings.Repeat("b", 64), "go.sum": strings.Repeat("c", 64)}
		return p
	}
	digest := func(p VerificationProfile) (string, error) {
		return VerificationDigest(writeVerificationCatalog(t, []VerificationProfile{p}))
	}
	p := makeProfile()
	before, err := digest(p)
	if err != nil {
		t.Fatal(err)
	}
	p.GoTask.ModuleFiles["go.sum"] = strings.Repeat("d", 64)
	if after, err := digest(p); err != nil || before == after {
		t.Fatalf("snapshot absent from profile: %v", err)
	}
	for name, alter := range map[string]func(*goverify.Task){
		"test missing":     func(x *goverify.Task) { x.Files = x.Files[:len(x.Files)-1] },
		"extra package":    func(x *goverify.Task) { x.AdditionalPackages = append(x.AdditionalPackages, "./pkg/sub/model") },
		"wildcard":         func(x *goverify.Task) { x.AdditionalPackages[0] = "./internal/..." },
		"duplicate main":   func(x *goverify.Task) { x.AdditionalPackages[0] = x.Package },
		"traversal":        func(x *goverify.Task) { x.Files[4] = "internal/parse/../parse/parse.go" },
		"unlisted package": func(x *goverify.Task) { x.Files[4] = "internal/other/parse.go" },
		"unchecked sum":    func(x *goverify.Task) { delete(x.ModuleFiles, "go.sum") },
		"unsupported file": func(x *goverify.Task) { x.ModuleFiles["go.work"] = strings.Repeat("a", 64) },
		"short digest":     func(x *goverify.Task) { x.ModuleFiles["go.mod"] = "123" },
		"unlisted module":  func(x *goverify.Task) { x.Files = append(x.Files[:2], x.Files[3:]...) },
	} {
		t.Run(name, func(t *testing.T) {
			p := makeProfile()
			alter(p.GoTask)
			if _, err := digest(p); err == nil {
				t.Fatal("accepted a different scope")
			}
		})
	}
}
