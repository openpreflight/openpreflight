// SPDX-License-Identifier: Apache-2.0

package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"sync"
)

// Caches holds one directory per repository that outlives its jobs, for what
// package managers download. Jobs of one repository can use it at the same time:
// every tool it is set up for allows that. Removing it is what has to wait.
//
// It is next to the job workspaces, so a Docker job can mount it the same way
// and it lands on the volume that is already documented as disposable.
type Caches struct {
	base string

	mu   sync.Mutex
	jobs map[int64]int  // jobs using a cache now
	drop map[int64]bool // asked to go while a job used it
}

// NewCaches keeps the caches under base, the directory of the job workspaces. A
// job's own directory is named by a UUID, so ".cache" cannot collide.
func NewCaches(base string) *Caches {
	return &Caches{base: filepath.Join(base, ".cache"), jobs: map[int64]int{}, drop: map[int64]bool{}}
}

func (c *Caches) dir(id int64) string { return filepath.Join(c.base, strconv.FormatInt(id, 10)) }

// Acquire returns the cache directory of a binding, made if it is not there. The
// caller must call Release when its job is over.
func (c *Caches) Acquire(id int64) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := os.MkdirAll(c.dir(id), 0o750); err != nil {
		return "", fmt.Errorf("workspace: cache: %w", err)
	}
	c.jobs[id]++
	return c.dir(id), nil
}

// Release ends one job's use. The last job out empties a cache that is over
// limit bytes, and full is then its size. Emptying all of it is crude, but the
// alternative is to know which files of every package manager belong together.
// A limit of 0 or less is no limit.
func (c *Caches) Release(id, limit int64) (full int64, err error) {
	if limit > 0 {
		// Measured before the lock: this can walk a hundred thousand files.
		used, err := treeSize(c.dir(id))
		if err == nil && used > limit {
			full = used
		}
	}
	c.mu.Lock()
	c.jobs[id]--
	if c.jobs[id] > 0 {
		c.mu.Unlock()
		return 0, nil
	}
	delete(c.jobs, id)
	if full == 0 && !c.drop[id] {
		c.mu.Unlock()
		return 0, nil
	}
	return full, c.removeAndUnlock(id)
}

// Clear removes a binding's cache. While a job uses it, it goes when that job
// ends, and now is false.
func (c *Caches) Clear(id int64) (now bool, err error) {
	c.mu.Lock()
	if c.jobs[id] > 0 {
		c.drop[id] = true
		c.mu.Unlock()
		return false, nil
	}
	return true, c.removeAndUnlock(id)
}

// removeAndUnlock renames the directory away under the lock and deletes it after,
// so a job that starts meanwhile gets a new, empty one without a wait.
func (c *Caches) removeAndUnlock(id int64) error {
	delete(c.drop, id)
	trash, err := os.MkdirTemp(c.base, "trash-")
	if err == nil {
		err = os.Rename(c.dir(id), filepath.Join(trash, "cache"))
	}
	c.mu.Unlock()
	if trash != "" {
		if rmErr := removeAll(trash); err == nil {
			err = rmErr
		}
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("workspace: clear cache: %w", err)
	}
	return nil
}

// Sweep removes every cache whose binding is not in keep: the repository was
// removed, or its cache was turned off. It also finishes a removal that a crash
// cut short.
func (c *Caches) Sweep(keep map[int64]bool) error {
	entries, err := os.ReadDir(c.base)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("workspace: sweep caches: %w", err)
	}
	var errs []error
	for _, e := range entries {
		id, err := strconv.ParseInt(e.Name(), 10, 64)
		switch {
		case err != nil:
			errs = append(errs, removeAll(filepath.Join(c.base, e.Name())))
		case !keep[id]:
			_, err := c.Clear(id)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
