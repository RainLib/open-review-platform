package domain

import (
	"time"

	"github.com/google/uuid"
)

type AssignmentPage struct {
	Events []AssignmentEvent `json:"events"`
	Before string            `json:"before,omitempty"`
}

type ConsoleNote struct {
	Actor string    `json:"actor"`
	Body  string    `json:"body"`
	At    time.Time `json:"at"`
}

type AssignmentEvent struct {
	Notes      []ConsoleNote `json:"notes,omitempty"`
	Seq        int64         `json:"seq,string"`
	Kind       string        `json:"kind"`
	Assignment TaskFlow      `json:"assignment"`
	Supervisor string        `json:"supervisor,omitempty"`
	DueAt      time.Time     `json:"due_at"`
	At         time.Time     `json:"at"`
	Deliveries []DutyReceipt `json:"deliveries"`
}

type DirectReply struct {
	DestinationID                        uuid.UUID
	DestinationRevision                  int
	Tenant                               string
	Provider                             NotificationProvider
	Sender, EventID, Code, Command, Text string
	Decisions                            bool
}

type ReplyReceipt struct {
	Command  string    `json:"command"`
	Result   string    `json:"result"`
	Note     string    `json:"note,omitempty"`
	At       time.Time `json:"at"`
	Feedback string    `json:"feedback"`
}

type DutyReceipt struct {
	Replies   []ReplyReceipt       `json:"replies,omitempty"`
	Subject   string               `json:"subject,omitempty"`
	Provider  NotificationProvider `json:"provider"`
	State     string               `json:"state"`
	Attempt   int                  `json:"attempt"`
	Code      *int                 `json:"code,omitempty"`
	UpdatedAt time.Time            `json:"updated_at"`
}

// This allowlist is the complete external payload. Do not embed task details,
// question bodies, delivery credentials or the internal binding.
type DutyNotice struct {
	ID         uuid.UUID `json:"id"`
	Type       string    `json:"type"`
	Kind       string    `json:"kind"`
	TaskID     uuid.UUID `json:"task_id"`
	Repository string    `json:"repository"`
	Origin     string    `json:"origin"`
	Number     int       `json:"number"`
	Action     string    `json:"action"`
	Assignee   string    `json:"assignee,omitempty"`
	Handler    string    `json:"handler,omitempty"`
	Supervisor string    `json:"supervisor,omitempty"`
	DueAt      time.Time `json:"due_at"`
	URL        string    `json:"url"`
}
