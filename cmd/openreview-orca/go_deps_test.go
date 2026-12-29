package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeGoMod(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "go.mod")
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGoDepsChanges(t *testing.T) {
	base := writeGoMod(t, `module example.org/app
require (
	example.org/z v1.0.0 // indirect
	example.org/c v1.0.0
	example.org/b v1.0.0
)
`)
	candidate := writeGoMod(t, `module example.org/app
require example.org/c v1.0.0 // indirect
require example.org/b v1.2.0
require example.org/a v0.1.0 // indirect
`)
	t.Setenv("PATH", "")
	var out bytes.Buffer
	if err := goDeps([]string{"-base", base, "-candidate", candidate}, &out); err != nil {
		t.Fatal(err)
	}
	want := `[{"path":"example.org/a","before":"","after":"v0.1.0","before_indirect":false,"after_indirect":true},` +
		`{"path":"example.org/b","before":"v1.0.0","after":"v1.2.0","before_indirect":false,"after_indirect":false},` +
		`{"path":"example.org/c","before":"v1.0.0","after":"v1.0.0","before_indirect":false,"after_indirect":true},` +
		`{"path":"example.org/z","before":"v1.0.0","after":"","before_indirect":true,"after_indirect":false}]`
	if got := strings.TrimSpace(out.String()); got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestGoDepsNoChanges(t *testing.T) {
	base := writeGoMod(t, "module example.org/app\nrequire example.org/a v1.0.0\n")
	candidate := writeGoMod(t, "module example.org/app\nrequire (\n example.org/a v1.0.0 // comment\n)\n")
	var out bytes.Buffer
	if err := goDeps([]string{"-candidate", candidate, "-base", base}, &out); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(out.String()); got != "[]" {
		t.Fatalf("got %q, want []", got)
	}
}

func TestGoDepsErrors(t *testing.T) {
	const module = "module example.org/app\n"
	valid := writeGoMod(t, module)
	missing := filepath.Join(t.TempDir(), "missing.mod")
	invalid := writeGoMod(t, module+"require example.org/a PRIVATE_INPUT\n")
	duplicate := writeGoMod(t, module+strings.Repeat("require example.org/PRIVATE_INPUT v1.0.0\n", 2))
	other := writeGoMod(t, "module example.org/PRIVATE_INPUT\n")
	for name, args := range map[string][]string{
		"no flags":          {},
		"missing base":      {"-candidate", valid},
		"missing candidate": {"-base", valid},
		"missing value":     {"-base", valid, "-candidate"},
		"unknown flag":      {"-base", valid, "-candidate", valid, "-unknown"},
		"positional":        {"-base", valid, "-candidate", valid, "extra"},
		"missing file":      {"-base", missing, "-candidate", valid},
		"directory":         {"-base", valid, "-candidate", t.TempDir()},
		"invalid":           {"-base", valid, "-candidate", invalid},
		"duplicate":         {"-base", duplicate, "-candidate", valid},
		"missing module":    {"-base", valid, "-candidate", writeGoMod(t, "")},
		"different module":  {"-base", valid, "-candidate", other},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			err := goDeps(args, &out)
			if err == nil || err.Error() == "" || strings.Contains(err.Error(), "PRIVATE_INPUT") || out.Len() != 0 {
				t.Fatalf("expected a safe error and empty stdout, got err=%v stdout=%q", err, out.String())
			}
		})
	}
}
