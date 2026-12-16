package orcafleet

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
)

func TestOrcaBusinessQuestionRoundTrip(t *testing.T) {
	for _, kind := range []string{"success", "withdrawn", "unknown", "wrong_dispatch", "disabled", "expired"} {
		t.Run(kind, func(t *testing.T) {
			q, tk, dir, r, _ := fixture(t)
			message := mail{ID: "msg_1", Type: "question", From: "dispatch:" + r.Dispatch, To: q.route.Coordinator, Run: q.route.Run, Body: questionPrefix + "Include header?"}
			if kind == "wrong_dispatch" {
				message.From = "dispatch:ctx_other"
			}
			sent := 0
			c := Client{Questions: kind != "disabled", environment: q.route.Environment, run: func(_ context.Context, stdin string, args []string, dst any) error {
				switch args[1] {
				case "inbox":
					dst.(*mailbox).Messages = []mail{{ID: "msg_private", Type: "question", Body: "permission prompt"}, message}
				case "reply":
					sent++
					if !slices.Contains(args, "msg_1") || !slices.Contains(args, q.route.Run) || !slices.Contains(args, "--body-file") || !strings.Contains(stdin, "Include header only") {
						t.Fatal("bad reply")
					}
					if kind == "unknown" {
						return errors.New("lost response")
					}
				default:
					t.Fatal(args)
				}
				return nil
			}}
			s := Status{Receipt: r, DispatchState: "dispatched"}
			step := func() (bool, error) { return c.coordinate(t.Context(), q, dir, tk, s) }
			blocked, err := step()
			if err != nil {
				t.Fatal(err)
			}
			if kind == "disabled" || kind == "wrong_dispatch" {
				if blocked || exists(dir, currentQuestion) {
					t.Fatal("foreign question entered control plane")
				}
				return
			}
			if !blocked {
				t.Fatal("unanswered question not blocking")
			}
			var stages []string
			ctx := WithQuestionHandler(t.Context(), func(_ context.Context, bound Receipt, question domain.OrcaQuestion) (*domain.OrcaAnswer, error) {
				if bound.Dispatch != r.Dispatch || question.Text != "Include header?" {
					t.Fatal("wrong question")
				}
				stages = append(stages, question.State)
				if question.State == "open" {
					return &domain.OrcaAnswer{ID: question.ID, Text: "Include header only"}, nil
				}
				return nil, nil
			})
			if err = pollQuestion(ctx, dir, tk, r); err != nil {
				t.Fatal(err)
			}
			if kind == "withdrawn" {
				if os.Remove(filepath.Join(dir, liveFile)) != nil {
					t.Fatal("revoke")
				}
			}
			if kind == "expired" {
				var record questionRecord
				if readJSON(filepath.Join(dir, currentQuestion), 16384, &record) != nil {
					t.Fatal("question")
				}
				record.Expires = time.Now().Add(-time.Minute)
				if replaceJSON(dir, currentQuestion, record) != nil {
					t.Fatal("expire")
				}
			}
			if kind != "success" {
				for range 2 {
					if _, err := step(); err == nil {
						t.Fatal("unconfirmed, expired or revoked reply accepted")
					}
				}
				if kind == "unknown" && sent != 1 || kind != "unknown" && sent != 0 {
					t.Fatal("unsafe reply count", sent)
				}
				return
			}
			if blocked, err = step(); err != nil || !blocked || sent != 1 {
				t.Fatal("reply", sent, err)
			}
			if err = pollQuestion(ctx, dir, tk, r); err != nil {
				t.Fatal(err)
			}
			if blocked, err = step(); err != nil || !blocked {
				t.Fatal("delivery mistaken for resume")
			}
			s.State, s.Outcome, s.DispatchState = "succeeded", "succeeded", "completed"
			if blocked, err = step(); err != nil || !blocked {
				t.Fatal(err)
			}
			if err = pollQuestion(ctx, dir, tk, r); err != nil {
				t.Fatal(err)
			}
			if blocked, err = step(); err != nil || blocked || sent != 1 || strings.Join(stages, ",") != "open,sent,resumed" {
				t.Fatal(stages, blocked, sent, err)
			}
		})
	}
}
