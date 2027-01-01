// SPDX-License-Identifier: Apache-2.0

package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/openpreflight/openpreflight/internal/config"
	"github.com/openpreflight/openpreflight/internal/executor"
	"github.com/openpreflight/openpreflight/internal/githubapp"
	"github.com/openpreflight/openpreflight/internal/logs"
	"github.com/openpreflight/openpreflight/internal/pipeline"
	"github.com/openpreflight/openpreflight/internal/store"
	"github.com/openpreflight/openpreflight/internal/workspace"
)

// pollInterval is the fallback for the notify channel: a job enqueued while the
// loop was busy still gets picked up.
const pollInterval = 5 * time.Second

// pruneInterval is how often retention runs. Retention itself is in days, so
// hourly is plenty.
const pruneInterval = time.Hour

// checkTimeout bounds one Check Run call. At shutdown a cancelled step can take
// 7s to die before the final call, and both must fit in the server's 30s window.
const checkTimeout = 20 * time.Second

// exitKilled is 128 + SIGKILL: what a container exits with when the kernel ends
// it for going over its memory limit.
const exitKilled = 137

// Runner is the data plane: it claims queued jobs and runs them.
type Runner struct {
	store   *store.Store
	cfg     config.Config
	exec    executor.Executor
	clients *clientCache
	log     *slog.Logger

	notify chan struct{}
	// stopping is closed when the server shuts down. Start sets it.
	stopping <-chan struct{}
	// completeWaits are the pauses between the later tries of a completion.
	completeWaits []time.Duration
	// checks wakes checkLoop; closing is the jobs whose Check Run it has to
	// complete because they ended without running.
	checks    chan struct{}
	closingMu sync.Mutex
	closing   []string
	// announceMu is held while a queued Check Run is created; see announce.
	announceMu sync.Mutex

	wg      sync.WaitGroup
	mu      sync.Mutex
	running map[string]context.CancelFunc

	caches *workspace.Caches
}

// New builds a runner. Jobs with an empty runtime use the process executor;
// a pipeline `runtime:` (or a fork job) switches to Docker for that job.
func New(st *store.Store, cfg config.Config, log *slog.Logger) *Runner {
	return &Runner{
		store:   st,
		cfg:     cfg,
		exec:    executor.Process{},
		clients: newClientCache(),
		log:     log,
		notify:  make(chan struct{}, 1),
		completeWaits: []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute,
			10 * time.Minute, 20 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour},
		checks:  make(chan struct{}, 1),
		running: map[string]context.CancelFunc{},
		caches:  workspace.NewCaches(cfg.WorkspaceDir()),
	}
}

// ClearCache removes a binding's dependency cache, now or when the job that is
// using it ends.
func (r *Runner) ClearCache(bindingID int64) (now bool, err error) { return r.caches.Clear(bindingID) }

// Notify wakes the loop after an enqueue.
func (r *Runner) Notify() {
	select {
	case r.notify <- struct{}{}:
	default:
	}
}

// DropClient forgets a cached client for a deleted App.
func (r *Runner) DropClient(appID int64) { r.clients.Drop(appID) }

// Start runs the claim loop until ctx is done. A job interrupted by a restart is
// requeued first: Coolify redeploys restart the container mid-job.
func (r *Runner) Start(ctx context.Context) {
	r.stopping = ctx.Done()
	if n, err := r.store.RequeueStaleJobs(); err != nil {
		r.log.Error("requeue interrupted jobs", "error", err)
	} else if n > 0 {
		r.log.Info("requeued jobs interrupted by a restart", "count", n)
	}
	go r.pruneLoop(ctx)
	r.wg.Add(1)
	go r.checkLoop(ctx)

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		r.drain(ctx)
		// What is still queued now has to wait, so it is time to say so.
		r.wakeChecks()
		select {
		case <-ctx.Done():
			r.wg.Wait()
			return
		case <-r.notify:
		case <-ticker.C:
		}
	}
}

