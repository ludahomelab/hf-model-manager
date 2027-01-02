package download

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"sync"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

type VerifyConfig struct {
	Enabled   bool
	Days, MiB int
	At        string
}
type verifySettings struct {
	VerifyConfig
	Next time.Time
}
type VerifyStatus struct {
	Settings                     verifySettings
	State, Folder, Problem, Zone string
	Checked, Skipped             int
	Bytes                        int64
}

const missingFile = "Missing"

type Damage struct {
	Path, Kind string
	Actual     hub.File
	Owner      Identity
}
type Report struct {
	ID, Folder, SHA string
	Checked         time.Time
	Bad             []Damage
	Problem         string
}

// Exactly one sequential reader per queue. Only the current folder is
// claimed. No hashing, sleeps or filesystem reads under the queue mutex.
type Verifier struct {
	q            *Queue
	mu           sync.Mutex
	status       VerifyStatus
	changed      chan struct{}
	ctx          context.Context
	cancel, stop context.CancelFunc
	wg           sync.WaitGroup
}

func (q *Queue) startVerifier() error {
	v := &Verifier{q: q, changed: make(chan struct{})}
	v.status.State = "Idle"
	v.status.Settings.VerifyConfig = VerifyConfig{Days: 7, At: "02:00", MiB: 32}
	var raw []byte
	err := q.catalog.db.QueryRow("SELECT config FROM verify_settings").Scan(&raw)
	if err == nil {
		err = json.Unmarshal(raw, &v.status.Settings)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if !validVerify(v.status.Settings.VerifyConfig) {
		return ErrState
	}
	v.ctx, v.stop = context.WithCancel(context.Background())
	q.Verify = v
	v.wg.Go(v.schedule)
	return nil
}

func (v *Verifier) close() {
	v.mu.Lock()
	v.stop()
	v.mu.Unlock()
	v.wg.Wait()
}

func (v *Verifier) signal() {
	close(v.changed)
	v.changed = make(chan struct{})
}

func (v *Verifier) Status() (VerifyStatus, <-chan struct{}) {
	v.mu.Lock()
	defer v.mu.Unlock()
	s := v.status
	s.Zone = time.Local.String()
	return s, v.changed
}

func validVerify(c VerifyConfig) bool {
	clock, err := time.Parse("15:04", c.At)
	return err == nil && clock.Format("15:04") == c.At && c.Days >= 1 && c.Days <= 365 && c.MiB >= 1 && c.MiB <= 128
}

func (v *Verifier) save(c VerifyConfig, after bool) error {
	s := Schedule{Enabled: c.Enabled, Days: c.Days, At: c.At}
	cfg := verifySettings{c, s.next(time.Now(), after)}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	if _, err = v.q.catalog.db.Exec("INSERT OR REPLACE INTO verify_settings VALUES(1,?)", raw); err != nil {
		return err
	}
	v.status.Settings = cfg
	v.signal()
	return nil
}

func (v *Verifier) Configure(c VerifyConfig) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !validVerify(c) || v.ctx.Err() != nil {
		return ErrState
	}
	return v.save(c, false)
}

func (v *Verifier) schedule() {
	grace := time.Now().Add(10 * time.Second)
	for {
		s, changed := v.Status()
		var due <-chan time.Time
		if s.Settings.Enabled && s.State != "Running" && s.State != "Paused" {
			next := s.Settings.Next
			if grace.After(next) {
				next = grace
			}
			due = time.After(time.Until(next))
		}
		select {
		case <-v.ctx.Done():
			return
		case <-changed:
		case <-due:
			v.mu.Lock()
			if v.cancel == nil && v.ctx.Err() == nil && v.status.Settings == s.Settings {
				if err := v.save(s.Settings.VerifyConfig, true); err == nil {
					v.start("")
				} else {
					grace = time.Now().Add(time.Minute)
					v.status.Problem = "Could not save the verification schedule. Check appdata."
					v.signal()
				}
			}
			v.mu.Unlock()
		}
	}
}

