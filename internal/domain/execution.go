package domain

type Status string

const (
	StatusQueued      Status = "queued"
	StatusRunning     Status = "running"
	StatusSucceeded   Status = "succeeded"
	StatusPartial     Status = "partial"
	StatusFailed      Status = "failed"
	StatusCancelled   Status = "cancelled"
	StatusInterrupted Status = "interrupted"
)

func (s Status) Valid() bool {
	switch s {
	case StatusQueued, StatusRunning, StatusSucceeded, StatusPartial, StatusFailed, StatusCancelled, StatusInterrupted:
		return true
	}
	return false
}

// Terminal means only "not queued and not running" (and a valid status). It does
// NOT mean final: failed, partial and interrupted executions can be re-queued
// (see CanTransition); only succeeded and cancelled are truly dead ends.
func (s Status) Terminal() bool { return s.Valid() && s != StatusQueued && s != StatusRunning }

// Transisi valid. partial/failed/interrupted → queued dipakai untuk retry upload (artifact di staging dipakai ulang).
var allowed = map[Status][]Status{
	StatusQueued:      {StatusRunning, StatusCancelled, StatusFailed},
	StatusRunning:     {StatusSucceeded, StatusPartial, StatusFailed, StatusCancelled, StatusInterrupted},
	StatusPartial:     {StatusQueued},
	StatusFailed:      {StatusQueued},
	StatusInterrupted: {StatusQueued},
}

// CanTransition reports whether from -> to is a legal state change. Self
// transitions and unknown statuses are always rejected.
func CanTransition(from, to Status) bool {
	for _, s := range allowed[from] {
		if s == to {
			return true
		}
	}
	return false
}

type Trigger string

const (
	TriggerManual   Trigger = "manual"
	TriggerSchedule Trigger = "schedule"
	TriggerRetry    Trigger = "retry"
)

func (t Trigger) Valid() bool {
	return t == TriggerManual || t == TriggerSchedule || t == TriggerRetry
}

type DestStatus string

const (
	DestPending   DestStatus = "pending"
	DestUploading DestStatus = "uploading"
	DestSucceeded DestStatus = "succeeded"
	DestFailed    DestStatus = "failed"
	DestSkipped   DestStatus = "skipped"
)

// Valid reports whether d is one of the known destination statuses.
func (d DestStatus) Valid() bool {
	switch d {
	case DestPending, DestUploading, DestSucceeded, DestFailed, DestSkipped:
		return true
	}
	return false
}
