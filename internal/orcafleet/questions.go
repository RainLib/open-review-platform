package orcafleet

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

// Only explicitly marked business questions enter Open Review. In particular
// agentWait prompts, permission requests and arbitrary terminal text stay local.
const questionPrefix = "OPENREVIEW_BUSINESS: "
const currentQuestion = "business-question.json"

type mail struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Kind    string `json:"message_type"`
	Body    string `json:"body"`
	From    string `json:"from_handle"`
	To      string `json:"to_handle"`
	Run     string `json:"run_id"`
	ReplyTo string `json:"in_reply_to"`
}
type mailbox struct {
	Messages []mail `json:"messages"`
}
type questionRecord struct {
	domain.OrcaQuestion
	Ticket, Dispatch, Message string
}
type answerPermit struct {
	domain.OrcaAnswer
	Until time.Time
}

func (r questionRecord) key(suffix string) string {
	return "question-" + r.ID.String() + "-" + suffix + ".json"
}
func (r questionRecord) matches(t Ticket, dispatch string) bool {
	return r.Ticket == t.hash() && r.Dispatch == dispatch && r.ID == questionID(r.Ticket, dispatch, r.Message) && !r.Expires.After(t.Deadline)
}
func questionID(ticket, dispatch, msg string) uuid.UUID {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(ticket+"/"+dispatch+"/"+msg))
}
func (m mail) business(r Route, dispatch string) bool {
	return (m.Type == "question" || m.Kind == "question") && m.From == "dispatch:"+dispatch &&
		(m.To == r.Coordinator || m.To == "run:"+r.Run) && (m.Run == "" || m.Run == r.Run) &&
		strings.HasPrefix(m.ID, "msg_") && opaqueID.MatchString(m.ID) && strings.HasPrefix(m.Body, questionPrefix)
}

type QuestionHandler func(context.Context, Receipt, domain.OrcaQuestion) (*domain.OrcaAnswer, error)
type questionHandlerKey struct{}

func WithQuestionHandler(ctx context.Context, h QuestionHandler) context.Context {
	return context.WithValue(ctx, questionHandlerKey{}, h)
}

// Queue side of the bridge. The short-lived permit is refreshed only by a
// successful signed poll. A sent/resumed receipt must reach the control plane
// before another question or a patch may be consumed.
func pollQuestion(ctx context.Context, dir string, t Ticket, r Receipt) error {
	var qr questionRecord
	if err := readJSON(filepath.Join(dir, currentQuestion), 16384, &qr); err != nil {
		return err
	}
	if !qr.matches(t, r.Dispatch) || !time.Now().Before(qr.Expires) {
		return errors.New("expired or mismatched Orca question")
	}
	h, ok := ctx.Value(questionHandlerKey{}).(QuestionHandler)
	if !ok {
		return errors.New("question relay unavailable")
	}
	if exists(dir, qr.key("sent")) {
		if exists(dir, qr.key("ack")) {
			if !exists(dir, qr.key("progress")) || exists(dir, qr.key("done")) {
				return nil
			}
			qr.State = "resumed"
		} else {
			qr.State = "sent"
		}
	}
	answer, err := h(ctx, r, qr.OrcaQuestion)
	if err != nil {
		return err
	}
	switch qr.State {
	case "resumed":
		return publish(dir, qr.key("done"), time.Now().UTC())
	case "sent":
		return publish(dir, qr.key("ack"), time.Now().UTC())
	}
	if answer == nil {
		return nil
	}
	if answer.ID != qr.ID || strings.TrimSpace(answer.Text) == "" || len(answer.Text) > 2000 {
		return errors.New("invalid business answer")
	}
	return replaceJSON(dir, qr.key("permit"), answerPermit{*answer, time.Now().Add(5 * time.Second)})
}

