package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
	h := Harness{Dir: dir}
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
	writeFile(task.Files[0], "package main\nfunc main( ) {}\n")
	if got := h.tests(task); got.Pass || got.Note != "gofmt failed" {
		t.Fatalf("wanted format failure: %+v", got)
	}
}
