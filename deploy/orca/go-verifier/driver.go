// Offline Go verification. The image owns the plan contract and test oracle.
// Only files in the frozen contract are overlaid onto the approved tree.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/goverify"
)

type Outcome struct {
	Pass bool
	Note string
}
type Harness struct{ Dir, Tool string }

func (h Harness) run(exe string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, exe, args...)
	c.Dir = h.Dir
	// Discard untrusted diagnostics. Only the supervisor emits criterion records.
	c.Stderr = io.Discard
	c.WaitDelay = 2 * time.Second
	var b bytes.Buffer
	c.Stdout = limited{&b}
	err := c.Run()
	return b.Bytes(), err
}

type limited struct{ Buffer *bytes.Buffer }

func (b limited) Write(p []byte) (int, error) {
	if len(p)+b.Buffer.Len() > 2<<20 {
		return 0, errors.New("check output exceeds limit")
	}
	return b.Buffer.Write(p)
}
func check(b bool) {
	if !b {
		panic("task contract could not be verified")
	}
}
func must(e error) { check(e == nil) }
func get(name string) []byte {
	b, e := os.ReadFile(name)
	must(e)
	return b
}
func save(name string, b []byte, mode os.FileMode) { must(os.WriteFile(name, b, mode)) }
func testNames(name string) []string {
	tree, e := parser.ParseFile(token.NewFileSet(), name, nil, 0)
	if e != nil {
		return nil
	}
	var names []string
	for _, decl := range tree.Decls {
		f, ok := decl.(*ast.FuncDecl)
		if ok && f.Recv == nil && strings.HasPrefix(f.Name.Name, "Test") && f.Name.Name != "TestMain" {
			names = append(names, f.Name.Name)
		}
	}
	return names
}
func (h Harness) tests(job goverify.Task) Outcome {
	bad := func(note string) Outcome { return Outcome{false, note} }
	var tests [][]string
	for _, name := range job.Files {
		if _, e := os.Stat(filepath.Join(h.Dir, name)); e != nil {
			return bad("missing required source or regression file: " + name)
		}
		out, e := h.run("gofmt", "-l", name)
		if e != nil || len(out) > 0 {
			return bad("gofmt failed")
		}
		if strings.HasSuffix(name, "_test.go") {
			names := testNames(filepath.Join(h.Dir, name))
			if len(names) == 0 {
				return bad("missing package regression test")
			}
			tests = append(tests, names)
		}
	}

	if _, e := h.run("go", "vet", job.Package); e != nil {
		return bad("go vet failed")
	}
	out, e := h.run("go", "test", "-count=1", "-timeout=80s", "-json", job.Package)
	if e != nil {
		return bad("go test failed")
	}
	passed := map[string]bool{}
	for _, line := range bytes.Split(out, []byte("\n")) {
		var ev struct{ Action, Test string }
		if json.Unmarshal(line, &ev) == nil && ev.Action == "pass" {
			passed[ev.Test] = true
		}
	}
	count := 0
	for _, names := range tests {
		before := count
		for _, name := range names {
			if passed[name] {
				count++
			}
		}
		if count == before {
			return bad("no executed regression test in the changed test file")
		}
	}
	return Outcome{true, fmt.Sprintf("%s built, gofmt clean, go vet and go test -count=1 passed, %d test(s) from the changed test file ran", job.Package, count)}
}
func build(job goverify.Task) []Outcome {
	root, e := os.Getwd()
	must(e)
	scratch, e := os.MkdirTemp(root, ".orca-go-")
	must(e)
	defer os.RemoveAll(scratch)
	// The platform provides only a 256 MiB /tmp. Keep the writable cache in the ephemeral checkout.
	dir := filepath.Join(scratch, "module")
	must(exec.Command("cp", "-R", "/opt/base", dir).Run())
	cache := filepath.Join(scratch, "cache")
	must(exec.Command("cp", "-R", "/opt/cache", cache).Run())
	must(os.Setenv("GOCACHE", cache))
	must(os.Setenv("GOTMPDIR", scratch))
	must(os.Setenv("GOPATH", filepath.Join(scratch, "gopath")))
	checkout, e := os.OpenRoot(root)
	must(e)
	defer checkout.Close()
	for _, name := range job.Files {
		check(filepath.IsLocal(name) && filepath.Clean(name) == name && strings.HasSuffix(name, ".go") && "./"+filepath.Dir(name) == job.Package)
		s, e := checkout.Lstat(name)
		if os.IsNotExist(e) {
			_, e = os.Stat(filepath.Join(dir, name))
			check(os.IsNotExist(e))
			continue
		}
		must(e)
		check(s.Mode().IsRegular() && s.Size() <= 512<<10)
		src, e := checkout.ReadFile(name)
		must(e)
		save(filepath.Join(dir, name), src, 0600)
	}
	h := Harness{dir, filepath.Join(scratch, "tool")}
	if _, e := h.run("go", "build", "-trimpath", "-o", h.Tool, job.Package); e != nil {
		list := make([]Outcome, len(job.Criterion))
		for i := range list {
			list[i] = Outcome{false, "go build failed"}
		}
		return list
	}
	results := h.oracle(scratch)
	return append(results, h.tests(job))
}

// Compare the full operator contract, not just criteria or a path prefix.
func contract(expected []byte, supplied io.Reader) (goverify.Task, error) {
	var want, got goverify.Task
	if err := json.Unmarshal(expected, &want); err != nil {
		return want, err
	}
	if err := want.Validate(); err != nil {
		return want, err
	}
	raw, err := io.ReadAll(io.LimitReader(supplied, 65537))
	if err != nil || len(raw) > 65536 {
		return want, errors.New("invalid task size")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&got) != nil || dec.Decode(new(any)) != io.EOF || !reflect.DeepEqual(got, want) {
		return want, errors.New("task differs from approved image")
	}
	return want, nil
}

func main() {
	defer func() {
		if recover() != nil {
			fmt.Fprintln(os.Stderr, "fixed Go verifier rejected input or failed to initialize")
			os.Exit(2)
		}
	}()
	expected := get("/opt/task.json")
	j, err := contract(expected, os.Stdin)
	must(err)
	results := build(j)
	check(len(results) == len(j.Criterion))
	good := true
	for i, r := range results {
		state := "passed"
		if !r.Pass {
			good = false
			state = "failed"
		}
		out, e := json.Marshal(map[string]string{"criterion": j.Criterion[i], "status": state, "evidence": r.Note})
		must(e)
		fmt.Println("OPENREVIEW_CRITERION_RESULT " + string(out))
	}
	if !good {
		os.Exit(1)
	}
}
