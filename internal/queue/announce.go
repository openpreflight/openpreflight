// SPDX-License-Identifier: Apache-2.0

package queue

import (
	"context"

	"github.com/openpreflight/openpreflight/internal/githubapp"
	"github.com/openpreflight/openpreflight/internal/store"
)

// checkLoop keeps GitHub in step with jobs that are not running: a job waiting
// for a slot gets a `queued` Check Run, and one that is cancelled before it
// starts gets that Check Run completed. The webhook handler cannot do either,
// because it must answer without calling GitHub.
//
// It is one goroutine on purpose. Calls go out one at a time, and a job is never
// announced and closed at once.
func (r *Runner) checkLoop(ctx context.Context) {
	defer r.wg.Done()
	tried := map[string]bool{}
	for {
		select {
		case <-ctx.Done():
			r.closeChecks(ctx)
			return
		case <-r.checks:
		}
		r.closeChecks(ctx)
		tried = r.announceQueued(ctx, tried)
	}
}

// wakeChecks tells checkLoop to look again.
func (r *Runner) wakeChecks() {
	select {
	case r.checks <- struct{}{}:
	default:
	}
}

// announceQueued opens a Check Run for each waiting job that has none. Each job
// gets one try: if GitHub refuses, runJob creates the Check Run when the job
// starts. It returns the jobs tried so far that are still waiting.
func (r *Runner) announceQueued(ctx context.Context, tried map[string]bool) map[string]bool {
	jobs, err := r.store.ListUnannounced()
	if err != nil {
		r.log.Error("list waiting jobs", "error", err)
		return tried
	}
	still := make(map[string]bool, len(jobs))
	for _, job := range jobs {
		if ctx.Err() != nil {
			return still
		}
		still[job.ID] = true
		if tried[job.ID] {
			continue
		}
		// A cancelled run must not wait behind a long queue of announcements.
		r.closeChecks(ctx)
		if err := r.announce(ctx, job.ID); err != nil {
			r.log.Warn("could not create a queued check run; the job will create one when it starts",
				"job", job.ID, "repo", job.Repo, "error", err)
		}
	}
	return still
}

// announce creates the `queued` Check Run for one job.
//
// announceMu is held from the status check until the id is stored. runJob takes
// it before it reads the id, so a job that starts in between waits for this
// Check Run and reuses it instead of creating a second one.
func (r *Runner) announce(ctx context.Context, jobID string) error {
	r.announceMu.Lock()
	defer r.announceMu.Unlock()
	job, err := r.store.Job(jobID)
	if err != nil {
		return err
	}
	if job.Status != store.JobQueued || job.CheckRunID != 0 {
		return nil
	}
	settings, err := r.store.Settings()
	if err != nil {
		return err
	}
	app, err := r.store.GitHubApp(job.GitHubAppID)
	if err != nil {
		return err
	}
	client, err := r.clients.For(r.store, app)
	if err != nil {
		return err
	}
	name := checkName(job, app, settings)
	callCtx, cancel := checkContext(ctx)
	defer cancel()
	run, err := client.CreateCheckRun(callCtx, job.InstallationID, githubapp.CreateCheckRunInput{
		Repo:       job.Repo,
		Name:       name,
		HeadSHA:    job.SHA,
		DetailsURL: r.detailsURL(settings, job.ID),
		Status:     "queued",
		Output:     &githubapp.CheckOutput{Title: "Queued", Summary: "Waiting for other jobs on this server to finish."},
	})
	if err != nil {
		return err
	}
	if err := r.store.SetJobCheckName(job.ID, name); err != nil {
		r.log.Error("record check name", "job", job.ID, "error", err)
	}
	return r.store.SetJobCheckRun(job.ID, run.ID)
}

// closeCheck asks checkLoop to complete the Check Run of a job that ended
// without running. It does not wait: callers include the webhook handler.
func (r *Runner) closeCheck(jobID string) {
	r.closingMu.Lock()
	r.closing = append(r.closing, jobID)
	r.closingMu.Unlock()
	r.wakeChecks()
}

func (r *Runner) closeChecks(ctx context.Context) {
	r.closingMu.Lock()
	ids := r.closing
	r.closing = nil
	r.closingMu.Unlock()
	for _, id := range ids {
		if err := r.completeUnrun(ctx, id); err != nil {
			r.log.Error("complete the check run of a job that did not run", "job", id, "error", err)
		}
	}
}

// completeUnrun reports the stored conclusion of a job that never ran. A job
// that was never announced has no Check Run, and there is nothing to do.
func (r *Runner) completeUnrun(ctx context.Context, jobID string) error {
	job, err := r.store.Job(jobID)
	if err != nil {
		return err
	}
	if job.CheckRunID == 0 || job.InFlight() {
		return nil
	}
	settings, err := r.store.Settings()
	if err != nil {
		return err
	}
	app, err := r.store.GitHubApp(job.GitHubAppID)
	if err != nil {
		return err
	}
	client, err := r.clients.For(r.store, app)
	if err != nil {
		return err
	}
	note := job.Error
	if job.Status == store.JobCancelled {
		note = "Cancelled before it ran: a newer run replaced it, or an operator cancelled it."
	}
	detailsURL := r.detailsURL(settings, job.ID)
	callCtx, cancel := checkContext(ctx)
	defer cancel()
	in := githubapp.CompleteCheckRunInput{
		Repo:       job.Repo,
		CheckRunID: job.CheckRunID,
		Conclusion: job.Conclusion,
		DetailsURL: detailsURL,
		Output: &githubapp.CheckOutput{
			Title:   checkTitle(job.Conclusion),
			Summary: summarise(job.Conclusion, nil, note, detailsURL),
		},
	}
	err = client.CompleteCheckRun(callCtx, job.InstallationID, in)
	if err != nil && githubapp.Retryable(err) {
		r.completeLater(client, job, in)
	}
	return err
}

// checkName is the name GitHub shows: binding, then App, then settings. A job
// that was announced keeps the name it was announced with.
func checkName(job store.Job, app store.GitHubApp, settings store.Settings) string {
	return firstNonEmpty(job.CheckName, app.CheckName, settings.DefaultCheckName, "openpreflight")
}

// checkContext is for one Check Run call. It outlives ctx, which is done when a
// job timed out, was cancelled or the server is shutting down: a call abandoned
// then leaves a check that never completes, or one whose id we never learned.
func checkContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), checkTimeout)
}
