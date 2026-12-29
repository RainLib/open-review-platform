// Offline Go verification. The image owns the plan contract and test oracle.
// Only files in the frozen contract are overlaid onto the approved tree.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	gobuild "go/build"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/goverify"
)

type Outcome struct {
	Pass bool
	Note string
}
type Harness struct {
	Dir, Tool string
	ctx       context.Context
}

// The profile allows 300 seconds for the whole container. Leave time for
// Docker startup, cleanup and reporting even when a late package times out.
const verificationBudget = 270 * time.Second
const budgetExceeded = "shared Go verification time budget exhausted"

func (h Harness) run(exe string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(h.ctx, 100*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, exe, args...)
	c.Dir = h.Dir
	// An os/exec exit error takes precedence over ErrWaitDelay. Own the
	// stdout pipe so an outstanding descendant cannot mask a drain timeout
	// with a nonzero exit. Stderr is discarded by the nil Stderr default.
	c.WaitDelay = 2 * time.Second
	reader, writer, err := os.Pipe()
	must(err)
	defer reader.Close()
	c.Stdout = writer
	err = c.Start()
	writer.Close()
	if err != nil {
		if h.ctx.Err() != nil {
			return nil, h.ctx.Err()
		}
		panic("verification command could not start")
	}
	const limit = 2 << 20
	type output struct {
		data []byte
		err  error
	}
	done := make(chan output, 1)
	go func() {
		data, err := io.ReadAll(io.LimitReader(reader, limit+1))
		reader.Close()
		done <- output{data, err}
	}()
	err = c.Wait()
	if ctx.Err() != nil && h.ctx.Err() == nil {
		panic("verification command timed out")
	}
	select {
	case out := <-done:
		must(out.err)
		check(len(out.data) <= limit)
		return out.data, err
	case <-time.After(c.WaitDelay):
		panic("verification output pipe timed out")
	}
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
	var notes []string
	for _, pkg := range job.Packages() {
		result := h.testPackage(job, pkg)
		if h.ctx.Err() != nil {
			return Outcome{false, budgetExceeded}
		}
		if !result.Pass {
			if len(job.AdditionalPackages) > 0 {
				result.Note = pkg + ": " + result.Note
			}
			return result
		}
		notes = append(notes, result.Note)
	}
	if len(notes) == 1 && len(job.ModuleFiles) == 0 {
		return Outcome{true, notes[0]}
	}
	return Outcome{true, fmt.Sprintf("%d packages built, gofmt, go vet and go test -count=1 passed, regressions ran in each changed test file, %d approved module file(s)", len(notes), len(job.ModuleFiles))}
}

func (h Harness) testPackage(job goverify.Task, pkg string) Outcome {
	bad := func(note string) Outcome { return Outcome{false, note} }
	tests := map[string][]string{}
	for _, name := range job.Files {
		if "./"+filepath.Dir(name) != pkg {
			continue
		}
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
			tests[filepath.Base(name)] = names
		}
	}

	// A matching name in an excluded build-tag file is not execution evidence.
	desc, err := h.run("go", "list", "-json=GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,ImportPath", pkg)
	var active struct {
		GoFiles, CgoFiles, TestGoFiles, XTestGoFiles []string
		ImportPath                                   string
	}
	if err != nil || json.Unmarshal(desc, &active) != nil || active.ImportPath == "" {
		return bad("go list failed")
	}
	for _, file := range job.Files {
		if "./"+filepath.Dir(file) != pkg {
			continue
		}
		name := filepath.Base(file)
		if _, ok := tests[name]; ok {
			if !slices.Contains(active.TestGoFiles, name) && !slices.Contains(active.XTestGoFiles, name) {
				return bad("inactive regression test file")
			}
		} else if !slices.Contains(active.GoFiles, name) && !slices.Contains(active.CgoFiles, name) {
			return bad("inactive implementation file")
		}
	}
	if pkg != job.Package {
		args := []string{"build", "-trimpath", "-o", os.DevNull, pkg}
		if len(active.GoFiles)+len(active.CgoFiles) == 0 {
			args = []string{"test", "-c", "-trimpath", "-o", os.DevNull, pkg}
		}
		if _, e := h.run("go", args...); e != nil {
			return bad("go build failed")
		}
	}
	// go test reports internal and external tests under the same import path.
	// A pass for a shared name cannot be attributed to either source file.
	occurrences := make(map[string]int)
	for _, file := range slices.Concat(active.TestGoFiles, active.XTestGoFiles) {
		for _, name := range testNames(filepath.Join(h.Dir, pkg, file)) {
			occurrences[name]++
		}
	}
	if _, e := h.run("go", "vet", pkg); e != nil {
		return bad("go vet failed")
	}
	out, e := h.run("go", "test", "-count=1", "-timeout=80s", "-json", pkg)
	if e != nil {
		return bad("go test failed")
	}
	passed := map[string]bool{}
	for _, line := range bytes.Split(out, []byte("\n")) {
		var ev struct{ Action, Test, Package string }
		if json.Unmarshal(line, &ev) == nil && ev.Action == "pass" && ev.Package == active.ImportPath {
			passed[ev.Test] = true
		}
	}
	count := 0
	for _, names := range tests {
		before := count
		for _, name := range names {
			if passed[name] && occurrences[name] == 1 {
				count++
			}
		}
		if count == before {
			return bad("missing or ambiguous regression test evidence in the changed test file")
		}
	}
	return Outcome{true, fmt.Sprintf("%s built, gofmt clean, go vet and go test -count=1 passed, %d test(s) from the changed test file ran", pkg, count)}
}

