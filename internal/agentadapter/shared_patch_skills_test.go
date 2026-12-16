package agentadapter

import (
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/skillset"
	"github.com/google/uuid"
)

func TestSharedPatchSkillContract(t *testing.T) {
	for _, stage := range []string{"develop", "repair"} {
		files := map[string]string{"SKILL.md": "Preserve operation ids."}
		m, err := skillset.Build(skillset.Ref{ID: uuid.New(), Digest: skillset.Digest(files), Stage: stage, Required: true, Name: "sync", Checks: []skillset.Check{{Key: "retry", Contains: "idempotent"}}}, files)
		if err != nil {
			t.Fatal(err)
		}
		s := Submission{Skills: skillset.Bundle{m}}
		s.Plan.AcceptanceCriteria = []string{"original criterion"}
		raw, err := proposalInput("op", nil, s, "")
		if err != nil || !strings.Contains(string(raw), "Preserve operation ids.") || !strings.Contains(string(raw), `"criteria":["original criterion","[skill:sync:retry] idempotent"]`) {
			t.Fatal(stage, err)
		}
		s.Skills[0].Text = "changed"
		if _, err = proposalInput("op", nil, s, ""); err == nil {
			t.Fatal("changed material accepted")
		}
	}
}
