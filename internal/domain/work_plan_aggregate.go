package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

const WorkPlanAggregateStatusTopic = "work.plan.aggregate.status"
const MaxAggregateRepositories = 4

// A caller may select an already retained provider Issue revision. It may
// not provide a provider endpoint, access token, title, or permalink for it.
type WorkPlanAggregateInput struct {
	AnalysisID uuid.UUID `json:"analysis_id"`
	Revision   int       `json:"revision"`
}

type AggregateRepository struct {
	Provider   Provider `json:"provider"`
	APIBaseURL string   `json:"api_base_url"`
	Repository string   `json:"repository"`
}

func (r AggregateRepository) Valid() bool {
	u, err := url.Parse(r.APIBaseURL)
	if err != nil || !r.Provider.Valid() || u.Hostname() == "" || u.User != nil || u.Scheme != "https" &&
		!(r.Provider == ProviderGitLab && u.Scheme == "http") || u.Fragment != "" || u.RawQuery != "" || u.RawPath != "" || u.ForceQuery ||
		u.Opaque != "" || strings.HasSuffix(r.APIBaseURL, "/") || len(r.APIBaseURL) > 512 || len(r.Repository) > 512 {
		return false
	}
	parts := strings.Split(r.Repository, "/")
	if len(parts) < 2 || r.Provider == ProviderGitHub && len(parts) != 2 {
		return false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsFunc(part, func(c rune) bool {
			return !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.ContainsRune("-_.", c))
		}) {
			return false
		}
	}
	return true
}

// NativeIssueURL derives a public coordinate from a verified installation,
// including a self-managed GitLab's optional path prefix.
func (r AggregateRepository) NativeIssueURL(number int) string {
	if number < 1 || !r.Valid() {
		return ""
	}
	u, _ := url.Parse(r.APIBaseURL)
	if r.Provider == ProviderGitHub {
		if u.Path != "" && u.Path != "/api/v3" {
			return ""
		}
		if strings.EqualFold(u.Host, "api.github.com") {
			u.Host = "github.com"
		}
		u.Path = "/" + r.Repository + "/issues/" + strconv.Itoa(number)
	} else {
		prefix, ok := strings.CutSuffix(u.Path, "/api/v4")
		if !ok {
			return ""
		}
		u.Path = prefix + "/" + r.Repository + "/-/issues/" + strconv.Itoa(number)
	}
	return u.String()
}

type WorkPlanAggregateSource struct {
	AggregateRepository
	Number int    `json:"issue_number"`
	URL    string `json:"issue_url"`
}

func (s WorkPlanAggregateSource) Valid() bool {
	return s.URL != "" && s.URL == s.NativeIssueURL(s.Number)
}

type AgentAggregateMember struct {
	AggregateRepository
	Key          string    `json:"key"`
	TaskID       uuid.UUID `json:"task_id"`
	BaseSHA      string    `json:"base_sha"`
	PlanID       uuid.UUID `json:"plan_id"`
	PlanRevision int       `json:"plan_revision"`
	PlanSHA      string    `json:"plan_sha256"`
	IssueURL     string    `json:"issue_url"`
}

// AgentAggregateBinding travels only over the existing signed attempt
// handoff. Role identifies the member, while GroupSHA is identical for all.
type AgentAggregateBinding struct {
	PlanID  uuid.UUID               `json:"plan_id"`
	PlanSHA string                  `json:"work_plan_sha256"`
	Parent  WorkPlanAggregateSource `json:"parent"`
	Role    string                  `json:"role"`
	Members []AgentAggregateMember  `json:"members"`
}

func (b AgentAggregateBinding) GroupSHA() string {
	b.Role = ""
	return aggregateHash(b)
}

func (b AgentAggregateBinding) Member() (AgentAggregateMember, bool) {
	for _, m := range b.Members {
		if m.Key == b.Role {
			return m, true
		}
	}
	return AgentAggregateMember{}, false
}

