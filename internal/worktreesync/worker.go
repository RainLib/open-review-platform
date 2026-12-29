package worktreesync

import (
	"context"
	"errors"

	"github.com/google/uuid"
)

var ErrAborted = errors.New("developer aborted collaboration")

// DispatchBinding is constructed by the trusted bridge from its own route,
// signed ticket and observed native worker. Never accept it from personal HTTP.
type DispatchBinding struct {
	Attempt, Installation                                        uuid.UUID
	Run, Dispatch, NativeTask, Node, Repository, API, Base, Head string
	Finished                                                     bool
}
type WorkerStatus struct {
	Session      uuid.UUID
	Version      int64
	Participated bool
	Confirmed    string
	LiveReply
}
type WorkerControl interface {
	WorkerExchange(context.Context, DispatchBinding, uuid.UUID, int64, []File) (WorkerStatus, error)
}
