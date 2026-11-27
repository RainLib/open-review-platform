package webhook

import (
	"strings"
	"testing"
	"time"
)

func TestNativeIssueHooksBindSignedRepositoryAndRetainAPIInstance(t *testing.T) {
	const github = `{"action":"created","installation":{"id":77},"repository":{"full_name":"team/project","clone_url":"https://ghe.example/team/project.git"},"issue":{"number":42,"title":"Retry loses state","body":"Expected one result."},"comment":{"id":13,"body":"@openreview implement","user":{"id":14}}}`
	const gitlab = `{"project":{"id":77,"path_with_namespace":"team/project","git_http_url":"https://gitlab.example/first/team/project.git"},"issue":{"iid":42,"project_id":77,"title":"Retry loses state","description":"Expected one result."},"object_attributes":{"action":"create","id":13,"project_id":77,"note":"@openreview implement","noteable_type":"Issue"},"user":{"id":14}}`

	gh, ok, err := NormalizeGitHubAgentTaskIssueComment("shared-id", []byte(github))
	if err != nil || !ok || gh.APIBaseURL != "https://ghe.example/api/v3" {
		t.Fatalf("GitHub Issue command=%#v accepted=%t err=%v", gh, ok, err)
	}
	gl, ok, err := NormalizeGitLabAgentTaskIssueNote("shared-id", []byte(gitlab))
	if err != nil || !ok || gl.APIBaseURL != "https://gitlab.example/first/api/v4" {
		t.Fatalf("GitLab Issue command=%#v accepted=%t err=%v", gl, ok, err)
	}
	second, ok, err := NormalizeGitLabAgentTaskIssueNote("shared-id", []byte(strings.ReplaceAll(gitlab, "/first/", "/second/")))
	if err != nil || !ok || second.APIBaseURL != "https://gitlab.example/second/api/v4" {
		t.Fatalf("second GitLab Issue command=%#v accepted=%t err=%v", second, ok, err)
	}
	if gh.IssueNumber != gl.IssueNumber || gl.IssueNumber != second.IssueNumber ||
		gh.IssueRevision == gl.IssueRevision || gl.IssueRevision == second.IssueRevision || gh.IssueRevision == second.IssueRevision {
		t.Fatal("matching Issue numbers were not scoped to their provider API instance")
	}
	for _, badClone := range []string{"https://ghe.example/other/project.git", "https://person@ghe.example/team/project.git", "https://ghe.example/team%2Fproject.git"} {
		bad := strings.Replace(github, "https://ghe.example/team/project.git", badClone, 1)
		if _, accepted, err := NormalizeGitHubAgentTaskIssueComment("bad-scope", []byte(bad)); err == nil || accepted {
			t.Fatalf("inconsistent GitHub Issue scope accepted: %s", badClone)
		}
	}
	pullRequest := strings.Replace(github, `"issue":{"number":42`, `"issue":{"pull_request":{},"number":42`, 1)
	if _, accepted, err := NormalizeGitHubAgentTaskIssueComment("pr-not-issue", []byte(pullRequest)); err != nil || accepted {
		t.Fatalf("PR comment entered Issue admission: accepted=%t err=%v", accepted, err)
	}
	badGitLab := strings.Replace(gitlab, `"project_id":77`, `"project_id":99`, 1)
	if _, accepted, err := NormalizeGitLabAgentTaskIssueNote("bad-scope", []byte(badGitLab)); err == nil || accepted {
		t.Fatalf("inconsistent GitLab Issue note scope accepted: accepted=%t err=%v", accepted, err)
	}
	badGitLab = `{"object_kind":"issue","project":{"id":77,"path_with_namespace":"team/project","git_http_url":"https://gitlab.example/first/team/project.git"},"object_attributes":{"action":"open","iid":42,"project_id":99,"title":"Retry loses state"},"user":{"username":"author"}}`
	if _, accepted, err := NormalizeGitLabIssue("bad-scope", []byte(badGitLab), time.Now()); err == nil || accepted {
		t.Fatalf("inconsistent GitLab Issue hook scope accepted: accepted=%t err=%v", accepted, err)
	}
}
