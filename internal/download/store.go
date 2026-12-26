package download

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

type State string

const (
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
	File        hub.File
	Destination string
	Owner       Identity
	Offset      int64
	Published   bool
}

type Job struct {
	ID, Library    string
	Revision       hub.Revision
	Items          []Item
	State          State
	Problem        string
	Attempts       int // Consecutive retries since the last durable progress.
	RetryAt        time.Time
	RetryUntil     time.Time // Last allowed retry time, retained across process restarts.
	RateLimitUntil time.Time // Only a 429 should delay unrelated jobs.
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
}

// FileStore is a temporary backend for a private checkpoint directory under
// /data. Open it once, and Close it only after the queue has shut down.
type FileStore struct {
	dir *os.File
	mu  sync.Mutex
}

func OpenStore(directory string) (*FileStore, error) {
	dir, err := openDir(directory)
	if err != nil {
		return nil, err
	}
	if err = unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		dir.Close()
		return nil, err
	}
	return &FileStore{dir: dir}, nil
}

func (s *FileStore) Close() error { return s.dir.Close() }

func (s *FileStore) Save(j Job) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !validID(j.ID) {
		return errors.New("bad checkpoint ID")
	}
	temp := "." + randomID() + ".tmp"
	f, err := openChild(s.dir, temp, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	fd := int(s.dir.Fd())
	defer unix.Unlinkat(fd, temp, 0)
	if err = json.NewEncoder(f).Encode(j); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = unix.Renameat(fd, temp, fd, j.ID+".json"); err != nil {
		return err
	}
	return s.dir.Sync()
}

func (s *FileStore) Load() ([]Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dir, err := openChild(s.dir, ".", unix.O_DIRECTORY|unix.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	var jobs []Job
	for _, name := range names {
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		f, err := openChild(s.dir, name, unix.O_RDONLY, 0)
		if err != nil {
			return nil, err
		}
		var j Job
		err = json.NewDecoder(f).Decode(&j)
		f.Close()
		if err != nil || !validID(j.ID) || j.ID+".json" != name {
			return nil, fmt.Errorf("invalid checkpoint %s", name)
		}
		jobs = append(jobs, j)
	}
	return jobs, nil
}
