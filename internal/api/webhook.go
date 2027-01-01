// SPDX-License-Identifier: Apache-2.0

package api

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/openpreflight/openpreflight/internal/store"
	"github.com/openpreflight/openpreflight/internal/webhook"
)

// maxWebhookBody caps what we read. GitHub payloads are well under this; the
// limit exists so an unauthenticated endpoint cannot be used to allocate memory.
const maxWebhookBody = 5 << 20

// handleWebhook is the only endpoint GitHub calls. It must answer within 10
// seconds or the delivery is recorded as failed, so it does no git or GitHub
// work: verify, resolve, enqueue, 202.
func (s *Server) handleWebhook(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	app, err := s.store.GitHubAppBySlug(slug)
	if err != nil {
		// Do not distinguish "no such App" from "bad signature" to an
		// unauthenticated caller.
		s.log.Warn("webhook for unknown app slug", "slug", slug)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	secret, err := s.store.DecryptWebhookSecret(app)
	if err != nil {
		s.log.Error("decrypt webhook secret", "app", app.Slug, "error", err)
		http.Error(w, "server misconfigured", http.StatusInternalServerError)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookBody))
	if err != nil {
		http.Error(w, "could not read body", http.StatusBadRequest)
		return
	}
	// The signature covers the exact bytes GitHub sent, so verification happens
	// before any parsing.
	if err := webhook.VerifySignature(secret, body, r.Header.Get("X-Hub-Signature-256")); err != nil {
		s.log.Warn("webhook signature rejected", "app", app.Slug)
		s.rejected.add(app)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	eventName := r.Header.Get("X-GitHub-Event")
	deliveryID := r.Header.Get("X-GitHub-Delivery")

	// From here the delivery is GitHub's, so every answer goes in the log an
	// operator can read. Without it, "I pushed and nothing happened" has no
	// answer outside GitHub's own App settings.
	s.rejected.accepted(app.ID)
	entry := store.Delivery{ID: deliveryID, GitHubAppID: app.ID, Event: eventName}
	record := func(outcome, reason, jobID string) {
		entry.Outcome, entry.Reason, entry.JobID = outcome, reason, jobID
		if err := s.store.RecordDelivery(entry); err != nil {
			s.log.Error("webhook: record delivery", "delivery", deliveryID, "error", err)
		}
	}
	ignore := func(reason string) {
		record(store.DeliveryIgnored, reason, "")
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "ignored", "reason": reason})
	}
	duplicate := func(jobID string) {
		record(store.DeliveryDuplicate, "", jobID)
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "already queued", "job": jobID})
	}
	serverError := func() {
		record(store.DeliveryError, "", "")
		http.Error(w, "server error", http.StatusInternalServerError)
	}

	if eventName == "ping" {
		record(store.DeliveryPing, "", "")
		writeJSON(w, http.StatusOK, map[string]string{"status": "pong", "app": app.Slug})
		return
	}

	ev, skip, err := webhook.Parse(eventName, body)
	entry.Repo = ev.Repo
	if ev.Action != "" {
		entry.Event += "." + ev.Action
	}
	if err != nil {
		// A malformed payload is not something a retry fixes; 202 keeps GitHub
		// from marking the App's deliveries as failing.
		s.log.Warn("webhook payload rejected", "app", app.Slug, "event", eventName, "error", err)
		ignore(err.Error())
		return
	}
	if skip != "" {
		ignore(string(skip))
		return
	}

	// A rerequest on another App's check is not ours to answer.
	if ev.Name == webhook.EventCheckRun && ev.CheckRunAppID != app.AppID {
		ignore("the re-requested check run belongs to a different GitHub App")
		return
	}

	settings, err := s.store.Settings()
	if err != nil {
		s.log.Error("webhook: read settings", "error", err)
		serverError()
		return
	}

	binding, err := s.store.EnabledBinding(app.ID, ev.Repo)
	if errors.Is(err, store.ErrNotFound) {
		// The bindings table *is* the allow-list: an unknown or disabled repo
		// produces no job, however valid the signature was.
		ignore("no enabled binding for " + ev.Repo)
		return
	}
	if err != nil {
		s.log.Error("webhook: binding lookup", "repo", ev.Repo, "error", err)
		serverError()
		return
	}
	if !binding.BranchAllowed(ev.Branch) {
		ignore("branch " + ev.Branch + " is not in this binding's branch list")
		return
	}

	// Fork PRs run untrusted code, so policy may refuse them. That decision is
	// recorded on the job rather than answered with a bare 202: the runner then
	// opens and *completes* a `skipped` Check Run, so a required check resolves
	// instead of leaving the pull request waiting for a check that will never
	// arrive.
	//
	// This sits after the binding and branch checks on purpose. Enqueuing needs
	// binding.ID, the check name and the installation id, and the bindings table
	// stays the allow-list: an unknown or disabled repo still produces nothing.
	skipReason := ""
	if ev.IsFork {
		skipReason = s.forkSkipReason(settings)
		if skipReason != "" {
			s.log.Info("webhook: fork will be skipped with a check",
				"repo", ev.Repo, "sha", ev.SHA, "reason", skipReason)
		}
	}

	// Dedup only while a job for this delivery is still in flight. GitHub's
	// Redeliver button reuses the delivery id, so dedup-forever would break the
	// main debugging tool (AUDIT.md).
	if existing, err := s.store.InFlightJobForDelivery(deliveryID); err == nil {
		duplicate(existing.ID)
		return
	} else if !errors.Is(err, store.ErrNotFound) {
		s.log.Error("webhook: delivery lookup", "error", err)
	}

	// One live run per commit. GitHub owns at most one check suite per (App,
	// commit), and we publish one Check Run per job, so two concurrent jobs for
	// one SHA would put two runs with the same name on the same commit — the PR
	// then shows a duplicate check and branch protection reads whichever
	// finished last (ADR 005).
	//
	// ev.Action decides what a second delivery means, a distinction the handler
	// could not make before: "requested" is GitHub asking again, "rerequested"
	// is a human pressing Re-run.
	if existing, err := s.store.InFlightJobForSuite(app.ID, ev.Repo, ev.SHA); err == nil {
		if ev.Action == "requested" {
			s.log.Info("webhook: suite already running for this commit",
				"job", existing.ID, "repo", ev.Repo, "sha", ev.SHA)
			duplicate(existing.ID)
			return
		}
		// A rerequest supersedes the run in flight. The cancelled job patches
		// its own Check Run to cancelled, so the commit ends up with one
		// cancelled run and one fresh run — never two live ones.
		if s.runner.CancelJob(existing.ID) {
			s.log.Info("cancelled the in-flight run for a rerequest",
				"job", existing.ID, "repo", ev.Repo, "sha", ev.SHA)
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		s.log.Error("webhook: suite lookup", "repo", ev.Repo, "sha", ev.SHA, "error", err)
	}

	// A newer commit on the same ref makes the older run pointless.
	s.cancelSuperseded(ev.Repo, ev.Branch, ev.SHA, ev.IsFork, ev.PullNumber)

	job, err := s.store.EnqueueJob(store.JobInput{
		BindingID:      binding.ID,
		GitHubAppID:    app.ID,
		Repo:           ev.Repo,
		SHA:            ev.SHA,
		BaseSHA:        ev.BaseSHA,
		Ref:            ev.Branch,
		Event:          ev.Name + "." + ev.Action,
		DeliveryID:     deliveryID,
		InstallationID: ev.InstallationID,
		CheckSuiteID:   ev.CheckSuiteID,
		CheckName:      binding.CheckName,
		ShareableLogs:  binding.ShareableLogs,
		IsFork:         ev.IsFork,
		PullNumber:     ev.PullNumber,
		SkipReason:     skipReason,
	})
	if err != nil {
		s.log.Error("webhook: enqueue", "repo", ev.Repo, "error", err)
		serverError()
		return
	}
	s.runner.Notify()
	record(store.DeliveryQueued, skipReason, job.ID)
	if skipReason != "" {
		s.log.Info("job queued to report a skip", "job", job.ID, "repo", job.Repo,
			"sha", job.SHA, "reason", skipReason)
		writeJSON(w, http.StatusAccepted, map[string]string{
			"status": "queued", "job": job.ID, "will_skip": skipReason,
		})
		return
	}
	s.log.Info("job queued", "job", job.ID, "repo", job.Repo, "sha", job.SHA, "event", job.Event)
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "queued", "job": job.ID})
}