// Returns true while the candidate must remain quarantined.
func (c *Client) coordinate(ctx context.Context, q *Queue, dir string, t Ticket, s Status) (bool, error) {
	var pending questionRecord
	err := readJSON(filepath.Join(dir, currentQuestion), 16384, &pending)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return true, err
	}
	has := err == nil
	if has {
		if !pending.matches(t, s.Dispatch) {
			return true, errors.New("question binding changed")
		}
		if exists(dir, pending.key("done")) {
			if err := os.Remove(filepath.Join(dir, currentQuestion)); err != nil {
				return true, err
			}
			has = false
		} else if !time.Now().Before(pending.Expires) {
			return true, errors.New("question expired")
		}
	}
	if s.HumanWait != nil && *s.HumanWait {
		return true, nil
	}
	if !c.Questions {
		return has, nil
	}
	finished := s.DispatchState == "completed" && s.State == "succeeded" && s.Outcome == "succeeded"
	if has && exists(dir, pending.key("sent")) && !exists(dir, pending.key("ack")) {
		return true, nil
	}
	var box mailbox
	if err = c.call(ctx, "", []string{"orchestration", "inbox", "--run", q.route.Run, "--environment", q.route.Environment, "--limit", "100", "--full", "--json"}, &box); err != nil {
		return true, err
	}
	var next *mail
	for i := range box.Messages {
		m := &box.Messages[i]
		if !m.business(q.route, s.Dispatch) {
			continue
		}
		id := questionID(t.hash(), s.Dispatch, m.ID)
		if exists(dir, (questionRecord{OrcaQuestion: domain.OrcaQuestion{ID: id}}).key("done")) {
			continue
		}
		if has && m.ID == pending.Message {
			continue
		}
		if next != nil {
			return true, errors.New("multiple unresolved Orca questions")
		}
		next = m
	}
	if has {
		if exists(dir, pending.key("sent")) {
			if (finished || next != nil) && !exists(dir, pending.key("progress")) {
				return true, publish(dir, pending.key("progress"), time.Now().UTC())
			}
			return true, nil
		}
		if finished || next != nil {
			return true, errors.New("unresolved business question")
		}
		var permit answerPermit
		if err = readJSON(filepath.Join(dir, pending.key("permit")), 16384, &permit); errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		if err != nil || permit.ID != pending.ID {
			return true, errors.New("answer binding unavailable")
		}
		if !time.Now().Before(permit.Until) {
			return true, nil
		}
		match := false
		for _, m := range box.Messages {
			if m.ReplyTo == pending.Message {
				return true, errors.New("question already answered externally")
			}
			if m.ID == pending.Message && m.business(q.route, s.Dispatch) && strings.TrimSpace(strings.TrimPrefix(m.Body, questionPrefix)) == pending.Text {
				match = true
			}
		}
		if !match || !q.enabled() || requireActiveTicket(dir, t, time.Now()) != nil {
			return true, errors.New("original question no longer confirmed")
		}
		if err = publish(dir, pending.key("claim"), pending.Message); err != nil {
			return true, errors.New("check original reply before proceeding")
		}
		var response struct{}
		body := fmt.Sprintf("Business decision for this question only. No change to scope, credentials or permissions. Answer: %q", permit.Text)
		if err = c.call(ctx, body, []string{"orchestration", "reply", "--id", pending.Message, "--from", q.route.Coordinator, "--run", q.route.Run, "--environment", q.route.Environment, "--body-file", "-", "--json"}, &response); err != nil {
			return true, errors.New("Orca reply unconfirmed, inspect original message")
		}
		return true, publish(dir, pending.key("sent"), time.Now().UTC())
	}
	if next == nil {
		return false, nil
	}
	text := strings.TrimSpace(strings.TrimPrefix(next.Body, questionPrefix))
	if text == "" || len(text) > 1800 || strings.ContainsRune(text, 0) || finished {
		return true, errors.New("invalid business question")
	}
	qr := questionRecord{Ticket: t.hash(), Dispatch: s.Dispatch, Message: next.ID, OrcaQuestion: domain.OrcaQuestion{ID: questionID(t.hash(), s.Dispatch, next.ID), State: "open", Text: text, Expires: t.Deadline.UTC().Truncate(time.Microsecond)}}
	return true, publish(dir, currentQuestion, qr)
}