func (v *Verifier) Control(action, folder string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ctx.Err() != nil {
		return ErrState
	}
	switch action {
	case "start", "adopt":
		if v.cancel != nil || (action == "adopt") != (folder != "") {
			return ErrState
		}
		v.start(folder)
	case "pause":
		if v.status.State != "Running" {
			return ErrState
		}
		v.status.State = "Paused"
	case "resume":
		if v.status.State != "Paused" {
			return ErrState
		}
		v.status.State = "Running"
	case "cancel":
		if v.cancel == nil {
			return ErrState
		}
		v.cancel()
	default:
		return ErrState
	}
	v.signal()
	return nil
}

func (v *Verifier) start(adopt string) {
	ctx, cancel := context.WithCancel(v.ctx)
	v.cancel = cancel
	v.status = VerifyStatus{Settings: v.status.Settings, State: "Running"}
	v.signal()
	v.wg.Go(func() {
		err := v.scan(ctx, adopt)
		v.mu.Lock()
		defer v.mu.Unlock()
		v.status.Folder = ""
		switch {
		case errors.Is(err, context.Canceled):
			v.status.State = "Canceled"
		case err != nil:
			v.status.State = "Stopped"
			v.status.Problem = "Check the library, appdata and available space. Then try again."
		default:
			v.status.State = "Finished"
		}
		cancel()
		v.cancel = nil
		v.signal()
	})
}