// forkSkipReason is why a fork job may not run under the current settings, or ""
// if it may. Every path that enqueues a fork job has to ask.
func (s *Server) forkSkipReason(settings store.Settings) string {
	switch {
	case settings.SkipForkPRs:
		return store.SkipReasonForkDisabled
	case !s.dockerAvailable():
		return store.SkipReasonForkNoDocker
	case strings.TrimSpace(settings.DefaultRuntime) == "":
		return store.SkipReasonForkNoRuntime
	}
	return ""
}

// cancelSuperseded cancels in-flight jobs for the same repo and ref on a
// different commit. Same-SHA jobs are left alone because the caller has already
// dealt with them: the one-live-run-per-commit guard above either answered
// "already queued" or cancelled the run in flight.
//
// A branch name says nothing across repositories: a fork's `main` is not ours,
// nor another fork's. A fork job only supersedes jobs of its own pull request.
func (s *Server) cancelSuperseded(repo, ref, sha string, fork bool, pull int) {
	if ref == "" {
		return
	}
	jobs, err := s.store.InFlightJobsForRef(repo, ref)
	if err != nil {
		s.log.Error("look up in-flight jobs", "repo", repo, "ref", ref, "error", err)
		return
	}
	for _, j := range jobs {
		if j.SHA == sha || j.IsFork != fork || fork && j.PullNumber != pull {
			continue
		}
		if s.runner.CancelJob(j.ID) {
			s.log.Info("cancelled superseded job", "job", j.ID, "repo", repo, "ref", ref)
		}
	}
}
