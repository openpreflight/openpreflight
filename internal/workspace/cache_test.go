// SPDX-License-Identifier: Apache-2.0

package workspace

import (
	"os"
	"path/filepath"
	"testing"
)

func cacheWith(t *testing.T, c *Caches, id int64, size int) string {
	t.Helper()
	dir, err := c.Acquire(id)
	if err != nil {
		t.Fatal(err)
	}
	// Read-only directories, the way Go writes its module cache.
	mod := filepath.Join(dir, "go-mod", "m@v1")
	if err := os.MkdirAll(mod, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "f"), make([]byte, size), 0o400); err != nil {
		t.Fatal(err)
	}
	os.Chmod(mod, 0o500)
	t.Cleanup(func() { removeAll(dir) }) // t.TempDir cannot delete read-only directories
	return dir
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

func TestCacheOutlivesItsJobUntilItIsTooLarge(t *testing.T) {
	c := NewCaches(t.TempDir())
	dir := cacheWith(t, c, 1, 1000)
	if full, err := c.Release(1, 2000); full != 0 || err != nil || !exists(dir) {
		t.Fatalf("under the limit: full %d, err %v, kept %v", full, err, exists(dir))
	}
	c.Acquire(1)
	c.Acquire(1)
	if full, err := c.Release(1, 500); full != 0 || err != nil || !exists(dir) {
		t.Fatalf("another job still uses it: full %d, err %v, kept %v", full, err, exists(dir))
	}
	if full, err := c.Release(1, 500); full != 1000 || err != nil || exists(dir) {
		t.Fatalf("over the limit: full %d, err %v, kept %v", full, err, exists(dir))
	}
	if left, _ := os.ReadDir(c.base); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestClearWaitsForTheJob(t *testing.T) {
	c := NewCaches(t.TempDir())
	if now, err := c.Clear(1); !now || err != nil {
		t.Fatalf("no cache yet: %v %v", now, err)
	}
	dir := cacheWith(t, c, 1, 10)
	if now, err := c.Clear(1); now || err != nil || !exists(dir) {
		t.Fatalf("cleared under a running job: %v %v", now, err)
	}
	if _, err := c.Release(1, 0); err != nil || exists(dir) {
		t.Fatalf("after the job: %v, kept %v", err, exists(dir))
	}
	// The request was for that cache and not for every later one.
	dir = cacheWith(t, c, 1, 10)
	if c.Release(1, 0); !exists(dir) {
		t.Fatal("the next cache went too")
	}
}

func TestSweepRemovesWhatNobodyKeeps(t *testing.T) {
	c := NewCaches(t.TempDir())
	if err := c.Sweep(nil); err != nil {
		t.Fatalf("no cache directory yet: %v", err)
	}
	kept, gone, busy := cacheWith(t, c, 1, 10), cacheWith(t, c, 2, 10), cacheWith(t, c, 3, 10)
	c.Release(1, 0)
	c.Release(2, 0)
	crashed := filepath.Join(c.base, "trash-1", "cache")
	os.MkdirAll(crashed, 0o750)
	if err := c.Sweep(map[int64]bool{1: true}); err != nil {
		t.Fatal(err)
	}
	if !exists(kept) || exists(gone) || !exists(busy) || exists(crashed) {
		t.Fatalf("kept %v, gone %v, busy %v, crashed %v", exists(kept), exists(gone), exists(busy), exists(crashed))
	}
	c.Release(3, 0)
	if exists(busy) {
		t.Fatal("the busy cache should go when its job ends")
	}
}
