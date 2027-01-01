// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openpreflight/openpreflight/internal/store"
)

func (h *resolveHarness) run(t *testing.T, bindingID int64, branch string) (*httptest.ResponseRecorder, store.Job) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"branch": branch})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/bindings/"+itoa(bindingID)+"/run", strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+h.bearer)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	var out struct {
		Job store.Job `json:"job"`
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out.Job
}

func TestRunNowQueuesTheHeadOfABranch(t *testing.T) {
	h := newResolveHarness(t)
	// Neither the branch list nor the path filter applies to a run by name.
	binding, sha := h.seed(t, map[string]string{"go.mod": "module x\n"}, store.BindingInput{Branches: "release/*", Paths: "docs/**"})
	h.github.SetRef("feature/login", "feed123")

	for _, tc := range []struct{ branch, wantRef, wantSHA string }{
		{"", "main", sha},
		{"feature/login", "feature/login", "feed123"},
	} {
		rec, job := h.run(t, binding.ID, tc.branch)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("branch %q: %d %s", tc.branch, rec.Code, rec.Body.String())
		}
		if job.Ref != tc.wantRef || job.SHA != tc.wantSHA || job.Event != store.EventManualRun ||
			job.InstallationID != 101 || job.IsFork || job.SkipReason != "" {
			t.Errorf("branch %q: job %+v", tc.branch, job)
		}
	}
}

// GitHub serves a fork's commits from the parent repository. If Run now took a
// commit id or a pull request ref, a fork's code would run as trusted.
func TestRunNowTakesOnlyABranch(t *testing.T) {
	h := newResolveHarness(t)
	binding, sha := h.seed(t, map[string]string{"go.mod": "module x\n"}, store.BindingInput{})

	for _, ref := range []string{sha, "refs/pull/7/head", "pull/7/head", "../pulls/7", "gone"} {
		rec, _ := h.run(t, binding.ID, ref)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "has no branch named") {
			t.Errorf("ref %q: %d %s", ref, rec.Code, rec.Body.String())
		}
	}
	if jobs, _ := h.store.ListJobs(store.JobList{}); len(jobs) != 0 {
		t.Fatalf("a refused ref left %d jobs", len(jobs))
	}
}

func TestRunNowTwiceKeepsTheFirstRun(t *testing.T) {
	h := newResolveHarness(t)
	binding, _ := h.seed(t, map[string]string{"go.mod": "module x\n"}, store.BindingInput{})
	_, first := h.run(t, binding.ID, "main")
	_, second := h.run(t, binding.ID, "main")
	if first.ID == "" || second.ID != first.ID {
		t.Fatalf("second click: job %q, want the first one %q", second.ID, first.ID)
	}

	// A newer commit on the branch supersedes the run, as a push does.
	h.github.SetRef("main", "newer12")
	if _, third := h.run(t, binding.ID, "main"); third.SHA != "newer12" {
		t.Fatalf("job for %q, want the new head", third.SHA)
	}
	if job, _ := h.store.Job(first.ID); job.Status != store.JobCancelled {
		t.Fatalf("the older run is %q, want cancelled", job.Status)
	}
}

func TestRunNowRefusesADisabledBinding(t *testing.T) {
	h := newResolveHarness(t)
	binding, _ := h.seed(t, map[string]string{"go.mod": "module x\n"}, store.BindingInput{})
	if _, err := h.store.UpsertBinding(store.BindingInput{GitHubAppID: h.app.ID, Repo: binding.Repo}); err != nil {
		t.Fatal(err)
	}
	if rec, _ := h.run(t, binding.ID, "main"); rec.Code != http.StatusConflict {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
}

// Re-running a manual run must not meet the path filter the first run skipped.
func TestRerunOfARunNowStaysManual(t *testing.T) {
	h := newResolveHarness(t)
	binding, _ := h.seed(t, map[string]string{"go.mod": "module x\n"}, store.BindingInput{})
	_, job := h.run(t, binding.ID, "main")

	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs/"+job.ID+"/rerun", nil)
	req.Header.Set("Authorization", "Bearer "+h.bearer)
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	jobs, _ := h.store.ListJobs(store.JobList{})
	if rec.Code != http.StatusAccepted || len(jobs) != 2 {
		t.Fatalf("rerun: %d, %d jobs", rec.Code, len(jobs))
	}
	for _, j := range jobs {
		if j.Event != store.EventManualRun {
			t.Errorf("job %s has event %q", j.ID, j.Event)
		}
	}
}

func TestCacheSettingAndClear(t *testing.T) {
	ts := newTestServer(t)
	token := ts.login(t)
	rec := ts.authed(t, token, http.MethodPut, "/api/v1/bindings",
		`{"github_app_id":`+itoa(ts.app.ID)+`,"repo":"acme/api","enabled":true,"cache":true}`)
	var out struct {
		Binding store.RepoBinding `json:"binding"`
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusOK || !out.Binding.Cache {
		t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
	}
	path := "/api/v1/bindings/" + itoa(out.Binding.ID)
	// Off and on again must not lose the setting.
	ts.authed(t, token, http.MethodPost, path+"/toggle", "")
	if b, _ := ts.store.Binding(out.Binding.ID); !b.Cache {
		t.Error("toggle turned the cache off")
	}
	if rec := ts.authed(t, token, http.MethodDelete, path+"/cache", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "cleared") {
		t.Errorf("clear: %d %s", rec.Code, rec.Body.String())
	}
}