// drain claims as many jobs as the concurrency limit allows.
func (r *Runner) drain(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		settings, err := r.store.Settings()
		if err != nil {
			r.log.Error("read settings", "error", err)
			return
		}
		limit := settings.MaxConcurrentJobs
		if limit < 1 {
			limit = 1
		}
		if r.Active() >= limit {
			return
		}
		// Claimed and registered under one lock, so CancelJob sees a job as
		// either queued or running and never marks a started one cancelled.
		jobCtx, cancel := context.WithCancel(ctx)
		r.mu.Lock()
		job, err := r.store.ClaimNextJob()
		if err == nil {
			r.running[job.ID] = cancel
		}
		r.mu.Unlock()
		if err != nil {
			cancel()
			if !errors.Is(err, store.ErrNotFound) {
				r.log.Error("claim job", "error", err)
			}
			return
		}
		r.startJob(jobCtx, cancel, job, settings)
	}
}

// Active is how many jobs are actually running in this process. It is not the
// same number as store.CountInFlight, which counts rows: a job killed by a
// SIGKILL leaves an in_progress row behind with no goroutine, which is what
// RequeueStaleJobs exists to clean up. The gap between the two is diagnostic,
// so both are reported rather than one being presented as the truth.
func (r *Runner) Active() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.running)
}

// startJob launches one claimed job in its own goroutine. cancelJob cancels
// parent and is what r.running holds for this job.
func (r *Runner) startJob(parent context.Context, cancelJob context.CancelFunc, job store.Job, settings store.Settings) {
	timeout := r.resolveTimeout(job, settings)

	r.wg.Add(1)
	go func() {
		defer func() {
			cancelJob()
			r.mu.Lock()
			delete(r.running, job.ID)
			r.mu.Unlock()
			// A finished job frees a slot; look for the next one.
			r.Notify()
			// After the slot is free, so a slow receiver holds up no build, and
			// before Done, so a shutdown waits for it.
			r.notifyFailure(job.ID)
			r.wg.Done()
		}()
		if err := r.runJob(parent, job, settings, timeout); err != nil {
			r.log.Error("job failed", "job", job.ID, "repo", job.Repo, "error", err)
		}
	}()
}

// resolveTimeout applies binding → settings precedence. The pipeline file can
// still lower (or raise) it once the checkout exists.
func (r *Runner) resolveTimeout(job store.Job, settings store.Settings) time.Duration {
	if job.BindingID != 0 {
		if b, err := r.store.Binding(job.BindingID); err == nil && b.TimeoutSeconds > 0 {
			return time.Duration(b.TimeoutSeconds) * time.Second
		}
	}
	if settings.DefaultTimeoutSeconds > 0 {
		return time.Duration(settings.DefaultTimeoutSeconds) * time.Second
	}
	return 15 * time.Minute
}

// CancelJob stops a running job and marks it cancelled if it is only queued.
func (r *Runner) CancelJob(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cancel, ok := r.running[id]; ok {
		cancel()
		return true
	}
	job, err := r.store.Job(id)
	if err != nil || !job.InFlight() {
		return false
	}
	if err := r.store.FinishJob(id, store.JobCancelled, "cancelled", "[]", "superseded"); err != nil {
		r.log.Error("cancel queued job", "job", id, "error", err)
		return false
	}
	r.closeCheck(id)
	return true
}

