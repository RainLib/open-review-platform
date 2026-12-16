package orcafleet

import (
	"github.com/RainLib/open-review-platform/internal/skillset"
	"github.com/google/uuid"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPinnedFleetSkills(t *testing.T) {
	q, tk, _, b := fleetFixture(t, "active")
	if q.ReadyForTarget(b.route.Run, "beta") != nil || q.ReadyForTarget(b.route.Run, "alpha") == nil || q.ReadyForTarget("", "beta") == nil {
		t.Fatal("preflight ignored exact target")
	}
	tk.RequiredNode = "beta"
	p, e := q.choose(tk, nil)
	if e != nil || p.Node != "beta" {
		t.Fatal(p, e)
	}
	tk.Run = b.route.Run
	tk.RouteSHA = b.route.hash()
	files := map[string]string{"SKILL.md": "retry steps"}
	m, e := skillset.Build(skillset.Ref{ID: uuid.New(), Name: "sync", Version: 4, Stage: "repair", Required: true, Digest: skillset.Digest(files)}, files)
	if e != nil {
		t.Fatal(e)
	}
	tk.Skills = skillset.Bundle{m}
	var old os.FileInfo
	for i := 0; i < 2; i++ {
		tk.AttemptID = uuid.NewString()
		dir := b.AttemptDir(tk.AttemptID)
		if e = os.Mkdir(dir, 0700); e != nil {
			t.Fatal(e)
		}
		if e = publishTicket(dir, tk); e != nil {
			t.Fatal(e)
		}
		got, e := loadTicket(dir)
		if e != nil || got.hash() != tk.hash() || !strings.Contains(workerSpec(got), "retry steps") {
			t.Fatal("ticket hydration", e)
		}
		file := filepath.Join(dir, "skill-"+m.SHA+".json")
		info, e := os.Stat(file)
		if e != nil || i > 0 && !os.SameFile(old, info) {
			t.Fatal("cache miss", e)
		}
		old = info
		if i == 1 {
			if e = os.WriteFile(file, []byte(`"changed"`), 0600); e != nil {
				t.Fatal(e)
			}
			if _, e = loadTicket(dir); e == nil {
				t.Fatal("accepted changed material")
			}
		}
	}
	if e = b.Pause(); e != nil {
		t.Fatal(e)
	}
	if q.ReadyForTarget(b.route.Run, "beta") == nil || q.Ready() != nil {
		t.Fatal("paused retry accepted despite healthy sibling")
	}
	if _, e = q.choose(tk, nil); e == nil {
		t.Fatal("fell back from required node")
	}
}
