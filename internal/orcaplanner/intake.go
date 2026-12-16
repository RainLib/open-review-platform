package orcaplanner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

// IntakeSource is a trusted operator policy, never populated from Issue text.
type IntakeSource struct {
	Provider       domain.Provider `json:"provider"`
	APIBaseURL     string          `json:"api_base_url"`
	InstallationID uuid.UUID       `json:"installation_id"`
	Repository     string          `json:"repository"`
	PlannerLabel   string          `json:"planner_label"`
	BatchSize      int             `json:"batch_size"`
	AllowLoopback  bool            `json:"allow_loopback_fixture,omitempty"`
}
type IntakeEvent struct {
	State      string    `json:"state"`
	AnalysisID uuid.UUID `json:"analysis_id,omitempty"`
	Revision   int       `json:"revision,omitempty"`
	PlanID     uuid.UUID `json:"plan_id,omitempty"`
	Dispatch   string    `json:"dispatch,omitempty"`
	Reason     string    `json:"reason,omitempty"`
}
type intakeActive struct {
	Summary domain.ProviderIssueAnalysisSummary `json:"summary"`
	Request Request                             `json:"request"`
}

var errPlannerLabelMissing = errors.New("provider Issue lacks the configured planner label")
var errParentSuperseded = errors.New("the retained parent Issue has a newer revision")
var errSupersededWorkerActive = errors.New("the Planner for a superseded revision has not finished")

