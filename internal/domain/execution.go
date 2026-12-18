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

// Terminal: eksekusi tidak akan berjalan lagi kecuali di-requeue (retry upload).
func (s Status) Terminal() bool { return s.Valid() && s != StatusQueued && s != StatusRunning }

// Transisi valid. partial/failed/interrupted → queued dipakai untuk retry upload (artifact di staging dipakai ulang).
var allowed = map[Status][]Status{
	StatusQueued:      {StatusRunning, StatusCancelled, StatusFailed},
	StatusRunning:     {StatusSucceeded, StatusPartial, StatusFailed, StatusCancelled, StatusInterrupted},
	StatusPartial:     {StatusQueued},
	StatusFailed:      {StatusQueued},
	StatusInterrupted: {StatusQueued},
}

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