// runJob is the whole data plane for one job. parent ends when the job is
// cancelled or the server stops; the timeout is added here, because the pipeline
// file can change it.
func (r *Runner) runJob(parent context.Context, job store.Job, settings store.Settings, timeout time.Duration) error {
	ctx, cancelTimeout := context.WithTimeout(parent, timeout)
	defer cancelTimeout()

	w, err := logs.Create(r.cfg.LogDir(), job.ID, settings.MaxLogBytes)
	if err != nil {
		r.fail(job, nil, "", fmt.Sprintf("could not open log file: %v", err))
		r.closeCheck(job.ID)
		return err
	}
	defer func() {
		r.store.SetJobLogBytes(job.ID, w.Bytes())
		w.Close()
	}()

	w.Printf("%s  %s @ %s\n", job.Repo, orDash(job.Ref), shortSHA(job.SHA))
	w.Printf("job %s  event %s  delivery %s\n", job.ID, job.Event, orDash(job.DeliveryID))
	w.Printf("timeout %s\n\n", timeout)

	app, err := r.store.GitHubApp(job.GitHubAppID)
	if err != nil {
		msg := fmt.Sprintf("github app %d is gone: %v", job.GitHubAppID, err)
		w.Printf("%s\n", msg)
		r.fail(job, nil, "", msg)
		return err
	}
	client, err := r.clients.For(r.store, app)
	if err != nil {
		w.Printf("%v\n", err)
		r.fail(job, nil, "", err.Error())
		return err
	}

	// The job may have been announced while it waited. Taking announceMu waits
	// out a create in progress; none can begin now that the job is claimed.
	r.announceMu.Lock()
	current, err := r.store.Job(job.ID)
	r.announceMu.Unlock()
	if err != nil {
		msg := fmt.Sprintf("could not read the job: %v", err)
		w.Printf("%s\n", msg)
		r.fail(job, nil, "", msg)
		return err
	}
	job = current

	name := checkName(job, app, settings)
	// Persist the resolved name so the Jobs API matches what GitHub shows.
	if err := r.store.SetJobCheckName(job.ID, name); err != nil {
		r.log.Error("record check name", "job", job.ID, "error", err)
	}
	detailsURL := r.detailsURL(settings, job.ID)

	// The Check Run goes up before any git work so a slow clone still shows a
	// running check on the commit rather than nothing at all.
	//
	// A job that waited for a slot, or was requeued after a crash, already has a
	// Check Run id, and it must be reused: creating a second one leaves the first
	// unfinished forever, and a required check on that commit never resolves.
	// This is the invariant "one repository + commit + pipeline = one logical
	// Check Run", and it has to survive SIGKILL to mean anything.
	checkRunID := job.CheckRunID
	if checkRunID != 0 {
		openCtx, cancel := checkContext(ctx)
		err := client.ReopenCheckRun(openCtx, job.InstallationID, githubapp.ReopenCheckRunInput{
			Repo:       job.Repo,
			CheckRunID: checkRunID,
			DetailsURL: detailsURL,
			Output:     &githubapp.CheckOutput{Title: "Running", Summary: "Starting pipeline…"},
		})
		cancel()
		if err != nil {
			// The run may have been deleted, or the App reinstalled. Falling
			// back to create is exactly what this code did before, so the worst
			// case is the old behaviour rather than a failed job.
			r.log.Warn("could not reopen check run; creating a new one",
				"job", job.ID, "check_run", checkRunID, "error", err)
			w.Printf("could not reopen check run %d (%v); creating a new one\n", checkRunID, err)
			checkRunID = 0
		} else {
			w.Printf("reusing check run %d (%s)\n\n", checkRunID, name)
		}
	}
	if checkRunID == 0 {
		openCtx, cancel := checkContext(ctx)
		run, err := client.CreateCheckRun(openCtx, job.InstallationID, githubapp.CreateCheckRunInput{
			Repo:       job.Repo,
			Name:       name,
			HeadSHA:    job.SHA,
			DetailsURL: detailsURL,
			Status:     "in_progress",
			Output:     &githubapp.CheckOutput{Title: "Running", Summary: "Starting pipeline…"},
		})
		cancel()
		if err != nil {
			msg := fmt.Sprintf("could not create the Check Run: %v", err)
			w.Printf("%s\n", msg)
			r.fail(job, nil, "", msg)
			return err
		}
		checkRunID = run.ID
		if err := r.store.SetJobCheckRun(job.ID, checkRunID); err != nil {
			r.log.Error("record check run id", "job", job.ID, "error", err)
		}
		w.Printf("check run %d (%s)\n\n", checkRunID, name)
	}

	complete := func(conclusion string, results []executor.Result, note string) {
		body, _ := logs.Tail(r.cfg.LogDir(), job.ID, 50<<10)
		out := githubapp.CheckOutput{
			Title:   titleFor(conclusion, results),
			Summary: summarise(conclusion, results, note, detailsURL),
		}
		if body != "" {
			out.Text = "```\n" + body + "\n```"
		}
		patchCtx, cancel := checkContext(ctx)
		defer cancel()
		in := githubapp.CompleteCheckRunInput{
			Repo:       job.Repo,
			CheckRunID: checkRunID,
			Conclusion: conclusion,
			DetailsURL: detailsURL,
			Output:     &out,
		}
		if err := client.CompleteCheckRun(patchCtx, job.InstallationID, in); err != nil {
			// The build result is already in the database and the log; a failed
			// PATCH must not be reported as a build failure.
			r.log.Error("complete check run", "job", job.ID, "error", err)
			w.Printf("\nwarning: could not update the Check Run: %v\n", err)
			if githubapp.Retryable(err) {
				w.Printf("the server tries again in the background\n")
				r.completeLater(client, job, in)
			}
		}
	}

	// Checked here and not when it was requeued, so its Check Run completes.
	if job.Error == store.InterruptedTooOften {
		w.Printf("%s\n", job.Error)
		r.fail(job, nil, "", job.Error)
		complete("failure", nil, job.Error)
		return nil
	}

	// The webhook decided this job cannot run — a fork PR under the current
	// policy. It is enqueued anyway rather than dropped, so the Check Run exists
	// and *completes*: a required check with no check at all hangs the pull
	// request with nothing on screen to explain it.
	if job.SkipReason != "" {
		msg := skipExplanation(job.SkipReason)
		w.Printf("%s\n", msg)
		if err := r.store.FinishJobWithSkipReason(
			job.ID, store.JobSkipped, "skipped", "[]", "", job.SkipReason); err != nil {
			r.log.Error("finish pre-flight skip", "job", job.ID, "error", err)
		}
		complete("skipped", nil, msg)
		return nil
	}

	binding := store.RepoBinding{}
	if job.BindingID != 0 {
		if b, err := r.store.Binding(job.BindingID); err == nil {
			binding = b
		}
	}

	var token string
	var checkNote string
	// The filter says which pushes to answer; a manual run was asked for by name.
	if strings.TrimSpace(binding.Paths) != "" && job.Event != store.EventManualRun {
		var err error
		token, err = client.InstallationToken(ctx, job.InstallationID)
		if err != nil {
			msg := fmt.Sprintf("could not mint an installation token: %v", err)
			w.Printf("%s\n", msg)
			r.fail(job, nil, "", msg)
			complete("failure", nil, msg)
			return err
		}
		// The whole pull request or push: a last commit that touches only
		// README.md must not skip a check the earlier commits need. With no
		// base (a new branch, a job from before 2.4.0) it is the head commit.
		var files githubapp.CommitFiles
		var ferr error
		if job.BaseSHA != "" {
			w.Printf("path filter: files changed in %s...%s\n", shortSHA(job.BaseSHA), shortSHA(job.SHA))
			files, ferr = client.CompareFiles(ctx, job.InstallationID, job.Repo, job.BaseSHA, job.SHA)
		} else {
			files, ferr = client.CommitFiles(ctx, job.InstallationID, job.Repo, job.SHA)
		}
		switch {
		case ferr != nil || files.Truncated:
			// Fail open: skipping a commit because we could not see the file
			// list is worse than an extra run. Say so on the Check Run, not
			// only in this log — a reader on GitHub cannot see this file.
			why := "the file list was truncated by GitHub"
			if ferr != nil {
				why = "the changed-file lookup failed"
			}
			checkNote = fmt.Sprintf(
				"Path filter could not be evaluated (%s); the pipeline was executed.", why)
			w.Printf("path filter: fail-open (%s); running the job\n", why)
			w.Printf("  filter: %s\n\n", binding.Paths)
			r.log.Warn("path filter fail-open", "job", job.ID, "error", ferr, "truncated", files.Truncated)
		default:
			changed := files.ChangedPaths()
			matched := binding.MatchedPaths(changed)
			allowed := len(matched) > 0
			diag := PathFilterDiagnostic(binding.Paths, len(changed), len(matched), allowed)
			// Log the diagnostic on every outcome, not only on a skip: "why did
			// this run?" is as common a question as "why did it not?".
			w.Printf("%s\n", diag)
			if !allowed {
				checkNote = diag
				if err := r.store.FinishJobWithSkipReason(
					job.ID, store.JobSkipped, "skipped", "[]", "", store.SkipReasonPathFilter); err != nil {
					r.log.Error("finish path-filter skip", "job", job.ID, "error", err)
				}
				complete("skipped", nil, diag)
				return nil
			}
		}
	}

	ws, err := workspace.Prepare(r.cfg.WorkspaceDir(), job.ID)
	if err != nil {
		w.Printf("%v\n", err)
		r.fail(job, nil, "", err.Error())
		complete("failure", nil, err.Error())
		return err
	}
	defer func() {
		if err := ws.Cleanup(); err != nil {
			r.log.Error("workspace cleanup", "job", job.ID, "error", err)
		}
	}()

	if token == "" {
		var err error
		token, err = client.InstallationToken(ctx, job.InstallationID)
		if err != nil {
			msg := fmt.Sprintf("could not mint an installation token: %v", err)
			w.Printf("%s\n", msg)
			r.fail(job, nil, "", msg)
			complete("failure", nil, msg)
			return err
		}
	}

	cloneStart := time.Now()
	if err := ws.Clone(ctx, workspace.CloneOptions{
		Repo:       job.Repo,
		SHA:        job.SHA,
		Token:      token,
		BaseURL:    githubapp.GitBaseURL(app.APIURL),
		PullNumber: job.PullNumber,
	}, w); err != nil {
		msg := fmt.Sprintf("clone failed: %v", err)
		w.Printf("%s\n", msg)
		if ctx.Err() != nil {
			r.finishCancelled(job, nil, ctx.Err())
			complete(conclusionForCtx(ctx), nil, "cancelled or timed out during clone")
			return ctx.Err()
		}
		r.fail(job, nil, "", msg)
		complete("failure", nil, msg)
		return err
	}
	w.Printf("checked out %s in %s\n\n", shortSHA(job.SHA), time.Since(cloneStart).Round(time.Millisecond))

	// A repository larger than the cap fails here rather than part way through a
	// build. Filling the server's disk takes down the whole worker, not one job.
	//
	// JobFailure rather than JobError, matching the between-steps check below:
	// it is the same condition and an operator should not have to know which
	// check caught it to find the job in the list.
	if err := ws.CheckSize(settings.MaxWorkspaceBytes); err != nil {
		w.Printf("%v\n", err)
		if ferr := r.store.FinishJob(job.ID, store.JobFailure, "failure", "[]", err.Error()); ferr != nil {
			r.log.Error("finish oversized workspace", "job", job.ID, "error", ferr)
		}
		complete("failure", nil, err.Error())
		return err
	}

	pipelineFile := firstNonEmpty(binding.PipelineFile, settings.DefaultPipelineFile, ".ci.yml")
	plan, err := pipeline.Resolve(ws.Repo, pipeline.Inputs{
		PipelineFile:       pipelineFile,
		PipelineFileSource: pipeline.Layer(binding.PipelineFile != "", settings.DefaultPipelineFile != ""),
		Overrides: pipeline.Overrides{
			Install: binding.InstallCmd,
			Test:    binding.TestCmd,
			Build:   binding.BuildCmd,
		},
		DefaultTimeout:       timeout,
		DefaultTimeoutSource: pipeline.Layer(binding.TimeoutSeconds > 0, settings.DefaultTimeoutSeconds > 0),
		DefaultRuntime:       settings.DefaultRuntime,
		DockerOnly:           settings.DockerOnly,
		IsFork:               job.IsFork,
	})
	if errors.Is(err, pipeline.ErrNothingToRun) {
		msg := fmt.Sprintf("no %s, no binding commands and no recognisable project — nothing to run", pipelineFile)
		w.Printf("%s\n", msg)
		// An empty pipeline is a different thing from a path-filter skip: the
		// filter case is intentional, this one is usually a misconfiguration.
		// Which of the two happened is now recorded, and an operator who wants
		// the mistake to be loud can set on_empty_pipeline: fail.
		if binding.OnEmptyPipeline == store.OnEmptyPipelineFail {
			note := msg + "\n\nThis binding sets on_empty_pipeline: fail."
			r.fail(job, nil, "", msg)
			complete("failure", nil, note)
			return nil
		}
		if err := r.store.FinishJobWithSkipReason(
			job.ID, store.JobSkipped, "skipped", "[]", "", store.SkipReasonNoPipeline); err != nil {
			r.log.Error("finish empty-pipeline skip", "job", job.ID, "error", err)
		}
		complete("skipped", nil, msg)
		return nil
	}
	if err != nil {
		w.Printf("%v\n", err)
		r.fail(job, nil, "", err.Error())
		complete("failure", nil, err.Error())
		return err
	}

	w.Printf("plan from %s\n", plan.Source)
	for _, warning := range plan.Warnings {
		w.Printf("warning: %s\n", warning)
	}
	if plan.FileWarning != "" {
		checkNote = strings.TrimSpace(checkNote + "\n\n**Warning:** " + plan.FileWarning)
	}
	// plan.Runtime already includes the fallback to settings.default_runtime (for
	// a fork, or with docker_only), applied inside Resolve so that it carries an
	// origin like every other value.
	image := strings.TrimSpace(plan.Runtime)
	// The webhook and Re-run refuse a fork with no image to run in, but
	// default_runtime can be cleared while the job is queued. Fork code never
	// runs as a process on this host (ADR 004), so this is checked here too.
	if job.IsFork && image == "" {
		msg := skipExplanation(store.SkipReasonForkNoRuntime)
		w.Printf("%s\n", msg)
		if err := r.store.FinishJobWithSkipReason(
			job.ID, store.JobSkipped, "skipped", "[]", "", store.SkipReasonForkNoRuntime); err != nil {
			r.log.Error("finish fork skip", "job", job.ID, "error", err)
		}
		complete("skipped", nil, msg)
		return nil
	}
	exec := r.exec
	if image != "" {
		if err := executor.ValidImage(image); err != nil {
			w.Printf("%v\n", err)
			r.fail(job, nil, "", err.Error())
			complete("failure", nil, err.Error())
			return err
		}
		d := executor.Docker{Host: r.cfg.DockerHost, Image: image, Limits: executor.Limits{
			MemoryMB: settings.JobMemoryMB, CPUs: settings.JobCPUs, Pids: settings.JobPidsLimit,
		}}
		if !d.Available(ctx) {
			msg := fmt.Sprintf("runtime %q needs Docker, but the engine is not reachable (set CI_DOCKER_HOST or mount docker.sock)", image)
			w.Printf("%s\n", msg)
			r.fail(job, nil, "", msg)
			complete("failure", nil, msg)
			return errors.New(msg)
		}
		exec = d
		w.Printf("runtime %s via docker\n", image)
	} else {
		w.Printf("runtime: worker process\n")
	}
	// Record what was resolved. These values are decided here, after the clone,
	// and used to exist only in this log file. The origins are what let the run
	// page say the timeout came from settings while the image came from the
	// pipeline file, which one summary string cannot.
	origins, err := json.Marshal(plan.Origins)
	if err != nil {
		r.log.Error("encode plan origins", "job", job.ID, "error", err)
		origins = nil
	}
	if err := r.store.SetJobPlan(job.ID, image, plan.Source, string(origins)); err != nil {
		r.log.Error("record job plan", "job", job.ID, "error", err)
	}
	// A pipeline file may set its own timeout, shorter or longer. It starts now
	// and comes from parent: a context made from ctx would still end at the old
	// deadline.
	if plan.Timeout > 0 && plan.Timeout != timeout {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(parent, plan.Timeout)
		defer cancel()
		w.Printf("timeout from %s: %s\n", plan.Source, plan.Timeout)
	}

	secrets, err := r.jobSecrets(job, binding, w)
	if err != nil {
		msg := fmt.Sprintf("could not read the repository's secrets: %v", err)
		w.Printf("%s\n", msg)
		r.fail(job, nil, "", msg)
		complete("failure", nil, msg)
		return err
	}
	cache := r.openCache(job, binding, w)
	if cache != "" {
		defer r.closeCache(binding, settings, w)
	}
	w.Printf("\n")

	env := executor.BaseEnv(ws.Root, map[string]string{
		"GITHUB_REPOSITORY": job.Repo,
		"GITHUB_SHA":        job.SHA,
		"GITHUB_REF_NAME":   job.Ref,
		"CI_JOB_ID":         job.ID,
	})

	var results []executor.Result
	var workspaceErr error
	failed := false
	for _, step := range plan.Steps {
		if failed {
			results = append(results, executor.Result{Name: step.Name, Command: step.Command, Skipped: true})
			w.Printf("\n--- %s: skipped (an earlier step failed) ---\n", step.Name)
			continue
		}
		w.Printf("\n--- %s ---\n$ %s\n", step.Name, step.Command)
		res := exec.Run(ctx, executor.Step{
			Name:    step.Name,
			Command: step.Command,
			Dir:     ws.Repo,
			Env:     env,
			Secrets: secrets,
			Cache:   cache,
		}, w)
		results = append(results, res)
		w.Printf("\n--- %s: %s in %s ---\n", step.Name, outcome(res), res.Duration.Round(time.Millisecond))
		if image != "" && settings.JobMemoryMB > 0 && res.ExitCode == exitKilled {
			w.Printf("the step was killed, most likely for using more than the %d MiB a job may use (job_memory_mb)\n",
				settings.JobMemoryMB)
		}
		if !res.OK() {
			failed = true
			continue
		}
		// Between steps rather than during: a walk is cheap next to a compile,
		// and an install step is what usually blows the budget.
		if err := ws.CheckSize(settings.MaxWorkspaceBytes); err != nil {
			w.Printf("\n%v\n", err)
			res.Err = err.Error()
			res.ExitCode = -1
			results[len(results)-1] = res
			failed = true
			workspaceErr = err
		}
	}

	stepsJSON, _ := json.Marshal(results)
	switch {
	case ctx.Err() != nil || anyTimedOut(results):
		r.finishCancelled(job, results, firstNonNilErr(ctx.Err(), errors.New("timed out")))
		complete(conclusionForResults(ctx, results), results, checkNote)
	case failed:
		note := checkNote
		if workspaceErr != nil {
			note = workspaceErr.Error()
		}
		r.store.FinishJob(job.ID, store.JobFailure, "failure", string(stepsJSON), errString(workspaceErr))
		complete("failure", results, note)
	default:
		r.store.FinishJob(job.ID, store.JobSuccess, "success", string(stepsJSON), "")
		complete("success", results, checkNote)
	}
	return nil
}

