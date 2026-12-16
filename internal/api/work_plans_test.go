package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

type workPlanAPIStore struct {
	recordingStore
	workPlanStore
	approval domain.WorkPlanApproval
	approved int
	err      error
	decision domain.WorkPlanDecision
	decided  int
}

func (s *workPlanAPIStore) DecideWorkPlanItem(_ context.Context, actor, slug string, _, _ uuid.UUID, input domain.WorkPlanDecision) error {
	s.decided++
	s.decision = input
	if actor != "operator" || slug != "acme" {
		return store.ErrForbidden
	}
	return s.err
}

func TestWorkPlanDecisionAPI(t *testing.T) {
	backend := &workPlanAPIStore{}
	mux := http.NewServeMux()
	New(backend, fixedAuthenticator{}, "secret", "gitlab-secret").Register(mux)
	endpoint := "/v1/tenants/acme/work-plans/" + uuid.NewString() + "/items/" + uuid.NewString() + "/decision"
	decision := domain.WorkPlanDecision{RequestID: uuid.New(), Revision: 1, PlanSHA: strings.Repeat("a", 64), Handling: "human", Reason: "Assign", AssigneeID: "9007199254740993"}
	raw, _ := json.Marshal(decision)
	for _, tc := range []struct {
		err    error
		status int
	}{{nil, 202}, {store.ErrConflict, 409}, {store.ErrForbidden, 403}} {
		backend.err = tc.err
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(string(raw))))
		if w.Code != tc.status || backend.decision != decision || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("response: %d %s", w.Code, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(`{"handling":"human","provider_url":"https://invalid.example"}`)))
	if w.Code != 400 || backend.decided != 3 {
		t.Fatalf("unexpected authority: %d %s", w.Code, w.Body.String())
	}
}

func (s *workPlanAPIStore) ApproveWorkPlan(_ context.Context, actor, slug string, id uuid.UUID, input domain.WorkPlanApproval) (domain.WorkPlanDetail, error) {
	s.approved++
	s.approval = input
	if actor != "operator" || slug != "acme" {
		return domain.WorkPlanDetail{}, store.ErrForbidden
	}
	return domain.WorkPlanDetail{WorkPlanSummary: domain.WorkPlanSummary{ID: id, State: "approved"}}, s.err
}

func TestWorkPlanAPIApprovesOnlyTheReviewedRevision(t *testing.T) {
	backend := &workPlanAPIStore{}
	mux := http.NewServeMux()
	New(backend, fixedAuthenticator{}, "secret", "gitlab-secret").Register(mux)
	endpoint := "/v1/tenants/acme/work-plans/" + uuid.NewString() + "/approve"
	approval := domain.WorkPlanApproval{Revision: 3, PlanSHA: strings.Repeat("a", 64)}
	raw, _ := json.Marshal(approval)
	for _, tc := range []struct {
		err    error
		status int
	}{{nil, 202}, {store.ErrConflict, 409}, {store.ErrForbidden, 403}} {
		backend.err = tc.err
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(string(raw))))
		if response.Code != tc.status || backend.approval != approval || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("received %d %s with %+v", response.Code, response.Body.String(), backend.approval)
		}
	}
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(`{"revision":1,"plan_sha256":"abc","provider_url":"https://invalid.example"}`)))
	if response.Code != 400 || backend.approved != 3 {
		t.Fatalf("unknown authority reached the store: %d %s", response.Code, response.Body.String())
	}
}
