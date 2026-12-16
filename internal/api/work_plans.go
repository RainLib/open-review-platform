package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

type workPlanStore interface {
	ListWorkPlans(context.Context, string, string) ([]domain.WorkPlanSummary, error)
	CreateWorkPlan(context.Context, string, string, domain.WorkPlanDraft) (domain.WorkPlanDetail, error)
	GetWorkPlan(context.Context, string, string, uuid.UUID) (domain.WorkPlanDetail, error)
	EditWorkPlan(context.Context, string, string, uuid.UUID, domain.WorkPlanEdit) (domain.WorkPlanDetail, error)
	ApproveWorkPlan(context.Context, string, string, uuid.UUID, domain.WorkPlanApproval) (domain.WorkPlanDetail, error)
	RetryWorkPlanItem(context.Context, string, string, uuid.UUID, uuid.UUID) error
	DecideWorkPlanItem(context.Context, string, string, uuid.UUID, uuid.UUID, domain.WorkPlanDecision) error
}

const workPlanJSONLimit = 160 << 10

func workPlanError(w http.ResponseWriter, err error) {
	if err == nil {
		return
	}
	switch {
	case errors.Is(err, store.ErrInvalidWorkPlan):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, store.ErrForbidden):
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "This action is not permitted for your workspace role or repository scope."})
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Work plan, item or verified repository was not found in this workspace."})
	case errors.Is(err, store.ErrAgentTaskDisabled):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Each target must enable manual Agent mode, criterion evidence and required independent checks."})
	case errors.Is(err, store.ErrConflict):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "The work plan revision, request key, item state or provider route conflicts with the current state. Refresh and review."})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Work plan operation could not complete."})
	}
}

func (s *Server) workPlans(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticateUser(w, r)
	if !ok {
		return
	}
	backend, ok := s.store.(workPlanStore)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Work plan service is unavailable."})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	ctx, actor, slug := r.Context(), principal.Subject, r.PathValue("slug")
	method := r.Method
	if method == http.MethodHead {
		method = http.MethodGet
	}
	rawID := r.PathValue("planID")
	if rawID == "" {
		if method == http.MethodGet {
			items, err := backend.ListWorkPlans(ctx, actor, slug)
			if err != nil {
				workPlanError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"work_plans": items})
			return
		}
		var input domain.WorkPlanDraft
		if !decodeJSONLimit(w, r, &input, workPlanJSONLimit) {
			return
		}
		detail, err := backend.CreateWorkPlan(ctx, actor, slug, input)
		if err != nil {
			workPlanError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, detail)
		return
	}
	id, err := uuid.Parse(rawID)
	if err != nil || id == uuid.Nil {
		workPlanError(w, store.ErrNotFound)
		return
	}
	var detail domain.WorkPlanDetail
	status := http.StatusOK
	switch method {
	case http.MethodGet:
		detail, err = backend.GetWorkPlan(ctx, actor, slug, id)
	case http.MethodPut:
		var input domain.WorkPlanEdit
		if !decodeJSONLimit(w, r, &input, workPlanJSONLimit) {
			return
		}
		detail, err = backend.EditWorkPlan(ctx, actor, slug, id, input)
	case http.MethodPost:
		status = http.StatusAccepted
		if r.PathValue("itemID") != "" {
			itemID, err := uuid.Parse(r.PathValue("itemID"))
			if err != nil || itemID == uuid.Nil {
				workPlanError(w, store.ErrNotFound)
				return
			}
			if r.PathValue("action") == "human-evidence" {
				var input domain.HumanReceipt
				if !decodeJSON(w, r, &input) {
					return
				}
				recorder, ok := s.store.(interface {
					RecordHumanDelivery(context.Context, string, string, uuid.UUID, uuid.UUID, domain.HumanReceipt) error
				})
				if !ok {
					http.Error(w, "human receipts unavailable", http.StatusServiceUnavailable)
					return
				}
				err = recorder.RecordHumanDelivery(ctx, actor, slug, id, itemID, input)
			} else if r.PathValue("action") == "decision" {
				var input domain.WorkPlanDecision
				if !decodeJSON(w, r, &input) {
					return
				}
				err = backend.DecideWorkPlanItem(ctx, actor, slug, id, itemID, input)
			} else if r.PathValue("action") == "" {
				err = backend.RetryWorkPlanItem(ctx, actor, slug, id, itemID)
			} else {
				http.NotFound(w, r)
				return
			}
			if err != nil {
				workPlanError(w, err)
				return
			}
			writeJSON(w, status, map[string]string{"status": "queued"})
			return
		}
		var input domain.WorkPlanApproval
		if !decodeJSON(w, r, &input) {
			return
		}
		detail, err = backend.ApproveWorkPlan(ctx, actor, slug, id, input)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if err != nil {
		workPlanError(w, err)
		return
	}
	writeJSON(w, status, detail)
}

type workPlanGroupStore interface {
	SaveWorkPlanAggregateGroup(context.Context, string, string, domain.WorkPlanAggregateGroup) (domain.WorkPlanAggregateGroup, error)
	GetWorkPlanAggregateGroup(context.Context, string, string, domain.WorkPlanRepoRoute) (domain.WorkPlanAggregateGroup, error)
}

func (s *Server) workPlanRepositoryGroups(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticateUser(w, r)
	if !ok {
		return
	}
	backend, ok := s.store.(workPlanGroupStore)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Work plan repository grouping is unavailable."})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var group domain.WorkPlanAggregateGroup
	var err error
	if r.Method == http.MethodPut {
		if !decodeJSON(w, r, &group) {
			return
		}
		group, err = backend.SaveWorkPlanAggregateGroup(r.Context(), principal.Subject, r.PathValue("slug"), group)
	} else {
		repository := r.URL.Query().Get("repository")
		installationID, inputErr := uuid.Parse(r.URL.Query().Get("installation_id"))
		if inputErr != nil || installationID == uuid.Nil || repository == "" {
			workPlanError(w, store.ErrInvalidWorkPlan)
			return
		}
		group, err = backend.GetWorkPlanAggregateGroup(r.Context(), principal.Subject, r.PathValue("slug"), domain.WorkPlanRepoRoute{InstallationID: installationID, Repository: repository})
	}
	if err != nil {
		workPlanError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, group)
}