// completeLater keeps trying to report a result that GitHub did not take, for
// about four hours. Without it a required check stays in progress forever. It
// does not hold the job's slot. A shutdown gets one last try.
func (r *Runner) completeLater(client *githubapp.Client, job store.Job, in githubapp.CompleteCheckRunInput) {
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		for _, wait := range r.completeWaits {
			last := false
			select {
			case <-r.stopping:
				last = true
			case <-time.After(wait):
			}
			ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
			err := client.CompleteCheckRun(ctx, job.InstallationID, in)
			cancel()
			if err == nil {
				r.log.Info("completed the check run on a later try", "job", job.ID)
				return
			}
			if last || !githubapp.Retryable(err) {
				r.log.Error("gave up on the check run", "job", job.ID, "error", err)
				return
			}
		}
		r.log.Error("gave up on the check run: GitHub did not take it for hours", "job", job.ID)
	}()
}

// jobSecrets returns the repository's secrets as NAME=value and has w mask them.
// A fork gets none: its code could send them anywhere.
func (r *Runner) jobSecrets(job store.Job, binding store.RepoBinding, w *logs.Writer) ([]string, error) {
	if binding.ID == 0 {
		return nil, nil
	}
	values, err := r.store.DecryptBindingSecrets(binding.ID)
	if err != nil || len(values) == 0 {
		return nil, err
	}
	if job.IsFork {
		w.Printf("secrets: not given to a fork pull request\n")
		return nil, nil
	}
	var env, mask []string
	for _, v := range values {
		env = append(env, v.Name+"="+v.Value)
		mask = append(mask, v.Value)
	}
	w.Mask(mask)
	w.Printf("secrets: %d set for this repository\n", len(env))
	return env, nil
}