func validateSource(s IntakeSource) error {
	if !s.Provider.Valid() || s.InstallationID == uuid.Nil || s.BatchSize < 1 || s.BatchSize > 100 || s.PlannerLabel == "" || len(s.PlannerLabel) > 100 || strings.TrimSpace(s.PlannerLabel) != s.PlannerLabel || strings.ContainsAny(s.PlannerLabel, "\r\n\x00") {
		return errors.New("invalid intake source policy")
	}
	repo := domain.AggregateRepository{Provider: s.Provider, APIBaseURL: s.APIBaseURL, Repository: s.Repository}
	u, err := url.Parse(s.APIBaseURL)
	if err == nil && u.Scheme == "https" && repo.Valid() {
		return nil
	}
	if err != nil || !s.AllowLoopback || u.Scheme != "http" || u.User != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return errors.New("provider source must be a fixed HTTPS API origin")
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || !ip.IsLoopback() {
		return errors.New("fixture provider must use an IP loopback")
	}
	test := repo
	test.APIBaseURL = "https://example.test"
	if !test.Valid() || (u.Path != "" && u.Path != "/api/v4") {
		return errors.New("invalid fixture source")
	}
	return nil
}
func intakeHTTP(ctx context.Context, endpoint, token string, target any) error {
	if token == "" || strings.ContainsAny(token, "\r\n") {
		return errors.New("intake credentials are required")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("intake read returned HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil {
		return err
	}
	if len(b) > 1<<20 {
		return errors.New("intake response exceeds limit")
	}
	return json.Unmarshal(b, target)
}
func containsLabel(labels []string, want string) bool {
	for _, s := range labels {
		if s == want {
			return true
		}
	}
	return false
}
func sameLabels(a, b []string) bool {
	a = append([]string(nil), a...)
	b = append([]string(nil), b...)
	sort.Strings(a)
	sort.Strings(b)
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
func sameIssueIdentity(a, b domain.ProviderIssueAnalysisSummary) bool {
	return a.ID == b.ID && a.InstallationID == b.InstallationID && a.Provider == b.Provider && a.APIBaseURL == b.APIBaseURL && a.Repository == b.Repository && a.IssueNumber == b.IssueNumber
}
func boundedIssue(s string, n int) string {
	v := []rune(strings.TrimSpace(s))
	if len(v) > n {
		v = v[:n]
	}
	return string(v)
}
func marker(body string) bool {
	return strings.Contains(body, domain.WorkPlanMarkerPrefix) || strings.Contains(body, "open-review-platform:external-issue:")
}
func issueKey(tenant string, s domain.ProviderIssueAnalysisSummary) uuid.UUID {
	raw, _ := json.Marshal(struct {
		Tenant           string
		Installation     uuid.UUID
		Provider         domain.Provider
		Base, Repository string
		Number           int
		Analysis         uuid.UUID
		Revision         int
	}{tenant, s.InstallationID, s.Provider, s.APIBaseURL, s.Repository, s.IssueNumber, s.ID, s.Revision})
	return uuid.NewSHA1(uuid.NameSpaceOID, raw)
}

func checkGroup(ctx context.Context, route Route, src IntakeSource, token string) error {
	query := url.Values{"installation_id": {src.InstallationID.String()}, "repository": {src.Repository}}
	var group domain.WorkPlanAggregateGroup
	if err := intakeHTTP(ctx, route.Origin+"/v1/tenants/"+route.Tenant+"/work-plan-repository-groups?"+query.Encode(), token, &group); err != nil {
		return err
	}
	if group.Parent.InstallationID != src.InstallationID || group.Parent.Repository != src.Repository || len(group.Members) == 0 {
		return errors.New("aggregate repository is not registered")
	}
	if group.PlannerLabel != "" && group.PlannerLabel != src.PlannerLabel {
		return errors.New("planner label differs from registered aggregate group")
	}
	members := map[Repository]bool{}
	for _, m := range group.Members {
		members[Repository{m.InstallationID, m.Repository}] = true
	}
	for _, r := range route.Catalog {
		if !members[r] {
			return errors.New("planner catalog is not in current aggregate group")
		}
	}
	return nil
}
func checkSnapshot(ctx context.Context, route Route, src IntakeSource, summary domain.ProviderIssueAnalysisSummary, userToken, providerToken string) (domain.ProviderIssueAnalysisDetail, error) {
	var d domain.ProviderIssueAnalysisDetail
	if summary.ID == uuid.Nil || summary.InstallationID != src.InstallationID || summary.Provider != src.Provider || summary.APIBaseURL != src.APIBaseURL || summary.Repository != src.Repository || summary.IssueNumber < 1 || summary.Revision < 1 {
		return d, errors.New("Issue is outside the configured aggregate source")
	}
	if err := checkGroup(ctx, route, src, userToken); err != nil {
		return d, err
	}
	if err := intakeHTTP(ctx, route.Origin+"/v1/tenants/"+route.Tenant+"/provider-issues/"+summary.ID.String(), userToken, &d); err != nil {
		return d, err
	}
	if !sameIssueIdentity(summary, d.ProviderIssueAnalysisSummary) || d.Body == nil || !d.RetryReadiness.InstallationReady || marker(*d.Body) {
		return d, errors.New("retained Issue changed, is not authorized, or is a generated child")
	}
	if d.Revision > summary.Revision {
		return d, errParentSuperseded
	}
	if d.Revision != summary.Revision || d.Title != summary.Title || !sameLabels(summary.Labels, d.Labels) {
		return d, errors.New("retained Issue no longer matches the listed requirement")
	}
	var endpoint string
	if src.Provider == domain.ProviderGitHub {
		owner, repo, _ := strings.Cut(src.Repository, "/")
		endpoint = src.APIBaseURL + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/issues/" + strconv.Itoa(summary.IssueNumber)
	} else {
		endpoint = src.APIBaseURL + "/projects/" + url.PathEscape(src.Repository) + "/issues/" + strconv.Itoa(summary.IssueNumber)
	}
	var live struct {
		Number      int             `json:"number"`
		IID         int             `json:"iid"`
		State       string          `json:"state"`
		Title       string          `json:"title"`
		Body        string          `json:"body"`
		Description string          `json:"description"`
		PullRequest json.RawMessage `json:"pull_request"`
		Labels      json.RawMessage `json:"labels"`
	}
	if err := intakeHTTP(ctx, endpoint, providerToken, &live); err != nil {
		return d, err
	}
	var labels []string
	if src.Provider == domain.ProviderGitHub {
		var rows []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(live.Labels, &rows); err != nil {
			return d, errors.New("invalid provider labels")
		}
		for _, v := range rows {
			labels = append(labels, strings.TrimSpace(v.Name))
		}
		if live.Number != summary.IssueNumber || live.State != "open" || len(live.PullRequest) > 0 && string(live.PullRequest) != "null" {
			return d, errors.New("provider Issue is closed, changed, or is a pull request")
		}
	} else {
		if err := json.Unmarshal(live.Labels, &labels); err != nil {
			return d, errors.New("invalid provider labels")
		}
		if live.IID != summary.IssueNumber || live.State != "opened" {
			return d, errors.New("provider Issue is closed or changed")
		}
		live.Body = live.Description
	}
	// A GitHub label-only webhook never replaces the retained requirement text.
	// Use the current provider label for routing and the retained revision for scope.
	if !containsLabel(labels, src.PlannerLabel) {
		return d, errPlannerLabelMissing
	}
	if boundedIssue(live.Title, 500) != d.Title || boundedIssue(live.Body, 30000) != *d.Body || marker(live.Body) {
		return d, errors.New("provider Issue text is stale or it is a generated child")
	}
	return d, nil
}
func requestFor(route Route, d domain.ProviderIssueAnalysisDetail) (Request, error) {
	requirement := "Title: " + d.Title + "\n\n" + *d.Body
	if len(requirement) > 6000 || len(strings.TrimSpace(requirement)) < 3 {
		return Request{}, errors.New("retained Issue exceeds planner requirement limit")
	}
	return Request{IdempotencyKey: issueKey(route.Tenant, d.ProviderIssueAnalysisSummary), Requirement: requirement, Repositories: append([]Repository(nil), route.Catalog...), ParentIssue: &domain.WorkPlanAggregateInput{AnalysisID: d.ID, Revision: d.Revision}}, nil
}

// A newer requirement gets its own request key. Release this worktree only
// after proving the old request never launched or its original worker finished.
func supersededPlannerFinished(ctx context.Context, route Route, state, binary string, key uuid.UUID) (string, bool, error) {
	dir := filepath.Join(state, key.String())
	var rec receipt
	if err := read(filepath.Join(dir, "receipt.json"), &rec); err != nil {
		if !os.IsNotExist(err) {
			return "", false, err
		}
		if _, claimErr := os.Stat(filepath.Join(dir, "launch")); os.IsNotExist(claimErr) {
			return "", true, nil
		}
		return "", false, errors.New("superseded Planner has an unconfirmed launch; inspect the original Run")
	}
	obs, err := observePlanner(ctx, binary, route, rec)
	if err != nil {
		return rec.Dispatch, false, err
	}
	finished := obs.Dispatch.Status == "completed" && obs.Worker.State == "succeeded" && obs.Projection.Outcome == "succeeded"
	failed := (obs.Dispatch.Status == "completed" || obs.Dispatch.Status == "failed") && obs.Worker.State == "failed" && obs.Projection.Outcome == "failed"
	cancelled := (obs.Dispatch.Status == "cancelled" || obs.Dispatch.Status == "canceled") &&
		(obs.Worker.State == "cancelled" || obs.Worker.State == "canceled") &&
		(obs.Projection.Outcome == "cancelled" || obs.Projection.Outcome == "canceled")
	return rec.Dispatch, finished || failed || cancelled, nil
}

func intakeLock(ctx context.Context, state string) (*os.File, error) {
	f, e := os.OpenFile(filepath.Join(state, "intake.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	for {
		e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if e == nil {
			return f, nil
		}
		if e != syscall.EAGAIN && e != syscall.EWOULDBLOCK {
			f.Close()
			return nil, e
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Bind every intake using this OS account and worktree to one persistent state
// directory. The account-wide registry survives restarts and prevents a second
// service with a different state directory from launching into the same tree.
var intakeHome = func() (string, error) {
	u, err := user.Current()
	if err != nil {
		return "", err
	}
	return u.HomeDir, nil
}

func bindIntakeWorktree(ctx context.Context, worktree, state string) (*os.File, error) {
	cache, err := intakeHome()
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(cache, 0700); err != nil {
		return nil, err
	}
	cache, err = filepath.EvalSymlinks(cache)
	if err != nil {
		return nil, err
	}
	registry := filepath.Join(cache, ".openreview-orca-intake")
	if err = os.Mkdir(registry, 0700); err != nil && !os.IsExist(err) {
		return nil, err
	}
	if err = privateDir(registry); err != nil {
		return nil, err
	}
	gate, err := intakeLock(ctx, registry)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(worktree))
	key := hex.EncodeToString(sum[:])
	claimPath := filepath.Join(registry, key+".json")
	var claim struct {
		Worktree string `json:"worktree"`
		State    string `json:"state"`
	}
	err = read(claimPath, &claim)
	if os.IsNotExist(err) {
		claim.Worktree, claim.State = worktree, state
		err = put(claimPath, claim)
	} else if err == nil && (claim.Worktree != worktree || claim.State != state) {
		err = errors.New("worktree already belongs to a different intake state directory")
	}
	_ = syscall.Flock(int(gate.Fd()), syscall.LOCK_UN)
	gate.Close()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(registry, key)
	if err = os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
		return nil, err
	}
	if err = privateDir(path); err != nil {
		return nil, err
	}
	return intakeLock(ctx, path)
}

// IntakeOnce processes at most a bounded page sequentially, holding a private
// per-route lock and retaining an active claim across process restarts.
func IntakeOnce(ctx context.Context, sourceFile, routeFile, state, binary, userToken, providerToken string, emit func(IntakeEvent) error) error {
	var src IntakeSource
	var route Route
	if err := read(sourceFile, &src); err != nil {
		return err
	}
	if err := read(routeFile, &route); err != nil {
		return err
	}
	if err := privateDir(state); err != nil {
		return err
	}
	if err := validateSource(src); err != nil {
		return err
	}
	// Reuse the planner route's origin, worktree and catalog validation.
	dummy := Request{IdempotencyKey: uuid.New(), Requirement: "intake route validation", Repositories: route.Catalog}
	if err := validRoute(route, dummy, state); err != nil {
		return err
	}
	worktreeLock, err := bindIntakeWorktree(ctx, route.WorktreePath, state)
	if err != nil {
		return err
	}
	defer worktreeLock.Close()
	defer syscall.Flock(int(worktreeLock.Fd()), syscall.LOCK_UN)
	lock, err := intakeLock(ctx, state)
	if err != nil {
		return err
	}
	defer lock.Close()
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	activePath := filepath.Join(state, "intake-active.json")
	process := func(a intakeActive) error {
		validate := func(ctx context.Context) error {
			d, e := checkSnapshot(ctx, route, src, a.Summary, userToken, providerToken)
			if e != nil {
				return e
			}
			q, e := requestFor(route, d)
			if e != nil {
				return e
			}
			x, _ := json.Marshal(q)
			y, _ := json.Marshal(a.Request)
			if string(x) != string(y) {
				return errors.New("active retained Issue snapshot or request changed")
			}
			return nil
		}
		requestPath := filepath.Join(state, "intake-request-"+a.Request.IdempotencyKey.String()+".json")
		if err := put(requestPath, a.Request); err != nil {
			return err
		}
		result, err := followValidated(ctx, requestPath, routeFile, state, binary, userToken, true, validate)
		if errors.Is(err, errParentSuperseded) {
			dispatch, finished, observeErr := supersededPlannerFinished(ctx, route, state, binary, a.Request.IdempotencyKey)
			if observeErr != nil {
				return observeErr
			}
			event := IntakeEvent{State: "superseded", AnalysisID: a.Summary.ID, Revision: a.Summary.Revision, Dispatch: dispatch}
			if !finished {
				event.State = "awaiting_superseded_worker"
			}
			if err := emit(event); err != nil {
				return err
			}
			if !finished {
				return errSupersededWorkerActive
			}
			if err := os.Remove(activePath); err != nil {
				return err
			}
			return syncDir(state)
		}
		if err != nil {
			return fmt.Errorf("active Issue %s revision %d: %w", a.Summary.ID, a.Summary.Revision, err)
		}
		if result.State != "draft" {
			if e := emit(IntakeEvent{State: result.State, AnalysisID: a.Summary.ID, Revision: a.Summary.Revision, Dispatch: result.Dispatch}); e != nil {
				return e
			}
			return errors.New("active planner requires attention; resolve it in the original Run and restart")
		}
		if err = emit(IntakeEvent{State: "draft", AnalysisID: a.Summary.ID, Revision: a.Summary.Revision, PlanID: result.PlanID, Dispatch: result.Dispatch}); err != nil {
			return err
		}
		if err = os.Remove(activePath); err != nil {
			return err
		}
		return syncDir(state)
	}
	var active intakeActive
	if err = read(activePath, &active); err == nil {
		return process(active)
	} else if !os.IsNotExist(err) {
		return err
	}
	var page domain.ProviderIssueAnalysisPage
	query := url.Values{"q": {src.Repository}, "limit": {strconv.Itoa(src.BatchSize)}}
	var scan struct {
		Tenant string                        `json:"tenant"`
		Origin string                        `json:"origin"`
		Source IntakeSource                  `json:"source"`
		Next   *domain.ProviderIssuePosition `json:"next,omitempty"`
	}
	positionFile := filepath.Join(state, "intake-scan.json")
	if err := read(positionFile, &scan); err != nil && !os.IsNotExist(err) {
		return err
	}
	if scan.Next != nil && scan.Source == src && scan.Tenant == route.Tenant && scan.Origin == route.Origin {
		query.Set("before_updated_at", scan.Next.UpdatedAt.UTC().Format(time.RFC3339Nano))
		query.Set("before_id", scan.Next.ID.String())
	}
	if err = intakeHTTP(ctx, route.Origin+"/v1/tenants/"+route.Tenant+"/provider-issues?"+query.Encode(), userToken, &page); err != nil {
		return err
	}
	if len(page.Items) > src.BatchSize {
		return errors.New("intake response exceeded configured batch")
	}
	if page.Next != nil {
		if len(page.Items) != src.BatchSize || page.Next.ID == uuid.Nil || page.Next.UpdatedAt.IsZero() {
			return errors.New("invalid retained Issue page position")
		}
		last := page.Items[len(page.Items)-1]
		if last.ID != page.Next.ID || !last.UpdatedAt.Equal(page.Next.UpdatedAt) {
			return errors.New("retained Issue page position does not match its last item")
		}
	}
	for _, s := range page.Items {
		if s.InstallationID != src.InstallationID || s.Provider != src.Provider || s.APIBaseURL != src.APIBaseURL || s.Repository != src.Repository {
			continue
		}
		key := issueKey(route.Tenant, s)
		if _, err := os.Stat(filepath.Join(state, key.String(), "result.json")); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return err
		}
		d, err := checkSnapshot(ctx, route, src, s, userToken, providerToken)
		if err != nil {
			if errors.Is(err, errPlannerLabelMissing) && !containsLabel(s.Labels, src.PlannerLabel) {
				continue
			}
			if e := emit(IntakeEvent{State: "skipped", AnalysisID: s.ID, Revision: s.Revision, Reason: err.Error()}); e != nil {
				return e
			}
			continue
		}
		q, err := requestFor(route, d)
		if err != nil {
			if e := emit(IntakeEvent{State: "skipped", AnalysisID: s.ID, Revision: s.Revision, Reason: err.Error()}); e != nil {
				return e
			}
			continue
		}
		active = intakeActive{Summary: s, Request: q}
		if err = put(activePath, active); err != nil {
			return err
		}
		if err = process(active); err != nil {
			return err
		}
	}
	scan.Tenant, scan.Origin, scan.Source, scan.Next = route.Tenant, route.Origin, src, page.Next
	return put(positionFile, scan)
}
func IntakeLoop(ctx context.Context, source, route, state, binary, userToken, providerToken string, once bool, interval time.Duration, emit func(IntakeEvent) error) error {
	for {
		if err := IntakeOnce(ctx, source, route, state, binary, userToken, providerToken, emit); err != nil && !errors.Is(err, errSupersededWorkerActive) {
			return err
		}
		if once {
			return nil
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