func (b AgentAggregateBinding) ValidFor(repo AggregateRepository, issue int, baseSHA string, revision int, planSHA string) bool {
	if b.PlanID == uuid.Nil || !aggregateDigest(b.PlanSHA) || !b.Parent.Valid() ||
		len(b.Members) < 2 || len(b.Members) > MaxAggregateRepositories {
		return false
	}
	seenRepo, seenTask := map[AggregateRepository]bool{}, map[uuid.UUID]bool{}
	last := ""
	for _, m := range b.Members {
		if !workPlanKey.MatchString(m.Key) || m.Key <= last || !m.AggregateRepository.Valid() ||
			m.AggregateRepository == b.Parent.AggregateRepository || seenRepo[m.AggregateRepository] || seenTask[m.TaskID] || m.TaskID == uuid.Nil ||
			!workPlanCommit.MatchString(m.BaseSHA) || m.PlanID == uuid.Nil || m.PlanRevision < 1 || !aggregateDigest(m.PlanSHA) || !validAggregateIssueURL(m.AggregateRepository, m.IssueURL) {
			return false
		}
		seenRepo[m.AggregateRepository], seenTask[m.TaskID], last = true, true, m.Key
	}
	m, ok := b.Member()
	return ok && m.AggregateRepository == repo && m.BaseSHA == baseSHA && m.PlanRevision == revision && m.PlanSHA == planSHA && m.IssueURL != "" && m.IssueURL == repo.NativeIssueURL(issue)
}

func validAggregateIssueURL(r AggregateRepository, value string) bool {
	i := strings.LastIndexByte(value, '/')
	if i < 0 {
		return false
	}
	n, err := strconv.Atoi(value[i+1:])
	return err == nil && value == r.NativeIssueURL(n)
}

type AgentAggregateHead struct {
	Key       string    `json:"key"`
	AttemptID uuid.UUID `json:"attempt_id"`
	HeadSHA   string    `json:"head_sha"`
	PatchSHA  string    `json:"patch_sha256"`
}

// This attests only the joint verifier at the exact candidate commits, not
// provider publication, individual CI, human acceptance, merge, or deployment.
type AgentAggregateProof struct {
	GroupSHA    string               `json:"group_sha256"`
	ProfileSHA  string               `json:"profile_sha256"`
	OutputSHA   string               `json:"output_sha256"`
	OutputBytes int64                `json:"output_bytes"`
	Heads       []AgentAggregateHead `json:"heads"`
}

func (p AgentAggregateProof) SHA256() string { return aggregateHash(p) }

func (p AgentAggregateProof) Valid() bool {
	if !aggregateDigest(p.GroupSHA) || !aggregateDigest(p.ProfileSHA) || !aggregateDigest(p.OutputSHA) ||
		p.OutputBytes < 0 || len(p.Heads) < 2 || len(p.Heads) > MaxAggregateRepositories {
		return false
	}
	last := ""
	seen := map[uuid.UUID]bool{}
	for _, h := range p.Heads {
		if !workPlanKey.MatchString(h.Key) || h.Key <= last || h.AttemptID == uuid.Nil || seen[h.AttemptID] ||
			!workPlanCommit.MatchString(h.HeadSHA) || !aggregateDigest(h.PatchSHA) {
			return false
		}
		last, seen[h.AttemptID] = h.Key, true
	}
	return true
}

func aggregateDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	raw, err := hex.DecodeString(value)
	return err == nil && hex.EncodeToString(raw) == value
}

func aggregateHash(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(fmt.Sprintf("marshal aggregate evidence: %v", err))
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Worker-only publication envelope. Credentials never enter the broker.
type WorkPlanAggregateStatus struct {
	Parent   WorkPlanAggregateSource
	Children []WorkPlanAggregateSource
	Comment  InteractionResponse
}

type WorkPlanRepoRoute struct {
	InstallationID uuid.UUID `json:"installation_id"`
	Repository     string    `json:"repository"`
}
type WorkPlanAggregateGroup struct {
	Parent  WorkPlanRepoRoute   `json:"parent"`
	Members []WorkPlanRepoRoute `json:"members"`
}