func (v *Verifier) ready(ctx context.Context) error {
	for {
		s, changed := v.Status()
		if s.State != "Paused" {
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

func (v *Verifier) scan(ctx context.Context, adopt string) error {
	if adopt != "" {
		m, err := v.q.skippedManifest(adopt)
		if err != nil {
			return err
		}
		return v.inspect(ctx, *m, true)
	}
	models, err := v.q.catalog.Models()
	if err != nil {
		return err
	}
	for _, m := range models {
		if m.Library != v.q.lib.id {
			continue
		}
		if err := v.inspect(ctx, m, false); err != nil {
			return err
		}
	}
	return nil
}

func (q *Queue) claim(m Manifest) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	key := folded(m.Folder)
	if q.closed || q.planning[key] || q.unique(&entry{Job: Job{Revision: m.Revision}}) != nil {
		return false
	}
	q.planning[key] = true
	q.planners.Add(1)
	return true
}

func (q *Queue) releaseClaim(folder string) {
	q.mu.Lock()
	if !q.interrupted[folded(folder)] {
		delete(q.planning, folded(folder))
	}
	q.mu.Unlock()
	q.planners.Done()
}

func (v *Verifier) inspect(ctx context.Context, m Manifest, adopt bool) error {
	if err := v.ready(ctx); err != nil {
		return err
	}
	q := v.q
	if !q.claim(m) {
		if adopt {
			return ErrState
		}
		v.mu.Lock()
		v.status.Skipped++
		v.mu.Unlock()
		return nil
	}
	defer q.releaseClaim(m.Folder)
	current, err := q.catalog.Installed(m.Folder)
	if err != nil {
		return err
	}
	if adopt && current != nil {
		return ErrConflict
	}
	raw, err := m.encode()
	if err != nil {
		return err
	}
	if !adopt && !matchesManifest(raw, current) {
		return nil
	}
	v.mu.Lock()
	v.status.Folder = m.Folder
	v.signal()
	v.mu.Unlock()
	r := Report{ID: randomID(), Folder: m.Folder, SHA: m.Revision.SHA}
	buf := make([]byte, 256<<10)
	for _, f := range m.Files {
		if err = v.ready(ctx); err != nil {
			return err
		}
		d, err := v.file(ctx, f, buf)
		if errors.Is(err, os.ErrNotExist) {
			d = Damage{Path: f.Path, Kind: missingFile}
		} else if err != nil {
			if ctx.Err() != nil || errors.Is(err, ErrStorage) {
				return err
			}
			r.Problem = "Cannot safely read " + f.Path + ". Check permissions and remove any links, then verify again."
			break
		}
		if d.Kind != "" {
			r.Bad = append(r.Bad, d)
		}
	}
	if err = v.ready(ctx); err != nil {
		return err
	}
	if err = q.lib.check(); err != nil {
		return err
	}
	r.Checked = time.Now()
	if adopt {
		q.catalog.reportEvent(r)
		if r.Problem != "" {
			return ErrConflict
		}
		if _, err = q.skippedManifest(m.Folder); err != nil {
			return err
		}
		if len(r.Bad) > 0 {
			if _, err = q.stageRepair(m, r, true); err != nil {
				return err
			}
		} else if err = q.catalog.write(func(tx *sql.Tx) error { return install(tx, m) }); err != nil {
			return err
		}
	}
	if !adopt || len(r.Bad) == 0 {
		result, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if _, err = q.catalog.db.Exec("INSERT OR REPLACE INTO verification VALUES(?,?)", folded(m.Folder), result); err != nil {
			return err
		}
		if !adopt {
			q.catalog.reportEvent(r)
		}
	}
	v.mu.Lock()
	v.status.Checked++
	v.signal()
	v.mu.Unlock()
	return nil
}

// Budget each chunk separately so pauses or slow disks cannot accumulate a
// burst allowance. Even a collection of small files shares the same limit.
func (v *Verifier) file(ctx context.Context, f Mapping, buf []byte) (Damage, error) {
	var d Damage
	dir, err := v.q.lib.parent(f.Destination, false)
	if err != nil {
		return d, err
	}
	defer dir.Close()
	fd, err := openRegular(dir, path.Base(f.Destination), unix.O_RDONLY)
	if err != nil {
		return d, err
	}
	defer fd.Close()
	id, err := identity(fd)
	if err != nil {
		return d, err
	}
	before, err := statFD(int(fd.Fd()))
	if err != nil {
		return d, err
	}
	actual := f.File
	actual.Size = int64(before.Size)
	h := newDigest(Item{File: actual})
	nextCheck := time.Now().Add(time.Second)
	for remain := actual.Size; remain > 0; {
		if err = v.ready(ctx); err != nil {
			return d, err
		}
		start := time.Now()
		if !start.Before(nextCheck) {
			if err = v.q.lib.check(); err != nil {
				return d, err
			}
			nextCheck = start.Add(time.Second)
		}
		n, err := io.ReadFull(fd, buf[:min(int64(len(buf)), remain)])
		if err != nil {
			return d, err
		}
		h.Write(buf[:n])
		remain -= int64(n)
		v.mu.Lock()
		v.status.Bytes += int64(n)
		rate := v.status.Settings.MiB
		v.signal()
		v.mu.Unlock()
		delay := time.Second*time.Duration(n)/time.Duration(rate<<20) - time.Since(start)
		if delay > 0 {
			select {
			case <-ctx.Done():
				return d, ctx.Err()
			case <-time.After(delay):
			}
		}
	}
	after, err := statFD(int(fd.Fd()))
	if err != nil || before.Ctime != after.Ctime {
		return d, ErrConflict
	}
	check, err := owned(dir, path.Base(f.Destination), id, unix.O_PATH)
	if err != nil {
		return d, ErrConflict
	}
	check.Close()
	actual.Hash = hex.EncodeToString(h.Sum(nil))
	if actual != f.File {
		d = Damage{Path: f.Path, Actual: actual, Owner: id, Kind: "Mismatched"}
		if actual.Size != f.Size {
			d.Kind = "Size changed"
		}
	}
	return d, nil
}

func (q *Queue) Reports() ([]Report, []SkippedModel, error) {
	var reports []Report
	var skipped []SkippedModel
	rows, err := q.catalog.db.Query("SELECT result FROM verification JOIN models USING(folder_key) WHERE json_extract(CAST(manifest AS TEXT),'$.Library')=? ORDER BY folder", q.lib.id)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var r Report
		if err = rows.Scan(&raw); err != nil {
			return nil, nil, err
		}
		if err = json.Unmarshal(raw, &r); err != nil {
			return nil, nil, err
		}
		reports = append(reports, r)
	}
	if err = rows.Err(); err != nil {
		return nil, nil, err
	}
	rows, err = q.catalog.db.Query("SELECT folder,reason,manifest IS NOT NULL FROM skipped WHERE library=? ORDER BY folder", q.lib.id)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s SkippedModel
		if err = rows.Scan(&s.Folder, &s.Reason, &s.Repairable); err != nil {
			return nil, nil, err
		}
		skipped = append(skipped, s)
	}
	return reports, skipped, rows.Err()
}
