// SPDX-License-Identifier: Apache-2.0

package queue

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openpreflight/openpreflight/internal/store"
	"github.com/openpreflight/openpreflight/internal/testsupport"
)

// busyHarness has one job slot, held by a job that runs until release is called.
func busyHarness(t *testing.T) (h *harness, release func()) {
	t.Helper()
	h = newHarness(t)
	gate := filepath.Join(t.TempDir(), "gate")
	h.enqueue(t, "acme/blocker", "while [ ! -f "+gate+" ]; do sleep 0.05; done")

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { h.runner.Start(ctx); close(stopped) }()
	t.Cleanup(func() { cancel(); <-stopped })
	waitFor(t, "the blocker to start", func() bool { return len(h.github.CreatedCheckRuns()) == 1 })
	return h, func() {
		if err := os.WriteFile(gate, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// enqueue adds a job for a new repository whose only step is cmd.
func (h *harness) enqueue(t *testing.T, repo, cmd string) store.Job {
	t.Helper()
	sha := testsupport.NewRepo(t, h.repos, repo, map[string]string{".ci.yml": "test: " + cmd + "\n"})
	b := h.binding(t, store.BindingInput{Repo: repo, Enabled: true})
	job, err := h.store.EnqueueJob(store.JobInput{
		BindingID: b.ID, GitHubAppID: h.app.ID, Repo: repo, SHA: sha, InstallationID: 101,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.runner.Notify()
	return job
}

func (h *harness) job(t *testing.T, id string) store.Job {
	t.Helper()
	job, err := h.store.Job(id)
	if err != nil {
		t.Fatal(err)
	}
	return job
}

// history is every state GitHub was told for a repository's Check Runs, as
// "id status" or "id conclusion", in order.
func (h *harness) history(repo string) []string {
	var out []string
	for i, c := range h.github.CreatedCheckRuns() {
		if c.Repo == repo {
			out = append(out, fmt.Sprintf("%d %v", 555+i, c.Body["status"]))
		}
	}
	for _, c := range h.github.CompletedCheckRuns() {
		if c.Repo != repo {
			continue
		}
		state := c.Body["status"]
		if state == "completed" {
			state = c.Body["conclusion"]
		}
		out = append(out, fmt.Sprintf("%s %v", c.ID, state))
	}
	return out
}

func wantHistory(t *testing.T, h *harness, repo string, want ...string) {
	t.Helper()
	if got := h.history(repo); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%s: GitHub was told %q, want %q", repo, got, want)
	}
}

func TestWaitingJobShowsAQueuedCheckAndReusesIt(t *testing.T) {
	h, release := busyHarness(t)
	job := h.enqueue(t, "acme/api", "echo testing")
	waitFor(t, "the queued check", func() bool { return h.job(t, job.ID).CheckRunID != 0 })

	wantHistory(t, h, "acme/api", "556 queued")
	// A job that starts at once goes straight to in_progress.
	wantHistory(t, h, "acme/blocker", "555 in_progress")
	body := h.github.CreatedCheckRuns()[1].Body
	if body["name"] != "openpreflight" || body["details_url"] != "https://ci.example.com/runs/"+job.ID {
		t.Fatalf("queued check: %+v", body)
	}
	if _, ok := body["started_at"]; ok {
		t.Fatalf("a queued check has not started: %+v", body)
	}

	release()
	waitFor(t, "the job to finish", func() bool { return h.job(t, job.ID).Status == store.JobSuccess && h.runner.Active() == 0 })
	wantHistory(t, h, "acme/api", "556 queued", "556 in_progress", "556 success")
}

func TestCancellingAWaitingJobCompletesItsCheck(t *testing.T) {
	h, _ := busyHarness(t)
	job := h.enqueue(t, "acme/api", "echo testing")
	waitFor(t, "the queued check", func() bool { return h.job(t, job.ID).CheckRunID != 0 })

	if !h.runner.CancelJob(job.ID) {
		t.Fatal("a waiting job can be cancelled")
	}
	waitFor(t, "the check to complete", func() bool { return len(h.history("acme/api")) == 2 })
	wantHistory(t, h, "acme/api", "556 queued", "556 cancelled")
}

// The cancel lands while GitHub is still answering the create, so the id is not
// known yet. The check must be completed all the same.
func TestCancelDuringTheAnnouncementCompletesTheCheck(t *testing.T) {
	h, _ := busyHarness(t)
	answer := h.github.HoldNextCreate("acme/api")
	job := h.enqueue(t, "acme/api", "echo testing")
	waitFor(t, "the create to reach GitHub", func() bool { return len(h.history("acme/api")) == 1 })
	h.runner.CancelJob(job.ID)
	answer()
	waitFor(t, "the check to complete", func() bool { return len(h.history("acme/api")) == 2 })
	wantHistory(t, h, "acme/api", "556 queued", "556 cancelled")
}

// The job starts while GitHub is still answering the create. It must wait for
// that Check Run and use it, not create a second one.
func TestStartDuringTheAnnouncementReusesTheCheck(t *testing.T) {
	h, release := busyHarness(t)
	answer := h.github.HoldNextCreate("acme/api")
	job := h.enqueue(t, "acme/api", "echo testing")
	waitFor(t, "the create to reach GitHub", func() bool { return len(h.history("acme/api")) == 1 })
	release()
	waitFor(t, "the job to start", func() bool { return h.job(t, job.ID).Status == store.JobInProgress })
	// Time for a job that does not wait to go ahead and create its own.
	time.Sleep(300 * time.Millisecond)
	answer()
	waitFor(t, "the job to finish", func() bool { return h.job(t, job.ID).Status == store.JobSuccess && h.runner.Active() == 0 })
	wantHistory(t, h, "acme/api", "556 queued", "556 in_progress", "556 success")
}

func TestFailedAnnouncementDoesNotFailTheJob(t *testing.T) {
	h, release := busyHarness(t)
	h.github.FailNext("create-check")
	job := h.enqueue(t, "acme/api", "echo testing")
	waitFor(t, "the refused create", func() bool { return len(h.history("acme/api")) == 1 })

	release()
	waitFor(t, "the job to finish", func() bool { return h.job(t, job.ID).Status == store.JobSuccess && h.runner.Active() == 0 })
	wantHistory(t, h, "acme/api", "556 queued", "557 in_progress", "557 success")
}