// fail records a terminal error that is ours, not the build's.
func (r *Runner) fail(job store.Job, results []executor.Result, conclusion, msg string) {
	steps, _ := json.Marshal(results)
	if err := r.store.FinishJob(job.ID, store.JobError, firstNonEmpty(conclusion, "failure"), string(steps), msg); err != nil {
		r.log.Error("finish job", "job", job.ID, "error", err)
	}
}

func (r *Runner) finishCancelled(job store.Job, results []executor.Result, cause error) {
	steps, _ := json.Marshal(results)
	conclusion := "cancelled"
	if errors.Is(cause, context.DeadlineExceeded) || anyTimedOut(results) {
		conclusion = "timed_out"
	}
	if err := r.store.FinishJob(job.ID, store.JobCancelled, conclusion, string(steps), conclusion); err != nil {
		r.log.Error("finish cancelled job", "job", job.ID, "error", err)
	}
}

// detailsURL is what GitHub links to from the Checks tab. The browser fetches
// it, not GitHub, so it points at our session-gated log page (AUDIT.md).
func (r *Runner) detailsURL(settings store.Settings, jobID string) string {
	base := strings.TrimRight(firstNonEmpty(settings.PublicBaseURL, r.cfg.PublicBaseURL), "/")
	if base == "" {
		return ""
	}
	return base + "/runs/" + url.PathEscape(jobID)
}

