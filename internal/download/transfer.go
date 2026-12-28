package download

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path"
	"slices"
	"time"

	"golang.org/x/sys/unix"
)

func newDigest(it Item) hash.Hash {
	if it.File.Algorithm == "git-sha1" {
		h := sha1.New()
		fmt.Fprintf(h, "blob %d\x00", it.File.Size)
		return h
	}
	return sha256.New()
}

func checkDigest(h hash.Hash, it Item) error {
	if hex.EncodeToString(h.Sum(nil)) != it.File.Hash {
		return ErrDigest
	}
	return nil
}

// checkpoint never advertises bytes before both the data and the directory
// entry are durable. Failed saves leave the previous restart point intact.
func (q *Queue) checkpoint(e *entry, i int, it Item, f, dir *os.File) error {
	if err := q.lib.check(); err != nil {
		return err
	}
	if err := q.syncPart(f, dir); err != nil {
		return err
	}
	if id, err := identity(f); err != nil || id != it.Owner {
		return ErrConflict
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	// Store the retry reset with the advancing offset. Creating a part or
	// rechecking its existing prefix does not count as progress.
	old := e.Items[i]
	candidate := e.Job
	if it.Offset > old.Offset {
		candidate.resetRetries()
	}
	// Items shares the backing slice with e.Job under q.mu.
	candidate.Items[i] = it
	if err := q.store.Save(candidate); err != nil {
		e.Items[i] = old
		return err
	}
	e.Attempts, e.RetryAt = candidate.Attempts, candidate.RetryAt
	e.RetryUntil, e.RateLimitUntil = candidate.RetryUntil, candidate.RateLimitUntil
	return nil
}

func (q *Queue) file(ctx context.Context, e *entry, i int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	it := e.Items[i]
	dir, err := q.lib.parent(it.partPath(), e.Base == nil)
	if err != nil {
		return err
	}
	defer dir.Close()
	replacing := e.Base != nil && slices.ContainsFunc(e.Base.Files, func(old Mapping) bool { return old.Destination == it.Destination })
	if !it.RootPart && !replacing {
		if err = absent(dir, path.Base(it.Destination)); err != nil {
			return err
		}
	}
	name := partName(e.ID, i)
	var f *os.File
	if it.Owner.Inode == 0 {
		if err = q.lib.check(); err != nil {
			return err
		}
		f, err = openChild(dir, name, unix.O_CREAT|unix.O_EXCL|unix.O_RDWR, 0600)
		if err != nil {
			return err
		}
		defer f.Close()
		it.Owner, err = identity(f)
		if err != nil {
			return err
		}
		if err = q.checkpoint(e, i, it, f, dir); err != nil {
			// Preserve only the identity for safe cancellation on failed initial sync.
			q.mu.Lock()
			e.Items[i].Owner = it.Owner
			q.mu.Unlock()
			return err
		}
	} else {
		f, err = owned(dir, name, it.Owner, unix.O_RDWR)
		if err != nil {
			return err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return err
		}
		if st.Size() < it.Offset {
			return fmt.Errorf("%w: durable data missing", ErrConflict)
		}
		if st.Size() > it.Offset {
			if err = q.lib.check(); err != nil {
				return err
			}
			if err = f.Truncate(it.Offset); err != nil {
				return err
			}
		}
	}
	h := newDigest(it)
	buf := make([]byte, 256<<10)
	// Hash the durable prefix from disk, never trust a serialized hash state.
	for left := it.Offset; left > 0; {
		if err = ctx.Err(); err != nil {
			return err
		}
		n, err := io.ReadFull(f, buf[:min(left, int64(len(buf)))])
		if err != nil {
			return err
		}
		h.Write(buf[:n])
		left -= int64(n)
	}
	if it.Offset < it.File.Size {
		if err = q.receive(ctx, e, i, &it, f, dir, h, buf); err != nil {
			return err
		}
	}
	return checkDigest(h, it)
}

func (q *Queue) receive(ctx context.Context, e *entry, i int, it *Item, f, dir *os.File, h hash.Hash, buf []byte) error {
	// Honor resolver-wide throttling across other jobs as well.
	for {
		q.mu.Lock()
		next, until := q.cooldown, e.RetryUntil
		q.mu.Unlock()
		if time.Until(next) <= 0 {
			break
		}
		if err := waitForRetry(ctx, next, until); err != nil {
			return err
		}
	}
	// A stalled body cannot hold a queue slot indefinitely.
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	timer := time.AfterFunc(2*time.Minute, func() { stop(errNetwork) })
	defer timer.Stop()
	body, err := q.source.stream(ctx, e.Revision, it.File, it.Offset)
	if err != nil {
		return err
	}
	defer body.Close()
	checkpoint := it.Offset
	for {
		// Coalesce small TLS records into bounded batches. At the expected
		// end still require EOF, even for a chunked response.
		batch := min(int64(len(buf)), q.interval, max(1, it.File.Size-it.Offset))
		n, readErr := io.ReadAtLeast(body, buf, int(batch))
		timer.Reset(2 * time.Minute)
		if int64(n) > it.File.Size-it.Offset {
			return ErrMetadata
		}
		if n > 0 {
			if err = q.lib.check(); err != nil {
				return err
			}
			written, err := f.Write(buf[:n])
			if err != nil {
				return err
			}
			if written != n {
				return io.ErrShortWrite
			}
			h.Write(buf[:n])
			it.Offset += int64(n)
			q.mu.Lock()
			e.progress[i] = it.Offset
			q.notify()
			q.mu.Unlock()
		}
		if ctx.Err() != nil && readErr == nil {
			readErr = ctx.Err()
		}
		if it.Offset > checkpoint && (it.Offset-checkpoint >= q.interval || readErr != nil) {
			if err = q.checkpoint(e, i, *it, f, dir); err != nil {
				return err
			}
			checkpoint = it.Offset
		}
		if readErr == io.EOF {
			if it.Offset != it.File.Size {
				return io.ErrUnexpectedEOF
			}
			return nil
		}
		if readErr != nil {
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			return errNetwork
		}
	}
}

// A durable Publishing record is the point of no cancellation. Recovery
// accepts a final name only if it still identifies our exact original inode.
func (q *Queue) publish(e *entry) error {
	for _, it := range e.Items {
		if it.Reused {
			if err := q.lib.verifyFile(it, !it.RetainedOnly); err != nil {
				return err
			}
		}
	}
	for i, it := range e.Items {
		if it.Reused {
			continue
		}
		if err := q.promote(e.ID, i, it); err != nil {
			return err
		}
		q.mu.Lock()
		e.Items[i].Published = true
		err := q.store.Save(e.Job)
		q.mu.Unlock()
		if err != nil {
			return err
		}
	}
	return q.publishManifest(e.Job)
}

func (q *Queue) promote(id string, i int, it Item) error {
	if it.Offset != it.File.Size {
		return ErrConflict
	}
	dir, err := q.lib.parent(it.Destination, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	part, final := partName(id, i), path.Base(it.Destination)
	f, err := owned(dir, part, it.Owner, unix.O_RDONLY)
	renamed := errors.Is(err, os.ErrNotExist)
	if renamed {
		f, err = owned(dir, final, it.Owner, unix.O_RDONLY)
	}
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() != it.File.Size {
		return ErrConflict
	}
	// Verify the staged bytes, including after a crash between rename and Save.
	h := newDigest(it)
	if _, err = io.Copy(h, f); err != nil {
		return err
	}
	if err = checkDigest(h, it); err != nil {
		return err
	}
	if err = q.lib.check(); err != nil {
		return err
	}
	if !renamed {
		if it.Published {
			return ErrConflict
		}
		if err = f.Chmod(q.publishMode); err != nil {
			return err
		}
		if err = f.Sync(); err != nil {
			return err
		}
		current, err := owned(dir, part, it.Owner, unix.O_PATH)
		if err != nil {
			return err
		}
		current.Close()
		if err = q.lib.check(); err != nil {
			return err
		}
		fd := int(dir.Fd())
		if err = q.rename(fd, part, fd, final, unix.RENAME_NOREPLACE); err != nil {
			return err
		}
	}
	if err = dir.Sync(); err != nil {
		return err
	}
	return q.lib.check()
}