// Both a failed assertion and an interrupted test process can produce exit
// code 1 and named fail events. Require the full suite's normal FAIL summary,
// balanced test events and the package result before accepting the failure.
func completedTestFailure(out []byte) bool {
	var pkg string
	active := map[string]bool{}
	failedTest, summary, finished := false, false, false
	for _, line := range bytes.Split(bytes.TrimSpace(out), []byte("\n")) {
		var ev struct{ Action, Package, Test, Output, FailedBuild string }
		if finished || json.Unmarshal(line, &ev) != nil || ev.FailedBuild != "" {
			return false
		}
		if ev.Action == "start" && pkg == "" && ev.Package != "" {
			pkg = ev.Package
			continue
		}
		if pkg == "" || ev.Package != pkg {
			return false
		}
		switch ev.Action {
		case "output":
			// A test can print captured diagnostics before the suite finishes.
			// A crash in TestMain after m.Run still invalidates its FAIL summary.
			if summary && (strings.HasPrefix(ev.Output, "panic:") || strings.HasPrefix(ev.Output, "fatal error:")) {
				return false
			}
			if ev.Test == "" && ev.Output == "FAIL\n" {
				summary = len(active) == 0 && failedTest
			}
		case "run":
			if summary || ev.Test == "" || active[ev.Test] {
				return false
			}
			active[ev.Test] = true
		case "pause", "cont":
			if !active[ev.Test] {
				return false
			}
		case "fail", "pass", "skip":
			if ev.Test == "" {
				finished = ev.Action == "fail" && summary && len(active) == 0
				if !finished {
					return false
				}
			} else {
				if !active[ev.Test] {
					return false
				}
				delete(active, ev.Test)
				failedTest = failedTest || ev.Action == "fail"
			}
		default:
			return false
		}
	}
	return finished
}

// Candidate paths can be absent in the frozen checkout. Only a failing
// test event (not a build error, missing file, or skipped test) demonstrates
// a regression here. The operator's behavioral checks run independently.
func (h Harness) baselineTests(job goverify.Task) Outcome {
	result := Outcome{true, "no failing tests in the frozen packages"}
	for _, pkg := range job.Packages() {
		// The frozen tree may only have subdirectories, docs or sources for
		// another platform. Only skip absent packages, not malformed sources.
		dir := filepath.Join(h.Dir, pkg)
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			continue
		} else {
			must(err)
		}
		_, listErr := gobuild.Default.ImportDir(dir, 0)
		var noGo *gobuild.NoGoError
		if errors.As(listErr, &noGo) {
			continue
		}
		must(listErr)
		out, err := h.run("go", "test", "-json", "-count=1", "-timeout=80s", pkg)
		if err == nil {
			continue
		}
		var exit *exec.ExitError
		check(errors.As(err, &exit) && exit.ExitCode() == 1)
		check(completedTestFailure(out))
		result = Outcome{false, "baseline regression test failed"}
	}
	return result
}

