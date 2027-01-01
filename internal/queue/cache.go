// SPDX-License-Identifier: Apache-2.0

package queue

import (
	"github.com/openpreflight/openpreflight/internal/logs"
	"github.com/openpreflight/openpreflight/internal/store"
)

// openCache returns the directory a job may keep downloads in, or "" when the
// repository has no cache. A fork gets none, not even to read: what it writes
// would run in the next trusted job.
//
// A cache only saves time, so a job whose cache cannot be opened runs without.
func (r *Runner) openCache(job store.Job, binding store.RepoBinding, w *logs.Writer) string {
	if !binding.Cache {
		return ""
	}
	if job.IsFork {
		w.Printf("cache: not used for a fork pull request\n")
		return ""
	}
	dir, err := r.caches.Acquire(binding.ID)
	if err != nil {
		r.log.Error("open cache", "job", job.ID, "error", err)
		w.Printf("cache: not available: %v\n", err)
		return ""
	}
	w.Printf("cache: on (CI_CACHE_DIR)\n")
	return dir
}

func (r *Runner) closeCache(binding store.RepoBinding, settings store.Settings, w *logs.Writer) {
	full, err := r.caches.Release(binding.ID, int64(settings.RepoCacheMB)<<20)
	if err != nil {
		r.log.Error("close cache", "binding", binding.ID, "error", err)
	}
	if full > 0 {
		w.Printf("\ncache: cleared, because %d MiB is over the limit of %d MiB (repo_cache_mb)\n", full>>20, settings.RepoCacheMB)
	}
}

// sweepCaches removes the caches of repositories that are gone or no longer
// have one.
func (r *Runner) sweepCaches() {
	bindings, err := r.store.ListBindings()
	if err != nil {
		r.log.Error("sweep caches", "error", err)
		return
	}
	keep := map[int64]bool{}
	for _, b := range bindings {
		keep[b.ID] = b.Cache
	}
	if err := r.caches.Sweep(keep); err != nil {
		r.log.Error("sweep caches", "error", err)
	}
}
