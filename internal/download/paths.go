package download

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

var (
	ErrConflict = errors.New("destination or part identity conflict")
	invalidRef  = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)
	reserved    = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[1-9]|lpt[1-9])($|\.)`)
)

func folded(s string) string { return norm.NFC.String(cases.Fold().String(s)) }

func safePath(name string) bool {
	if !utf8.ValidString(name) || len(name) > 4095 {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		p := strings.ToLower(part)
		if p == "" || len(p) > 255 || strings.HasSuffix(p, ".") || strings.HasSuffix(p, " ") ||
			strings.ContainsAny(p, "<>:\"\\|?*") || strings.IndexFunc(p, func(r rune) bool { return r < 32 }) >= 0 ||
			reserved.MatchString(p) || strings.HasPrefix(p, ".hfmm") || strings.HasPrefix(p, "._") ||
			p == ".ds_store" || p == "thumbs.db" || p == "desktop.ini" {
			return false
		}
	}
	return true
}

func modelDir(r hub.Revision) string {
	if r.Ref == "main" {
		return r.Repo
	}
	slug := strings.Trim(invalidRef.ReplaceAllString(r.Ref, "-"), ".-")
	if slug == "" {
		slug = "ref"
	}
	hash := sha256.Sum256([]byte(r.Ref))
	return fmt.Sprintf("%s--rev-%.48s-%x", r.Repo, slug, hash[:6])
}

func plan(s hub.Selection) ([]Item, error) {
	r := s.Revision
	if strings.HasPrefix(folded(r.Repo), "_import/") || !safePath(r.Repo) || strings.Count(r.Repo, "/") != 1 || r.Ref == "" || !isHash(r.SHA, 40) || len(s.Files) == 0 {
		return nil, errors.New("invalid pinned selection")
	}
	var items []Item
	seen := map[string]string{}
	selected := map[string]bool{}
	var total int64
	for _, f := range s.Files {
		if f.Size < 0 || f.Size > (1<<62)-total || !safePath(f.Path) ||
			!(f.Algorithm == "git-sha1" && isHash(f.Hash, 40) || f.Algorithm == "sha256" && isHash(f.Hash, 64)) {
			return nil, fmt.Errorf("unsafe file or invalid digest: %q", f.Path)
		}
		selected[f.Path] = true
		total += f.Size
		local := f.Path
		if strings.EqualFold(path.Ext(local), ".gguf") {
			local = path.Base(local)
		}
		dest := modelDir(r) + "/" + local
		if !safePath(dest) {
			return nil, ErrConflict
		}
		// Track directory spellings too, including file/directory collisions.
		for p := dest; p != "."; p = path.Dir(p) {
			key := folded(p)
			value := p + "/"
			if p == dest {
				value = p
			}
			if old, ok := seen[key]; ok && (old != value || p == dest) {
				return nil, ErrConflict
			}
			seen[key] = value
		}
		items = append(items, Item{File: f, Destination: dest})
	}
	for _, p := range s.Explicit {
		if !selected[p] {
			return nil, ErrConflict
		}
	}
	return items, nil
}

func isHash(value string, n int) bool {
	_, err := hex.DecodeString(value)
	return len(value) == n && err == nil && value == strings.ToLower(value)
}

func partName(id string, i int) string { return fmt.Sprintf(".hfmm-%s-%d.part", id, i) }

// parent pins the destination directory and syncs every new directory entry.
func (l *Library) parent(dest string, create bool) (*os.File, error) {
	if err := l.check(); err != nil {
		return nil, err
	}
	dir, err := openChild(l.dir, ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	for _, name := range strings.Split(path.Dir(dest), "/") {
		child, err := openChild(dir, name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		if create && errors.Is(err, unix.ENOENT) {
			if err = l.check(); err == nil {
				err = unix.Mkdirat(int(dir.Fd()), name, 0775)
				if err == nil || errors.Is(err, unix.EEXIST) {
					err = dir.Sync()
				}
			}
			if err == nil {
				child, err = openChild(dir, name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
			}
		}
		dir.Close()
		if err != nil {
			return nil, err
		}
		dir = child
	}
	return dir, nil
}

func identity(f *os.File) (Identity, error) {
	st, err := statFD(int(f.Fd()))
	if err != nil {
		return Identity{}, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Mask&unix.STATX_BTIME == 0 {
		return Identity{}, ErrConflict
	}
	return Identity{st.Ino, st.Btime}, nil
}

func owned(dir *os.File, name string, want Identity, flags int) (*os.File, error) {
	// Inspect a path-only descriptor before opening a potentially hostile object.
	check, err := openChild(dir, name, unix.O_PATH, 0)
	if err != nil {
		return nil, err
	}
	defer check.Close()
	if got, err := identity(check); err != nil || got != want {
		return nil, ErrConflict
	}
	f, err := openChild(dir, name, flags, 0)
	if err != nil {
		return nil, err
	}
	if got, err := identity(f); err != nil || got != want {
		f.Close()
		return nil, ErrConflict
	}
	return f, nil
}

func absent(dir *os.File, name string) error {
	var st unix.Stat_t
	err := unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err == nil {
		return ErrConflict
	}
	return err
}
