package download

import (
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

type State string

const (
	Staged         State = "staged"
	Swapping       State = "swapping"
	Cleaning       State = "cleaning"
	Queued         State = "queued"
	Transferring   State = "transferring"
	Paused         State = "paused"
	WaitingStorage State = "waiting_storage"
	WaitingSpace   State = "waiting_space"
	WaitingRetry   State = "waiting_retry"
	Failed         State = "failed"
	Publishing     State = "publishing"
	Recovery       State = "recovery_required"
	Canceling      State = "canceling"
	Canceled       State = "canceled"
	Complete       State = "complete"
)

// Identity is assigned only after exclusive creation. Birth time survives
// renames and writes, but changes on inode reuse.
type Identity struct {
	Inode uint64
	Birth unix.StatxTimestamp
}

type Item struct {
	File         hub.File
	Destination  string
	Owner        Identity
	Offset       int64
	Published    bool
	Reused       bool // Already installed. Never owned by this job.
	RootPart     bool `json:",omitempty"` // A new subdirectory must stay invisible until swap.
	RetainedOnly bool // Reused but outside this pick. Persist for publication replay.
}

type Job struct {
	Repair              *RepairPlan  `json:",omitempty"`
	Failures            int          `json:",omitempty"`
	Base                *Manifest    `json:",omitempty"`
	Journal             *SwapJournal `json:",omitempty"`
	StagedAt            time.Time    `json:",omitzero"`
	CreatedAt           time.Time
	ID, Library         string
	Revision            hub.Revision
	ChoiceIDs, Explicit []string
	Items               []Item
	State               State
	Problem             string
	ProblemCode         string `json:",omitempty"`
	Attempts            int    // Consecutive retries since the last durable progress.
	RetryAt             time.Time
	RetryUntil          time.Time // Last allowed retry time, retained across process restarts.
	RateLimitUntil      time.Time // Only a 429 should delay unrelated jobs.
}

// resetRetries starts a fresh budget without bypassing an active Hub cooldown.
func (j *Job) resetRetries() {
	j.Attempts = 0
	j.RetryAt = time.Time{}
	j.RetryUntil = time.Time{}
	if !j.RateLimitUntil.After(time.Now()) {
		j.RateLimitUntil = time.Time{}
	}
}

// Store implementations provide single-writer access, durable atomic replacement
// per job and independent snapshots. No tokens or delivery URLs are persisted.
type Store interface {
	Load() ([]Job, error)
	Save(Job) error
	Installed(folder string) (*Manifest, error)
}
