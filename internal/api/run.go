// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/openpreflight/openpreflight/internal/githubapp"
	"github.com/openpreflight/openpreflight/internal/store"
)

// runDeadline bounds the GitHub lookups behind Run now. There is no clone here,
// so it is much shorter than a dry run's.
const runDeadline = 20 * time.Second

// runBinding queues a job for the head of a branch without a push (ADR 007).
//
// It takes a branch and nothing else. GitHub shares objects between a repository
// and its forks, so a commit id or refs/pull/N/head would let a fork's code in
// through here as if it were the repository's own.
//
// The binding's branch list and path filter say which pushes to answer. Somebody
// asked for this run by name, so neither applies.
func (s *Server) runBinding(w http.ResponseWriter, r *http.Request, _ store.User) {
	binding, ok := s.pathBinding(w, r)
	if !ok {
		return
	}
	in, err := readInput(r)
	if err != nil {
		s.badRequest(w, r, err)
		return
	}
	back := repoPath(binding.ID)
	if !binding.Enabled {
		s.reply(w, r, http.StatusConflict,
			map[string]string{"error": "the binding for " + binding.Repo + " is disabled"},
			back, binding.Repo+" is disabled. Enable it to run it.", "err")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), runDeadline)
	defer cancel()
	branch, installID, err := s.branchHead(ctx, binding, in.Str("branch"))
	if err != nil {
		s.reply(w, r, http.StatusBadRequest, map[string]string{"error": err.Error()}, back, err.Error(), "err")
		return
	}

	job, already, err := s.queueHead(binding, branch, installID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if already {
		s.reply(w, r, http.StatusAccepted, map[string]any{"status": "already queued", "job": job},
			"/runs/"+job.ID, "This commit already has a run.", "ok")
		return
	}
	s.reply(w, r, http.StatusAccepted, map[string]any{"status": "queued", "job": job},
		"/runs/"+job.ID, "Run queued for "+branch.Name+".", "ok")
}

// queueHead queues a run for the head of a branch. already means that the
// commit had one in flight, which is the job returned.
func (s *Server) queueHead(binding store.RepoBinding, branch githubapp.Branch, installID int64) (job store.Job, already bool, err error) {
	// One live run per commit (ADR 005). The result asked for is already on its
	// way, so point at it: a double click must not cancel the first click's run.
	if existing, err := s.store.InFlightJobForSuite(binding.GitHubAppID, binding.Repo, branch.SHA); err == nil {
		return existing, true, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return store.Job{}, false, err
	}
	s.cancelSuperseded(binding.Repo, branch.Name, branch.SHA, false, 0)

	job, err = s.store.EnqueueJob(store.JobInput{
		BindingID:      binding.ID,
		GitHubAppID:    binding.GitHubAppID,
		Repo:           binding.Repo,
		SHA:            branch.SHA,
		Ref:            branch.Name,
		Event:          store.EventManualRun,
		InstallationID: installID,
		CheckName:      binding.CheckName,
		ShareableLogs:  binding.ShareableLogs,
	})
	if err != nil {
		return store.Job{}, false, err
	}
	s.runner.Notify()
	s.log.Info("job queued", "job", job.ID, "repo", job.Repo, "sha", job.SHA, "event", job.Event)
	return job, false, nil
}

// branchHead finds the newest commit of a branch, or of the default branch when
// name is empty, and the installation that can read it.
func (s *Server) branchHead(ctx context.Context, binding store.RepoBinding, name string) (githubapp.Branch, int64, error) {
	client, _, err := s.appClient(binding.GitHubAppID)
	if err != nil {
		return githubapp.Branch{}, 0, err
	}
	installID, err := s.installationFor(ctx, client, binding.Repo)
	if err != nil {
		return githubapp.Branch{}, 0, err
	}
	name = strings.TrimPrefix(strings.TrimSpace(name), "refs/heads/")
	if name == "" {
		info, err := client.Repo(ctx, installID, binding.Repo)
		if err != nil {
			return githubapp.Branch{}, 0, fmt.Errorf("could not read %s to find its default branch: %w", binding.Repo, err)
		}
		name = info.DefaultBranch
	}
	branch, err := client.Branch(ctx, installID, binding.Repo, name)
	var apiErr *githubapp.APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return githubapp.Branch{}, 0, fmt.Errorf("%s has no branch named %q", binding.Repo, name)
	}
	if err != nil {
		return githubapp.Branch{}, 0, fmt.Errorf("could not read branch %q of %s: %w", name, binding.Repo, err)
	}
	return branch, installID, nil
}
