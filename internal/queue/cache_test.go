// SPDX-License-Identifier: Apache-2.0

package queue

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/openpreflight/openpreflight/internal/logs"
	"github.com/openpreflight/openpreflight/internal/store"
	"github.com/openpreflight/openpreflight/internal/testsupport"
)

func TestRunnerKeepsTheCacheBetweenJobs(t *testing.T) {
	h := newHarness(t)
	// The step says what it found, then leaves something for the next job.
	sha := testsupport.NewRepo(t, h.repos, "acme/api", map[string]string{
		".ci.yml": `test: cat "$CI_CACHE_DIR/seen" 2>/dev/null || echo cold; echo warm > "$CI_CACHE_DIR/seen"; echo "npm=$npm_config_cache"` + "\n",
	})
	in := store.BindingInput{Repo: "acme/api", Enabled: true, Cache: true}
	b := h.binding(t, in)
	// One runner for all the jobs, as in the server. runOne starts a new one each
	// time, and a runner is not made to be started twice.
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { h.runner.Start(ctx); close(stopped) }()
	t.Cleanup(func() { stop(); <-stopped })
	run := func() string {
		t.Helper()
		job, err := h.store.EnqueueJob(store.JobInput{BindingID: b.ID, GitHubAppID: h.app.ID, Repo: "acme/api", SHA: sha, InstallationID: 101})
		if err != nil {
			t.Fatal(err)
		}
		h.runner.Notify()
		// Active too: the cache is released after the job's row is final.
		for deadline := time.Now().Add(60 * time.Second); job.InFlight() || h.runner.Active() > 0; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the job never finished")
			}
			if job, err = h.store.Job(job.ID); err != nil {
				t.Fatal(err)
			}
		}
		if job.Status != store.JobSuccess {
			t.Fatalf("job ended %q %q", job.Status, job.Error)
		}
		body, err := logs.Read(h.cfg.LogDir(), job.ID)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}

	if got := run(); !strings.Contains(got, "\ncold\n") || !strings.Contains(got, "/npm\n") {
		t.Fatalf("first job:\n%s", got)
	}
	if got := run(); !strings.Contains(got, "\nwarm\n") {
		t.Fatalf("the second job did not get the first one's cache:\n%s", got)
	}
	if now, err := h.runner.ClearCache(b.ID); !now || err != nil {
		t.Fatalf("clear: %v %v", now, err)
	}
	if got := run(); !strings.Contains(got, "\ncold\n") {
		t.Fatalf("the cache survived a clear:\n%s", got)
	}

	// Turned off, the next sweep removes what is left.
	in.Cache = false
	h.binding(t, in)
	h.runner.sweepCaches()
	in.Cache = true
	h.binding(t, in)
	if got := run(); !strings.Contains(got, "\ncold\n") {
		t.Fatalf("the cache survived being turned off:\n%s", got)
	}
}

// What a fork writes would run in the next trusted job, and what it reads is not
// its to read.
func TestForkGetsNoCache(t *testing.T) {
	h := newHarness(t)
	w, err := logs.Create(h.cfg.LogDir(), "j", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	b := store.RepoBinding{ID: 1, Cache: true}
	if dir := h.runner.openCache(store.Job{ID: "j", IsFork: true}, b, w); dir != "" {
		t.Fatalf("a fork got the cache %q", dir)
	}
	if dir := h.runner.openCache(store.Job{ID: "j"}, b, w); dir == "" {
		t.Fatal("the repository itself got none")
	}
}
