package main

import (
	"testing"

	"github.com/RainLib/open-review-platform/internal/agentmerge"
)

func TestProviderWriteSwitchesAreIndependent(t *testing.T) {
	reader := agentmerge.Processor{TrustedAPIBase: "https://github.example/api/v3", TrustedGitLabAPIBase: "https://gitlab.example/api/v4"}
	for _, test := range []struct {
		github, gitlab string
		hub, lab       bool
	}{
		{"", "", false, false}, {"invalid", "false", false, false}, {"true", "false", true, false}, {"false", "true", false, true}, {"true", "true", true, true},
	} {
		t.Setenv("AGENT_MERGE_GITHUB_WRITE_ENABLED", test.github)
		t.Setenv("AGENT_MERGE_GITLAB_WRITE_ENABLED", test.gitlab)
		writer := writerFor(reader)
		if (writer.TrustedAPIBase != "") != test.hub || (writer.TrustedGitLabAPIBase != "") != test.lab {
			t.Fatal(test)
		}
		if reader.TrustedAPIBase == "" || reader.TrustedGitLabAPIBase == "" {
			t.Fatal("disabled shadow reads")
		}
	}
}
