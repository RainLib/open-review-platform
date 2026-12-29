package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/goverify"
)

func TestContractBindsOperatorInput(t *testing.T) {
	job := goverify.Task{Base: strings.Repeat("a", 40), Repository: "team/tool", Package: "./cmd/tool", Files: []string{"cmd/tool/version_test.go"}, Criterion: []string{"Check tool"}}
	raw, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := contract(raw, strings.NewReader(string(raw)+"\n")); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"{}", string(raw) + "{}", strings.Replace(string(raw), "Check tool", "Check other", 1),
		strings.Replace(string(raw), "team/tool", "other/tool", 1), strings.Replace(string(raw), job.Base, strings.Repeat("b", 40), 1),
		strings.Replace(string(raw), "version_test.go", "other_test.go", 1), strings.Replace(string(raw), "{", `{"command":"other",`, 1),
		string(raw) + strings.Repeat(" ", 65536)} {
		if _, err := contract(raw, strings.NewReader(s)); err == nil {
			t.Fatal("accepted a mismatched contract")
		}
	}
}

func TestRegressionEvidence(t *testing.T) {
	// Exercise the real toolchain with a disposable module and no Docker or network.
	dir := t.TempDir()
	t.Setenv("GOENV", "off")
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOFLAGS", "-mod=vendor -buildvcs=false")
	task := goverify.Task{Package: "./cmd/tool", Files: []string{"cmd/tool/main.go", "cmd/tool/main_test.go"}}
	if err := os.MkdirAll(filepath.Join(dir, task.Package), 0700); err != nil {
		t.Fatal(err)
	}
	writeFile := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("go.mod", "module example.org/tool\n\ngo 1.25.0\n")
	writeFile(task.Files[0], "package main\n\nfunc main() {}\n")
	h := Harness{Dir: dir, ctx: t.Context()}
	if h.tests(task).Pass {
		t.Fatal("missing file accepted")
	}
	for _, test := range []struct {
		body string
		pass bool
	}{
		{"t.Skip()", false}, {"t.Fatal()", false}, {`t.Log("OPENREVIEW_CRITERION_RESULT {}")`, true},
	} {
		writeFile(task.Files[1], "package main\n\nimport \"testing\"\n\nfunc TestNew(t *testing.T) { "+test.body+" }\n")
		if got := h.tests(task); got.Pass != test.pass {
			t.Fatalf("%s: %+v", test.body, got)
		}
	}
	if !slices.Equal(testNames(filepath.Join(dir, task.Files[1])), []string{"TestNew"}) {
		t.Fatal("regression not found")
	}
	writeFile(task.Files[0], "//go:build excluded\n\npackage main\n\nfunc main() {}\n")
	if got := h.tests(task); got.Pass || got.Note != "inactive implementation file" {
		t.Fatalf("excluded implementation: %+v", got)
	}
	writeFile(task.Files[0], "package main\nfunc main( ) {}\n")
	if got := h.tests(task); got.Pass || got.Note != "gofmt failed" {
		t.Fatalf("wanted format failure: %+v", got)
	}
}