// pruneLoop enforces log retention.
func (r *Runner) pruneLoop(ctx context.Context) {
	ticker := time.NewTicker(pruneInterval)
	defer ticker.Stop()
	for {
		r.pruneOnce()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (r *Runner) pruneOnce() {
	settings, err := r.store.Settings()
	if err != nil {
		r.log.Error("prune: read settings", "error", err)
		return
	}
	if err := r.store.PruneSessions(); err != nil {
		r.log.Error("prune sessions", "error", err)
	}
	r.sweepCaches()
	if err := r.store.TrimDeliveries(); err != nil {
		r.log.Error("trim deliveries", "error", err)
	}
	if settings.LogRetentionDays <= 0 {
		return
	}
	ids, err := r.store.PruneJobs(time.Duration(settings.LogRetentionDays) * 24 * time.Hour)
	if err != nil {
		r.log.Error("prune jobs", "error", err)
	}
	for _, id := range ids {
		if err := logs.Delete(r.cfg.LogDir(), id); err != nil {
			r.log.Error("prune log", "job", id, "error", err)
		}
	}
	if len(ids) > 0 {
		r.log.Info("pruned jobs past retention", "count", len(ids), "retention_days", settings.LogRetentionDays)
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func firstNonNilErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

func anyTimedOut(results []executor.Result) bool {
	for _, r := range results {
		if r.TimedOut {
			return true
		}
	}
	return false
}

func conclusionForCtx(ctx context.Context) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "timed_out"
	}
	return "cancelled"
}

func conclusionForResults(ctx context.Context, results []executor.Result) string {
	if anyTimedOut(results) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "timed_out"
	}
	return "cancelled"
}

func outcome(r executor.Result) string {
	switch {
	case r.Skipped:
		return "skipped"
	case r.TimedOut:
		return "timed out"
	case r.OK():
		return "passed"
	default:
		return fmt.Sprintf("failed (exit %d)", r.ExitCode)
	}
}

func shortSHA(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

func orDash(v string) string {
	if v == "" {
		return "—"
	}
	return v
}

// errString is "" for a nil error, so a job row's error column stays empty on an
// ordinary build failure.
func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
