package domain

import (
	"time"

	"github.com/google/uuid"
)

// Only opaque platform handles are exposed to the console. Native identifiers
// are for the owning runtime. In particular, Orca transcripts stay local.
type AgentSession struct {
	ID          uuid.UUID      `json:"id"`
	Controller  string         `json:"controller"`
	Node        string         `json:"node"`
	PlanID      *uuid.UUID     `json:"plan_id,omitempty"`
	Online      bool           `json:"online,omitempty"`
	ParentID    *uuid.UUID     `json:"parent_session_id,omitempty"`
	Question    *AgentQuestion `json:"question,omitempty"`
	Observation string         `json:"observation,omitempty"`
	ObservedAt  *time.Time     `json:"observed_at,omitempty"`
	Detached    bool           `json:"detached"`
	Turns       []AgentTurn    `json:"turns,omitempty"`
}
type AgentTurn struct {
	ID          uuid.UUID  `json:"id"`
	Purpose     string     `json:"purpose"`
	State       string     `json:"state"`
	Instruction string     `json:"instruction,omitempty"`
	RetryOf     *uuid.UUID `json:"retry_of,omitempty"`
	Result      string     `json:"result,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
}
type SessionAction struct {
	PermitID   uuid.UUID `json:"permit_id"`
	Digest     string    `json:"digest"`
	HandoffID  uuid.UUID `json:"handoff_id"`
	QuestionID uuid.UUID `json:"question_id"`
	Text       string    `json:"text"`
	Revision   int       `json:"revision"`
	Action     string    `json:"action"`
	RequestID  uuid.UUID `json:"request_id"`
	PlanID     uuid.UUID `json:"plan_id"`
	SessionID  uuid.UUID `json:"session_id"`
	TurnID     uuid.UUID `json:"turn_id"`
}
type SessionReceipt struct {
	SessionID uuid.UUID `json:"session_id"`
	TurnID    uuid.UUID `json:"turn_id"`
}
type AnalysisNode struct {
	Name, Repository, Profile, PoolKey   string
	TenantID, InstallationID, InstanceID uuid.UUID
	Capacity                             int
}
type AnalysisJob struct {
	SessionReceipt
	ThreadID, Purpose, BaseSHA, Plan, Previous, Instruction string
}

type AgentQuestion struct {
	ID      uuid.UUID `json:"id"`
	Text    string    `json:"question"`
	Expires time.Time `json:"expires_at"`
}
type AgentHandoff struct {
	Actor    string    `json:"actor"`
	Previous string    `json:"previous_state"`
	Created  time.Time `json:"created_at"`
}

// The provider sees only the opaque question id. Native mailbox handles never
// leave the bridge, and the answer is returned only on a live signed poll.
type OrcaQuestion struct {
	ID      uuid.UUID `json:"id"`
	Text    string    `json:"question"`
	State   string    `json:"state"`
	Expires time.Time `json:"expires_at"`
}
type OrcaAnswer struct {
	ID   uuid.UUID `json:"question_id"`
	Text string    `json:"answer"`
}

type HandoffRequest struct {
	ID           uuid.UUID `json:"id"`
	Actor        string    `json:"requester"`
	State        string    `json:"state"`
	Decision     string    `json:"decided_by,omitempty"`
	Confirmation string    `json:"confirmed_by,omitempty"`
	Evidence     string    `json:"reconciliation,omitempty"`
}