func TestChangedTestsBelongToTheirPackage(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GOWORK", "off")
	t.Setenv("GOENV", "off")
	t.Setenv("GOFLAGS", "-mod=vendor")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOTOOLCHAIN", "local")
	job := goverify.Task{Package: "./cmd/demo", AdditionalPackages: []string{"./internal/lib"}, Files: []string{"cmd/demo/a_test.go", "internal/lib/b_test.go"}}
	write := func(name, src string) {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.org/two\n\ngo 1.25.0\n")
	write("cmd/demo/main.go", "package main\nfunc main() {}\n")
	write("internal/lib/lib.go", "package lib\n")
	header := "\n\nimport \"testing\"\n\nfunc TestSame(t *testing.T) "
	write(job.Files[0], "package main"+header+"{}\n")
	h := Harness{Dir: dir, ctx: t.Context()}
	for _, body := range []string{"{ t.Skip() }", "{ t.Fatal() }", "{}"} {
		write(job.Files[1], "package lib"+header+body+"\n")
		got := h.tests(job)
		if got.Pass != (body == "{}") || (!got.Pass && !strings.Contains(got.Note, "./internal/lib")) {
			t.Fatalf("%s: %+v", body, got)
		}
	}
	write("internal/lib/old_test.go", "package lib"+header+"{}\n")
	// go test -json reports both packages under the same import path.
	write(job.Files[1], "package lib_test"+header+"{ t.Skip() }\n")
	if got := h.testPackage(job, "./internal/lib"); got.Pass || !strings.Contains(got.Note, "ambiguous") {
		t.Fatalf("skipped external test credited with an internal pass: %+v", got)
	}
	write(job.Files[1], "package lib_test"+strings.Replace(header, "TestSame", "TestExternal", 1)+"{}\n")
	if got := h.testPackage(job, "./internal/lib"); !got.Pass {
		t.Fatal(got)
	}
	write(job.Files[1], "//go:build excluded\n\npackage lib"+header+"{}\n")
	if got := h.tests(job); got.Pass || !strings.Contains(got.Note, "inactive regression") {
		t.Fatal(got)
	}
	if err := os.Remove(filepath.Join(dir, "internal/lib/lib.go")); err != nil {
		t.Fatal(err)
	}
	write(job.Files[1], "package lib"+strings.Replace(header, "TestSame", "TestOnly", 1)+"{}\n")
	if got := h.testPackage(job, "./internal/lib"); !got.Pass {
		t.Fatalf("package with only tests: %+v", got)
	}
}

func TestApprovedModuleOverlay(t *testing.T) {
	checkout, approved, target := t.TempDir(), t.TempDir(), t.TempDir()
	root, err := os.OpenRoot(checkout)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err = os.Mkdir(filepath.Join(approved, "vendor"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(target, "vendor"), 0700); err != nil {
		t.Fatal(err)
	}
	save(filepath.Join(target, "vendor/stale"), []byte("old"), 0600)
	save(filepath.Join(approved, "vendor/modules.txt"), []byte("new"), 0600)
	job := goverify.Task{ModuleFiles: map[string]string{}}
	for _, name := range []string{"go.mod", "go.sum"} {
		data := []byte("reviewed " + name)
		job.ModuleFiles[name] = fmt.Sprintf("%x", sha256.Sum256(data))
		save(filepath.Join(approved, name), data, 0600)
		save(filepath.Join(checkout, name), data, 0600)
	}
	for name := range job.ModuleFiles {
		file := filepath.Join(checkout, name)
		data := get(file)
		save(file, []byte("unexpected"), 0600)
		if installModules(t.Context(), job, root, approved, target) {
			t.Fatal("accepted a modified manifest")
		}
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		if installModules(t.Context(), job, root, approved, target) {
			t.Fatal("accepted a missing manifest")
		}
		save(file, data, 0600)
	}
	if !installModules(t.Context(), job, root, approved, target) {
		t.Fatal("approved module overlay was rejected")
	}
	if _, err := os.Stat(filepath.Join(target, "vendor/stale")); !os.IsNotExist(err) {
		t.Fatal("old vendor tree retained")
	}
	if string(get(filepath.Join(target, "vendor/modules.txt"))) != "new" {
		t.Fatal("missing vendor")
	}
}

func TestInheritedOutputPipeIsAnInfrastructureError(t *testing.T) {
	for _, exit := range []string{"0", "1"} {
		t.Run("exit"+exit, func(t *testing.T) {
			t.Parallel()
			h := Harness{Dir: t.TempDir(), ctx: t.Context()}
			defer func() {
				if recover() != "verification output pipe timed out" {
					t.Fatal("incomplete output must abort even for a nonzero exit")
				}
			}()
			_, _ = h.run("sh", "-c", "sleep 4 & exit "+exit)
		})
	}
}

func TestOnlyExistingFailuresCountAsBaselineEvidence(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOFLAGS", "-mod=vendor")
	h := Harness{Dir: t.TempDir(), ctx: t.Context()}
	job := goverify.Task{Package: "./cmd/tool", AdditionalPackages: []string{"./internal/new"},
		Files: []string{"cmd/tool/new_test.go", "internal/new/lib_test.go"}}
	save(filepath.Join(h.Dir, "go.mod"), []byte("module example.org/tool\n\ngo 1.25.0\n"), 0600)
	dir := filepath.Join(h.Dir, "cmd/tool")
	must(os.MkdirAll(dir, 0700))
	save(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0600)
	if got := h.baselineTests(job); !got.Pass {
		t.Fatalf("candidate-only files were counted as failing tests: %+v", got)
	}
	// An existing parent directory need not contain a package for this build.
	extra := filepath.Join(h.Dir, "internal/new")
	must(os.MkdirAll(filepath.Join(extra, "sub"), 0700))
	save(filepath.Join(extra, "sub/sub.go"), []byte("package sub\n"), 0600)
	save(filepath.Join(extra, "other.go"), []byte("//go:build ignore\n\npackage other\n"), 0600)
	if got := h.baselineTests(job); !got.Pass {
		t.Fatalf("directory without buildable files counted as a failure: %+v", got)
	}
	for _, diagnostic := range []string{"panic: sample", "fatal error: sample"} {
		t.Run(diagnostic, func(t *testing.T) {
			src := fmt.Sprintf(`package main
import ("fmt"; "testing")
func TestOld(t *testing.T) { fmt.Println(%q); t.Fail() }
`, diagnostic)
			save(filepath.Join(dir, "existing_test.go"), []byte(src), 0600)
			if got := h.baselineTests(job); got.Pass || got.Note != "baseline regression test failed" {
				t.Fatal(got)
			}
		})
	}
	save(filepath.Join(dir, "existing_test.go"), []byte("package main\nimport \"testing\"\nfunc TestOld(t *testing.T) { t.Fail() }\n"), 0600)
	if got := h.baselineTests(job); got.Pass || got.Note != "baseline regression test failed" {
		t.Fatal(got)
	}
	expectIncomplete := func(t *testing.T) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Fatal("incomplete suite accepted as a baseline")
			}
		}()
		h.baselineTests(job)
	}
	second := filepath.Join(dir, "second_test.go")
	for _, tc := range []struct{ name, src string }{
		{"panic after assertion", `func TestSecond(t *testing.T) { panic("aborted") }`},
		{"panic after suite summary", `func TestMain(m *testing.M) { m.Run(); panic("aborted") }`},
		{"unexpected exit after assertion", "import \"os\"\nfunc TestSecond(t *testing.T) { os.Exit(2) }"},
	} {
		save(second, []byte("package main\nimport \"testing\"\n"+tc.src+"\n"), 0600)
		t.Run(tc.name, expectIncomplete)
	}
	save(second, []byte("package main\nimport \"testing\"\nfunc TestSecond(t *testing.T){ select {} }\n"), 0600)
	out, err := h.run("go", "test", "-json", "-count=1", "-timeout=100ms", job.Package)
	if err == nil || !strings.Contains(string(out), "test timed out") || completedTestFailure(out) {
		t.Fatalf("expected an interrupted suite on timeout: %v\n%s", err, out)
	}
	must(os.Remove(second))
	save(filepath.Join(extra, "broken.go"), []byte("package other\nvar x = undefinedSymbol\n"), 0600)
	t.Run("build error after failed package", expectIncomplete)
}

