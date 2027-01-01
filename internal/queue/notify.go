// SPDX-License-Identifier: Apache-2.0

package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/openpreflight/openpreflight/internal/executor"
	"github.com/openpreflight/openpreflight/internal/notify"
	"github.com/openpreflight/openpreflight/internal/store"
)

// notifyFailure tells the configured webhook about a job that failed or timed
// out. A cancelled or skipped job is not a failure: somebody, or a newer push,
// decided that. The job is over, so an error here is only logged.
func (r *Runner) notifyFailure(jobID string) {
	hook, err := r.store.FailureWebhook()
	if err != nil {
		r.log.Error("read the failure webhook", "error", err)
		return
	}
	if hook == "" {
		return
	}
	job, err := r.store.Job(jobID)
	if err != nil {
		r.log.Error("failure webhook: read job", "job", jobID, "error", err)
		return
	}
	if job.Conclusion != "failure" && job.Conclusion != "timed_out" {
		return
	}
	settings, err := r.store.Settings()
	if err != nil {
		r.log.Error("failure webhook: read settings", "error", err)
		return
	}
	// Not the job's context: that one is over, and may be over by a timeout.
	if err := notify.Send(context.Background(), hook, failureMessage(job, r.detailsURL(settings, job.ID))); err != nil {
		r.log.Error("failure webhook", "job", job.ID, "error", err)
	}
}

func failureMessage(job store.Job, url string) notify.Message {
	m := notify.Message{
		Event: notify.EventFailed, Job: job.ID, Repo: job.Repo, Ref: job.Ref, SHA: job.SHA,
		Conclusion: job.Conclusion, Step: failedStep(job.StepsJSON), URL: url,
	}
	what := "failed"
	if job.Conclusion == "timed_out" {
		what = "timed out"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s on %s", job.Repo, what, orDash(job.Ref))
	if job.PullNumber != 0 {
		fmt.Fprintf(&b, ", PR #%d", job.PullNumber)
	}
	fmt.Fprintf(&b, " (%s)", shortSHA(job.SHA))
	if m.Step != "" {
		fmt.Fprintf(&b, ", step %s", m.Step)
	}
	if url != "" {
		b.WriteString("\n" + url)
	}
	m.Text = b.String()
	return m
}

// failedStep is the step that ended the job: a failure stops the ones after it.
func failedStep(stepsJSON string) string {
	var steps []executor.Result
	if json.Unmarshal([]byte(stepsJSON), &steps) != nil {
		return ""
	}
	for _, s := range steps {
		if !s.OK() {
			return s.Name
		}
	}
	return ""
}
