package domain

import (
	"github.com/google/uuid"
	"strconv"
	"strings"
)

// ParseSessionCommand is Issue-only. Keep free text out of command receipts.
func ParseSessionCommand(body string) (SessionAction, string, bool) {
	var a SessionAction
	f := strings.Fields(body)
	if len(f) < 3 || !strings.EqualFold(f[0], "@openreview") {
		return a, "", false
	}
	id, err := uuid.Parse(f[2])
	if err != nil || id == uuid.Nil || id.String() != f[2] {
		return a, "", false
	}
	a.Action = strings.ToLower(f[1])
	normalized := "@openreview " + a.Action + " " + id.String()
	switch a.Action {
	case "analyze":
		if len(f) != 3 {
			return a, "", false
		}
		a.PlanID = id
	case "takeover":
		if len(f) != 4 {
			return a, "", false
		}
		rev, e := strconv.Atoi(f[3])
		if e != nil || rev < 1 {
			return a, "", false
		}
		a.Revision = rev
		normalized += " " + f[3]
	case "answer", "followup":
		a.Text = strings.Join(f[3:], " ")
		if a.Text == "" || len(a.Text) > 2000 || strings.ContainsRune(a.Text, 0) {
			return a, "", false
		}
		if a.Action == "answer" {
			a.QuestionID = id
		} else {
			a.SessionID = id
		}
		normalized += " <text>"
	default:
		return a, "", false
	}
	return a, normalized, true
}
