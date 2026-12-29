package godeps

import (
	"slices"
	"strings"
	"testing"
)

func TestDiffChanges(t *testing.T) {
	base := []byte(`module example.org/app
require example.org/z v1.2.0
require (
	example.org/same v1.0.0
	example.org/gone v0.2.0 // indirect
	example.org/direct v1.0.0 // indirect
)
require example.org/indirect v1.0.0
`)
	candidate := []byte(`module example.org/app
// Order and grouping are irrelevant.
require (
	example.org/indirect v1.0.0 // indirect
	example.org/direct v1.0.0
	example.org/z v1.1.0 // indirect
)
require example.org/added v0.1.0
require example.org/same v1.0.0 // unchanged
`)
	got, err := Diff(base, candidate)
	if err != nil {
		t.Fatal(err)
	}
	want := []Change{
		{Path: "example.org/added", After: "v0.1.0"},
		{Path: "example.org/direct", Before: "v1.0.0", After: "v1.0.0", BeforeIndirect: true},
		{Path: "example.org/gone", Before: "v0.2.0", BeforeIndirect: true},
		{Path: "example.org/indirect", Before: "v1.0.0", After: "v1.0.0", AfterIndirect: true},
		{Path: "example.org/z", Before: "v1.2.0", After: "v1.1.0", AfterIndirect: true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestDiffNoChanges(t *testing.T) {
	const module = "module example.org/app\n"
	for _, requirements := range []string{"", "require example.org/a v1.0.0 // indirect\n"} {
		base := module + requirements
		candidate := base + `go 1.25.0
replace example.org/a => ../local
exclude example.org/b v1.0.0
// require example.org/c v1.0.0
`
		got, err := Diff([]byte(base), []byte(candidate))
		if err != nil || got == nil || len(got) != 0 {
			t.Fatalf("expected empty slice, got %#v, err=%v", got, err)
		}
	}
}

func TestDiffInvalidInputs(t *testing.T) {
	const module = "module example.org/app\n"
	const req = "require example.org/PRIVATE_INPUT v1.0.0\n"
	for name, input := range map[string]string{
		"missing module":    req,
		"empty module":      "module \"\"\n",
		"empty path":        module + "require \"\" v1.0.0\n",
		"module mismatch":   "module example.org/PRIVATE_INPUT\n",
		"repeated module":   module + module,
		"unknown directive": module + "PRIVATE_INPUT value\n",
		"bad version":       module + "require example.org/a PRIVATE_INPUT\n",
		"unclosed block":    module + "require (\nexample.org/a v1.0.0\n",
		"same requirement":  module + req + req,
		"repeated path":     module + req + "require (\nexample.org/PRIVATE_INPUT v1.1.0 // indirect\n)\n",
	} {
		t.Run(name, func(t *testing.T) {
			for _, pair := range [][2]string{{input, module}, {module, input}} {
				got, err := Diff([]byte(pair[0]), []byte(pair[1]))
				if err == nil || strings.Contains(err.Error(), "PRIVATE_INPUT") || len(got) != 0 {
					t.Fatalf("expected a safe error and no changes, got %#v, err=%v", got, err)
				}
			}
		})
	}
}
