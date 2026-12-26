//go:build hub_live

package download

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
)

// Opt in with go test -tags hub_live -run TestLiveXet -count=1 ./internal/download.
// Only the disposable local mount check and separate appdata mount are simulated.
func TestLiveXet(t *testing.T) {
	h := hub.New("")
	rev, err := h.Resolve(t.Context(), "hf-internal-testing/tiny-random-gpt2", "71034c5d8bde858ff824298bdedc65515b97d2b9")
	if err != nil {
		t.Fatal(err)
	}
	files, err := h.Tree(t.Context(), rev)
	if err != nil {
		t.Fatal(err)
	}
	var f hub.File
	for _, item := range files {
		if item.Path == "model.safetensors" {
			f = item
		}
	}
	if f.Algorithm != "sha256" || f.Size > 1_000_000 {
		t.Fatalf("unexpected live fixture: %+v", f)
	}
	lib := testLibrary(t)
	q, err := newQueue(lib, newStore(t, t.TempDir()), Options{}, newSource(""))
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	id, err := q.Enqueue(hub.Selection{Revision: rev, Files: []hub.File{f}})
	if err != nil {
		t.Fatal(err)
	}
	j, err := q.Wait(t.Context(), id)
	if err != nil || j.State != Complete {
		t.Fatal(j, err)
	}
	b, err := os.ReadFile(filepath.Join(lib.dir.Name(), j.Items[0].Destination))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	if int64(len(b)) != f.Size || hex.EncodeToString(sum[:]) != f.Hash {
		t.Fatal("published file differs from LFS tree digest")
	}
	t.Logf("%s %s %d bytes %x, retries %d", rev.Repo, rev.SHA, len(b), sum, j.Attempts)
}