func failed(job goverify.Task, note string) []Outcome {
	list := make([]Outcome, len(job.Criterion))
	for i := range list {
		list[i] = Outcome{false, note}
	}
	return list
}

// Never use a candidate manifest to resolve dependencies. Compare it to the
// reviewed bytes and install the vendor tree produced from those exact bytes.
func installModules(ctx context.Context, job goverify.Task, checkout *os.Root, approved, dir string) bool {
	if len(job.ModuleFiles) == 0 {
		return true
	}
	for name, digest := range job.ModuleFiles {
		info, err := checkout.Lstat(name)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 512<<10 {
			return false
		}
		data, err := checkout.ReadFile(name)
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != digest || !bytes.Equal(data, get(filepath.Join(approved, name))) {
			return false
		}
	}
	for name := range job.ModuleFiles {
		save(filepath.Join(dir, name), get(filepath.Join(approved, name)), 0600)
	}
	target := filepath.Join(dir, "vendor")
	must(os.RemoveAll(target))
	copyTree(ctx, filepath.Join(approved, "vendor"), target)
	return true
}

// A failed copy is a verifier error (exit 2), never a failing baseline.
func copyTree(ctx context.Context, from, to string) {
	must(exec.CommandContext(ctx, "cp", "-R", from, to).Run())
}

func build(ctx context.Context, job goverify.Task, baseline bool) []Outcome {
	root, e := os.Getwd()
	must(e)
	scratch, e := os.MkdirTemp(root, ".orca-go-")
	must(e)
	defer os.RemoveAll(scratch)
	// The platform provides only a 256 MiB /tmp. Keep the writable cache in the ephemeral checkout.
	dir := filepath.Join(scratch, "module")
	cache := filepath.Join(scratch, "cache")
	copyTree(ctx, "/opt/base", dir)
	copyTree(ctx, "/opt/cache", cache)
	must(os.Setenv("GOCACHE", cache))
	must(os.Setenv("GOTMPDIR", scratch))
	must(os.Setenv("GOPATH", filepath.Join(scratch, "gopath")))
	checkout, e := os.OpenRoot(root)
	must(e)
	defer checkout.Close()
	if baseline {
		// The control uses the original manifests, never the candidate snapshot.
		job.ModuleFiles = nil
	} else {
		if !installModules(ctx, job, checkout, "/opt/modules", dir) {
			return failed(job, "could not install the approved module snapshot")
		}
		for _, name := range job.Files {
			if _, ok := job.ModuleFiles[name]; ok {
				continue
			}
			// Task.Validate has already bound each source to a declared package.
			if !strings.HasSuffix(name, ".go") {
				return failed(job, "unsupported Go input")
			}
			st, err := checkout.Lstat(name)
			if err != nil || !st.Mode().IsRegular() || st.Size() > 512<<10 {
				return failed(job, "missing or irregular Go input")
			}
			src, err := checkout.ReadFile(name)
			must(err)
			target := filepath.Join(dir, name)
			must(os.MkdirAll(filepath.Dir(target), 0700))
			save(target, src, 0600)
		}
	}
	h := Harness{Dir: dir, Tool: filepath.Join(scratch, "tool"), ctx: ctx}
	if _, e := h.run("go", "build", "-trimpath", "-o", h.Tool, job.Package); e != nil {
		if baseline {
			panic("control failed to build")
		}
		return failed(job, "go build failed")
	}
	results := h.oracle(scratch)
	if baseline {
		return append(results, h.baselineTests(job))
	}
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
	baseline := len(os.Args) == 2 && os.Args[1] == "--baseline"
	check(len(os.Args) == 1 || baseline)
	ctx, cancel := context.WithTimeout(context.Background(), verificationBudget)
	defer cancel()
	results := build(ctx, j, baseline)
	if code := report(ctx, j, results, os.Stdout); code != 0 {
		if ctx.Err() != nil {
			fmt.Fprintln(os.Stderr, budgetExceeded)
		}
		os.Exit(code)
	}
}

// Only a completed verification may emit criterion records and exit 0 or 1.
func report(ctx context.Context, j goverify.Task, results []Outcome, writer io.Writer) int {
	if ctx.Err() != nil {
		return 2
	}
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
		_, err := fmt.Fprintln(writer, "OPENREVIEW_CRITERION_RESULT "+string(out))
		must(err)
	}
	if !good {
		return 1
	}
	return 0
}