func TestIncompleteTestStream(t *testing.T) {
	prefix := "{\"Action\":\"start\",\"Package\":\"p\"}\n" +
		"{\"Action\":\"run\",\"Package\":\"p\",\"Test\":\"TestA\"}\n" +
		"{\"Action\":\"fail\",\"Package\":\"p\",\"Test\":\"TestA\"}\n"
	summary := "{\"Action\":\"output\",\"Package\":\"p\",\"Output\":\"FAIL\\n\"}\n"
	end := "{\"Action\":\"fail\",\"Package\":\"p\"}\n"
	timeout := "{\"Action\":\"run\",\"Package\":\"p\",\"Test\":\"TestSlow\"}\n" +
		"{\"Action\":\"output\",\"Package\":\"p\",\"Test\":\"TestSlow\",\"Output\":\"panic: test timed out after 80s\"}\n"
	if !completedTestFailure([]byte(prefix + summary + end)) {
		t.Fatal("complete failure rejected")
	}
	for _, tail := range []string{timeout + end, timeout + summary + end, summary, end, summary + end + end,
		summary + strings.Replace(end, `"p"`, `"other"`, 1),
		summary + strings.Replace(end, `"fail"`, `"fail","FailedBuild":"p"`, 1)} {
		if completedTestFailure([]byte(prefix + tail)) {
			t.Fatal("partial or interrupted test stream accepted")
		}
	}
}

func TestSharedVerificationBudget(t *testing.T) {
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	h := Harness{Dir: t.TempDir(), ctx: ctx}
	if _, err := h.run("go", "version"); err != context.DeadlineExceeded {
		t.Fatalf("expired budget started command: %v", err)
	}
	job := goverify.Task{Package: "./cmd/demo", AdditionalPackages: []string{"./internal/next"}}
	if got := h.tests(job); got.Pass || got.Note != budgetExceeded {
		t.Fatalf("missing timeout evidence: %+v", got)
	}
	job.Criterion = []string{"behavior", "tests"}
	results := []Outcome{{true, "done"}, {false, "incomplete"}}
	var out strings.Builder
	if rc := report(ctx, job, results, &out); rc != 2 || out.Len() != 0 || !results[0].Pass {
		t.Fatalf("expired verification published a baseline: %d %s", rc, out.String())
	}
	if rc := report(t.Context(), job, results, &out); rc != 1 || strings.Count(out.String(), "OPENREVIEW_CRITERION_RESULT ") != 2 {
		t.Fatalf("completed failing verification: %d %s", rc, out.String())
	}
}

func TestMissingControlIsAnInfrastructureError(t *testing.T) {
	root := t.TempDir()
	defer func() {
		if recover() == nil {
			t.Fatal("missing control must abort verification before reporting criteria")
		}
	}()
	copyTree(t.Context(), filepath.Join(root, "missing"), filepath.Join(root, "copy"))
}
