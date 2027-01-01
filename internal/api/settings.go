// SPDX-License-Identifier: Apache-2.0

package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/openpreflight/openpreflight/internal/executor"
	"github.com/openpreflight/openpreflight/internal/store"
)

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request, _ store.User) {
	settings, err := s.store.Settings()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

// patchSettings writes the whole row after reading it, so a partial PATCH (or a
// form that omits a field) cannot silently reset the rest.
func (s *Server) patchSettings(w http.ResponseWriter, r *http.Request, _ store.User) {
	current, err := s.store.Settings()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	in, err := readInput(r)
	if err != nil {
		s.badRequest(w, r, err)
		return
	}
	next := current
	if in.Has("public_base_url") {
		next.PublicBaseURL = strings.TrimRight(in.Str("public_base_url"), "/")
	}
	if in.Has("default_check_name") {
		next.DefaultCheckName = in.Str("default_check_name")
	}
	if in.Has("default_pipeline_file") {
		next.DefaultPipelineFile = in.Str("default_pipeline_file")
	}
	next.DefaultTimeoutSeconds = in.Int("default_timeout_seconds", current.DefaultTimeoutSeconds)
	next.MaxConcurrentJobs = in.Int("max_concurrent_jobs", current.MaxConcurrentJobs)
	next.MaxLogBytes = int64(in.Int("max_log_bytes", int(current.MaxLogBytes)))
	next.LogRetentionDays = in.Int("log_retention_days", current.LogRetentionDays)
	next.JobMemoryMB = in.Int("job_memory_mb", current.JobMemoryMB)
	next.JobPidsLimit = in.Int("job_pids_limit", current.JobPidsLimit)
	next.RepoCacheMB = in.Int("repo_cache_mb", current.RepoCacheMB)
	if v := in.Str("job_cpus"); v != "" {
		if next.JobCPUs, err = strconv.ParseFloat(v, 64); err != nil {
			s.badRequest(w, r, errors.New("job_cpus must be a number, such as 1.5"))
			return
		}
	}
	if err := checkJobLimits(next); err != nil {
		s.badRequest(w, r, err)
		return
	}
	if in.json != nil {
		if in.Has("skip_fork_prs") {
			next.SkipForkPRs = in.Bool("skip_fork_prs")
		}
		if in.Has("docker_only") {
			next.DockerOnly = in.Bool("docker_only")
		}
		if in.Has("default_runtime") {
			next.DefaultRuntime = strings.TrimSpace(in.Str("default_runtime"))
		}
	} else {
		// HTML forms are split by section. Only the runner form posts
		// skip_fork_prs and docker_only; an unchecked box is absent, so the
		// runner form is detected via max_concurrent_jobs.
		if in.Has("max_concurrent_jobs") {
			next.SkipForkPRs = in.Bool("skip_fork_prs")
			next.DockerOnly = in.Bool("docker_only")
		}
		if in.Has("default_runtime") {
			next.DefaultRuntime = strings.TrimSpace(in.Str("default_runtime"))
		}
	}

	if next.DefaultCheckName == "" {
		next.DefaultCheckName = "openpreflight"
	}
	if next.DefaultPipelineFile == "" {
		next.DefaultPipelineFile = ".ci.yml"
	}
	if next.DefaultTimeoutSeconds < 30 {
		next.DefaultTimeoutSeconds = 30
	}
	if next.MaxConcurrentJobs < 1 {
		next.MaxConcurrentJobs = 1
	}
	if next.MaxLogBytes < 4096 {
		next.MaxLogBytes = 4096
	}
	if next.LogRetentionDays < 1 {
		next.LogRetentionDays = 1
	}
	if next.DefaultRuntime != "" {
		if err := executor.ValidImage(next.DefaultRuntime); err != nil {
			s.badRequest(w, r, err)
			return
		}
	}
	if !next.SkipForkPRs {
		if next.DefaultRuntime == "" {
			s.badRequest(w, r, errors.New("default_runtime is required to run fork pull requests"))
			return
		}
		if !s.dockerAvailable() {
			s.badRequest(w, r, errors.New("fork pull requests require a working Docker executor"))
			return
		}
	}
	if next.DockerOnly {
		if next.DefaultRuntime == "" {
			s.badRequest(w, r, errors.New("default_runtime is required to run every job in Docker"))
			return
		}
		// Only when it is turned on: an engine that is down later must not
		// block a change to some other setting.
		if !current.DockerOnly && !s.dockerAvailable() {
			s.badRequest(w, r, errors.New("running every job in Docker requires a working Docker engine"))
			return
		}
	}

	if err := s.store.SaveSettings(next); err != nil {
		s.fail(w, r, err)
		return
	}
	s.reply(w, r, http.StatusOK, next, settingsNext(in), "Settings saved.", "ok")
}

// checkJobLimits refuses a limit no build could start under, and the values
// docker itself would refuse, so a typo fails here and not in every later job.
func checkJobLimits(v store.Settings) error {
	switch {
	case v.JobMemoryMB != 0 && v.JobMemoryMB < 64:
		return errors.New("job_memory_mb must be 0 (no limit) or at least 64")
	// Written so that NaN, which fails every comparison, is refused too.
	case v.JobCPUs != 0 && !(v.JobCPUs >= 0.1 && v.JobCPUs <= 1024):
		return errors.New("job_cpus must be 0 (no limit) or from 0.1 up to the number of CPUs on the Docker host")
	case v.JobPidsLimit != 0 && v.JobPidsLimit < 32:
		return errors.New("job_pids_limit must be 0 (no limit) or at least 32")
	case v.RepoCacheMB != 0 && v.RepoCacheMB < 64:
		return errors.New("repo_cache_mb must be 0 (no limit) or at least 64")
	}
	return nil
}

func settingsNext(in *input) string {
	switch in.Str("next") {
	case "/settings", "/settings/runner", "/settings/logs":
		return in.Str("next")
	default:
		return "/settings"
	}
}
