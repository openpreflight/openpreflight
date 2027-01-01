// SPDX-License-Identifier: Apache-2.0

package store

import (
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openpreflight/openpreflight/internal/secret"
)

// testKey is a fixture key: tests never depend on a real CI_SECRET_KEY.
const testKey = "fixture-key-for-tests-only-1234567890"

func newTestStore(t *testing.T) *Store {
	t.Helper()
	box, err := secret.New(testKey)
	if err != nil {
		t.Fatal(err)
	}
	st, err := Open(filepath.Join(t.TempDir(), "ci.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestMigrateIsIdempotent(t *testing.T) {
	box, _ := secret.New(testKey)
	path := filepath.Join(t.TempDir(), "ci.db")
	for i := 0; i < 2; i++ {
		st, err := Open(path, box)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		st.Close()
	}
}

func TestSettingsSeedAndSave(t *testing.T) {
	st := newTestStore(t)
	got, err := st.Settings()
	if err != nil {
		t.Fatal(err)
	}
	if got.DefaultCheckName != "openpreflight" || got.DefaultPipelineFile != ".ci.yml" {
		t.Fatalf("unexpected defaults: %+v", got)
	}
	if !got.SkipForkPRs {
		t.Fatal("fork PRs must be skipped by default")
	}
	got.PublicBaseURL = "https://ci.example.com"
	got.LogRetentionDays = 3
	if got.DockerOnly {
		t.Fatal("docker_only must be off until an operator turns it on")
	}
	got.DockerOnly = true
	if err := st.SaveSettings(got); err != nil {
		t.Fatal(err)
	}
	// Two first reads at boot (the pruner and a request) both find no row and
	// both seed: the loser must neither fail nor reset what was saved.
	if err := st.seedSettings(defaultSettings()); err != nil {
		t.Fatalf("second seed: %v", err)
	}
	again, err := st.Settings()
	if err != nil {
		t.Fatal(err)
	}
	if again.PublicBaseURL != "https://ci.example.com" || again.LogRetentionDays != 3 || !again.DockerOnly {
		t.Fatalf("settings did not persist: %+v", again)
	}
}

// Renaming the product must not rename a live install's Check Run. GitHub
// matches a required status check by name string, so rewriting an existing row
// would leave that repo's branch protection waiting for a check that never
// reports again. The new default applies to fresh databases only.
func TestExistingInstallKeepsItsCheckName(t *testing.T) {
	box, _ := secret.New(testKey)
	path := filepath.Join(t.TempDir(), "ci.db")

	st, err := Open(path, box)
	if err != nil {
		t.Fatal(err)
	}
	// Stand in for an install created before the rename.
	settings, err := st.Settings()
	if err != nil {
		t.Fatal(err)
	}
	settings.DefaultCheckName = "Coolify CI"
	if err := st.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	st.Close()

	// Reopen: migrations re-run and the settings row is read, not reseeded.
	again, err := Open(path, box)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	got, err := again.Settings()
	if err != nil {
		t.Fatal(err)
	}
	if got.DefaultCheckName != "Coolify CI" {
		t.Fatalf("an existing install's check name was rewritten to %q", got.DefaultCheckName)
	}
}

func TestUsersAndSessions(t *testing.T) {
	st := newTestStore(t)
	if has, _ := st.HasUsers(); has {
		t.Fatal("fresh store should have no users")
	}
	if _, err := st.CreateUser("admin", "short"); err == nil {
		t.Fatal("expected short password to be rejected")
	}
	user, err := st.CreateUser("admin", "a-long-enough-password")
	if err != nil {
		t.Fatal(err)
	}
	if has, _ := st.HasUsers(); !has {
		t.Fatal("user was not recorded")
	}
	if _, err := st.Authenticate("admin", "wrong-password-here"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong password: got %v", err)
	}
	if _, err := st.Authenticate("nobody", "a-long-enough-password"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown user: got %v", err)
	}
	if _, err := st.Authenticate("admin", "a-long-enough-password"); err != nil {
		t.Fatalf("correct password rejected: %v", err)
	}
	token, _, err := st.CreateSession(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if u, err := st.UserBySession(token); err != nil || u.ID != user.ID {
		t.Fatalf("session lookup: %v %+v", err, u)
	}
	if err := st.DeleteSession(token); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UserBySession(token); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted session still valid: %v", err)
	}
}

func TestCoolifyTokenIsEncryptedAndRedacted(t *testing.T) {
	st := newTestStore(t)
	inst, err := st.CreateCoolifyInstance(CoolifyInput{
		Name: "prod", BaseURL: "https://coolify.example.com/", APIToken: "3|supersecrettokenvalue",
	})
	if err != nil {
		t.Fatal(err)
	}
	if inst.BaseURL != "https://coolify.example.com" {
		t.Fatalf("trailing slash not trimmed: %q", inst.BaseURL)
	}
	if strings.Contains(inst.APITokenRedacted, "supersecret") {
		t.Fatalf("redacted token leaks the secret: %q", inst.APITokenRedacted)
	}
	// The stored column must not contain the plaintext.
	var stored string
	if err := st.DB().QueryRow(`SELECT api_token_enc FROM coolify_instances WHERE id = ?`, inst.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, "supersecret") {
		t.Fatal("token is stored in plaintext")
	}
	plain, err := st.DecryptCoolifyToken(inst)
	if err != nil || plain != "3|supersecrettokenvalue" {
		t.Fatalf("decrypt: %v %q", err, plain)
	}

	// An empty token on update keeps the stored one.
	updated, err := st.UpdateCoolifyInstance(inst.ID, CoolifyInput{Name: "prod-2", BaseURL: inst.BaseURL})
	if err != nil {
		t.Fatal(err)
	}
	if plain, _ := st.DecryptCoolifyToken(updated); plain != "3|supersecrettokenvalue" {
		t.Fatal("update with an empty token discarded the stored token")
	}
	if updated.Name != "prod-2" {
		t.Fatalf("name not updated: %q", updated.Name)
	}
}

func TestCoolifyTestResultResetsTeamOnTokenChange(t *testing.T) {
	st := newTestStore(t)
	inst, _ := st.CreateCoolifyInstance(CoolifyInput{Name: "a", BaseURL: "https://c.example.com", APIToken: "1|aaa"})
	if err := st.RecordCoolifyTest(inst.ID, "7", "Platform", ""); err != nil {
		t.Fatal(err)
	}
	reloaded, _ := st.CoolifyInstance(inst.ID)
	if reloaded.TeamName != "Platform" || reloaded.LastSeenAt == nil {
		t.Fatalf("test result not stored: %+v", reloaded)
	}
	// A new token may belong to a different team, so the cached label must go.
	after, err := st.UpdateCoolifyInstance(inst.ID, CoolifyInput{Name: "a", BaseURL: reloaded.BaseURL, APIToken: "2|bbb"})
	if err != nil {
		t.Fatal(err)
	}
	if after.TeamName != "" || after.TeamID != "" {
		t.Fatalf("stale team label survived a token change: %+v", after)
	}
}

func mustApp(t *testing.T, st *Store, name string) GitHubApp {
	t.Helper()
	app, err := st.CreateGitHubApp(GitHubAppInput{
		Name: name, AppID: 4242, PEM: "-----BEGIN RSA PRIVATE KEY-----\nfake\n-----END RSA PRIVATE KEY-----",
		WebhookSecret: "webhook-secret-value",
	})
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func TestGitHubAppSecretsAndSlug(t *testing.T) {
	st := newTestStore(t)
	app := mustApp(t, st, "Acme CI")
	if app.Slug != "acme-ci" {
		t.Fatalf("slug not derived: %q", app.Slug)
	}
	if strings.Contains(app.PEMRedacted, "fake") {
		t.Fatalf("redacted PEM leaks content: %q", app.PEMRedacted)
	}
	if secret, err := st.DecryptWebhookSecret(app); err != nil || secret != "webhook-secret-value" {
		t.Fatalf("webhook secret round trip: %v %q", err, secret)
	}
	if _, err := st.GitHubAppBySlug("acme-ci"); err != nil {
		t.Fatalf("lookup by slug: %v", err)
	}
	if _, err := st.CreateGitHubApp(GitHubAppInput{
		Name: "Other", Slug: "acme-ci", AppID: 1, PEM: "x", WebhookSecret: "y",
	}); err == nil {
		t.Fatal("duplicate slug must be rejected: the webhook path has to be unique")
	}
	if _, err := st.CreateGitHubApp(GitHubAppInput{Name: "No id", PEM: "x", WebhookSecret: "y"}); err == nil {
		t.Fatal("missing app_id must be rejected")
	}
}

func TestBindingUpsertAndAllowList(t *testing.T) {
	st := newTestStore(t)
	app := mustApp(t, st, "ci")

	if _, err := st.UpsertBinding(BindingInput{GitHubAppID: app.ID, Repo: "not-a-repo"}); err == nil {
		t.Fatal("repo must be owner/name")
	}
	if _, err := st.UpsertBinding(BindingInput{Repo: "o/r"}); err == nil {
		t.Fatal("a binding without an App must be rejected")
	}
	if _, err := st.UpsertBinding(BindingInput{GitHubAppID: app.ID, Repo: "o/r", PipelineFile: "../etc/passwd"}); err == nil {
		t.Fatal("pipeline file outside the repo must be rejected")
	}

	b, err := st.UpsertBinding(BindingInput{GitHubAppID: app.ID, Repo: "acme/api", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if b.ShareableLogs {
		t.Fatal("shareable logs must default to off")
	}
	// Upsert is keyed on (app, repo): a second call updates rather than adds.
	again, err := st.UpsertBinding(BindingInput{GitHubAppID: app.ID, Repo: "acme/api", Enabled: false, Branches: "main", Paths: "frontend/**"})
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != b.ID {
		t.Fatalf("upsert created a second row: %d vs %d", again.ID, b.ID)
	}
	if again.Paths != "frontend/**" {
		t.Fatalf("paths not stored: %q", again.Paths)
	}
	all, _ := st.ListBindings()
	if len(all) != 1 {
		t.Fatalf("expected 1 binding, got %d", len(all))
	}
	// Disabled is not in the allow-list.
	if _, err := st.EnabledBinding(app.ID, "acme/api"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled binding is still in the allow-list: %v", err)
	}
	st.UpsertBinding(BindingInput{GitHubAppID: app.ID, Repo: "acme/api", Enabled: true})
	if _, err := st.EnabledBinding(app.ID, "ACME/API"); err != nil {
		t.Fatalf("repo lookup should be case-insensitive: %v", err)
	}
	if _, err := st.EnabledBinding(app.ID, "someone/else"); !errors.Is(err, ErrNotFound) {
		t.Fatal("unknown repo must not resolve")
	}
}

func TestPathAllowed(t *testing.T) {
	cases := []struct {
		paths   string
		changed []string
		want    bool
	}{
		{"", []string{"anything.go"}, true},
		{"", nil, true},
		{"frontend/**", []string{"frontend/app.ts"}, true},
		{"frontend/**", []string{"frontend"}, true},
		{"frontend/**", []string{"backend/app.ts"}, false},
		{"/frontend/**", []string{"/frontend/app.ts"}, true},
		{"*.md", []string{"README.md"}, true},
		{"docs/*.md", []string{"docs/guide.md"}, true},
		{"docs/*.md", []string{"docs/a/guide.md"}, false},
		{"packages/api/**", []string{"packages/api/main.go"}, true},
		{"frontend/**, packages/api/**", []string{"packages/api/x.go"}, true},
		{"frontend/**", []string{"old.ts", "frontend/new.ts"}, true},
		{"frontend/**", []string{"lib/old.ts"}, false},
		{"frontend/**", nil, false},
		{"frontend/**", []string{}, false},
	}
	for _, c := range cases {
		b := RepoBinding{Paths: c.paths}
		if got := b.PathAllowed(c.changed); got != c.want {
			t.Errorf("paths %q vs %v: got %v want %v", c.paths, c.changed, got, c.want)
		}
	}
}

func TestBranchAllowed(t *testing.T) {
	cases := []struct {
		list, branch string
		want         bool
	}{
		{"", "anything", true},
		{"main", "main", true},
		{"main", "develop", false},
		{"main, release/*", "release/2026-01", true},
		{"main\nrelease/*", "release/x", true},
		{"release/*", "releases/x", false},
		{"main", "refs/heads/main", true},
		{"main", "", false},
	}
	for _, c := range cases {
		b := RepoBinding{Branches: c.list}
		if got := b.BranchAllowed(c.branch); got != c.want {
			t.Errorf("branches %q vs %q: got %v want %v", c.list, c.branch, got, c.want)
		}
	}
}

func TestJobLifecycleAndDeliveryDedup(t *testing.T) {
	st := newTestStore(t)
	app := mustApp(t, st, "ci")
	binding, _ := st.UpsertBinding(BindingInput{GitHubAppID: app.ID, Repo: "o/r", Enabled: true})

	job, err := st.EnqueueJob(JobInput{
		BindingID: binding.ID, GitHubAppID: app.ID, Repo: "o/r", SHA: "deadbeef",
		Ref: "main", Event: "check_suite.requested", DeliveryID: "delivery-1", InstallationID: 99,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(job.ID) != 36 {
		t.Fatalf("job id should be a uuid, got %q", job.ID)
	}
	if job.Status != JobQueued {
		t.Fatalf("new job status %q", job.Status)
	}

	// Queued: the delivery is in flight, so a redelivery is a no-op.
	if _, err := st.InFlightJobForDelivery("delivery-1"); err != nil {
		t.Fatalf("queued job should hold its delivery: %v", err)
	}
	claimed, err := st.ClaimNextJob()
	if err != nil || claimed.ID != job.ID {
		t.Fatalf("claim: %v %+v", err, claimed)
	}
	if claimed.StartedAt == nil {
		t.Fatal("claim must set started_at")
	}
	if _, err := st.ClaimNextJob(); !errors.Is(err, ErrNotFound) {
		t.Fatal("a claimed job must not be claimable twice")
	}
	// Running: still in flight.
	if _, err := st.InFlightJobForDelivery("delivery-1"); err != nil {
		t.Fatalf("running job should hold its delivery: %v", err)
	}
	if err := st.FinishJob(job.ID, JobSuccess, "success", `[{"name":"test"}]`, ""); err != nil {
		t.Fatal(err)
	}
	// Completed: GitHub's Redeliver must be able to start a new job.
	if _, err := st.InFlightJobForDelivery("delivery-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a completed job must release its delivery id: %v", err)
	}
	done, _ := st.Job(job.ID)
	if done.Status != JobSuccess || done.FinishedAt == nil || done.Duration() <= 0 {
		t.Fatalf("finished job: %+v", done)
	}
}

func TestListJobsFiltersByRepoAndStatus(t *testing.T) {
	st := newTestStore(t)
	app := mustApp(t, st, "ci")
	a, err := st.EnqueueJob(JobInput{GitHubAppID: app.ID, Repo: "acme/api", SHA: "aaa"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.EnqueueJob(JobInput{GitHubAppID: app.ID, Repo: "acme/web", SHA: "bbb"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.FinishJob(b.ID, JobFailure, "failure", "[]", ""); err != nil {
		t.Fatal(err)
	}

	got, err := st.ListJobs(JobList{Repo: "acme/api"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != a.ID {
		t.Fatalf("repo filter: %+v", got)
	}

	failed, err := st.ListJobs(JobList{Status: JobFailure})
	if err != nil {
		t.Fatal(err)
	}
	if len(failed) != 1 || failed[0].ID != b.ID {
		t.Fatalf("status filter: %+v", failed)
	}

	none, err := st.ListJobs(JobList{Repo: "acme/api", Status: JobFailure})
	if err != nil || len(none) != 0 {
		t.Fatalf("combined filter: %v %+v", err, none)
	}

	page, err := st.ListJobs(JobList{Limit: 1, Offset: 1})
	if err != nil || len(page) != 1 {
		t.Fatalf("offset: %v %+v", err, page)
	}
}

func TestListJobsRejectsUnknownStatus(t *testing.T) {
	st := newTestStore(t)
	_, err := st.ListJobs(JobList{Status: "nope"})
	if !errors.Is(err, ErrInvalidJobStatus) {
		t.Fatalf("unknown status: %v", err)
	}
}

func TestCountAndListInFlight(t *testing.T) {
	st := newTestStore(t)
	app := mustApp(t, st, "ci")
	queued, _ := st.EnqueueJob(JobInput{GitHubAppID: app.ID, Repo: "o/r", SHA: "aaa"})
	running, _ := st.EnqueueJob(JobInput{GitHubAppID: app.ID, Repo: "o/s", SHA: "bbb"})
	st.ClaimNextJob() // claims oldest queued
	done, _ := st.EnqueueJob(JobInput{GitHubAppID: app.ID, Repo: "o/t", SHA: "ccc"})
	st.FinishJob(done.ID, JobSuccess, "success", "[]", "")

	n, err := st.CountInFlight()
	if err != nil || n != 2 {
		t.Fatalf("count: %v n=%d", err, n)
	}
	list, err := st.ListInFlight()
	if err != nil || len(list) != 2 {
		t.Fatalf("list: %v n=%d", err, len(list))
	}
	ids := map[string]bool{queued.ID: false, running.ID: false}
	for _, j := range list {
		ids[j.ID] = true
	}
	if !ids[queued.ID] || !ids[running.ID] {
		t.Fatalf("in-flight ids: %+v", list)
	}
}

func TestRequeueStaleJobs(t *testing.T) {
	st := newTestStore(t)
	app := mustApp(t, st, "ci")
	job, _ := st.EnqueueJob(JobInput{GitHubAppID: app.ID, Repo: "o/r", SHA: "abc"})
	st.ClaimNextJob()
	n, err := st.RequeueStaleJobs()
	if err != nil || n != 1 {
		t.Fatalf("requeue: %v n=%d", err, n)
	}
	reloaded, _ := st.Job(job.ID)
	if reloaded.Status != JobQueued || reloaded.StartedAt != nil {
		t.Fatalf("interrupted job was not requeued: %+v", reloaded)
	}
}

func TestInFlightJobsForRef(t *testing.T) {
	st := newTestStore(t)
	app := mustApp(t, st, "ci")
	a, _ := st.EnqueueJob(JobInput{GitHubAppID: app.ID, Repo: "o/r", SHA: "aaa", Ref: "main"})
	st.EnqueueJob(JobInput{GitHubAppID: app.ID, Repo: "o/r", SHA: "bbb", Ref: "other"})
	jobs, err := st.InFlightJobsForRef("o/r", "main")
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].ID != a.ID {
		t.Fatalf("expected only the main job, got %+v", jobs)
	}
	st.FinishJob(a.ID, JobSuccess, "success", "[]", "")
	jobs, _ = st.InFlightJobsForRef("o/r", "main")
	if len(jobs) != 0 {
		t.Fatal("finished jobs are not in flight")
	}
}

func TestInFlightJobForSuite(t *testing.T) {
	st := newTestStore(t)
	app := mustApp(t, st, "ci")
	other := mustApp(t, st, "ci-two")

	a, _ := st.EnqueueJob(JobInput{GitHubAppID: app.ID, Repo: "o/r", SHA: "aaa", Ref: "main"})
	// Same commit, different ref: still the same suite. This is the duplicate
	// InFlightJobsForRef cannot see.
	got, err := st.InFlightJobForSuite(app.ID, "o/r", "aaa")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != a.ID {
		t.Fatalf("expected %s, got %s", a.ID, got.ID)
	}

	// A different commit, repo or App is a different suite.
	for _, c := range []struct {
		name      string
		appID     int64
		repo, sha string
	}{
		{"other sha", app.ID, "o/r", "bbb"},
		{"other repo", app.ID, "o/other", "aaa"},
		{"other app", other.ID, "o/r", "aaa"},
	} {
		if _, err := st.InFlightJobForSuite(c.appID, c.repo, c.sha); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s should not match: %v", c.name, err)
		}
	}

	// An empty repo or sha must not match every row.
	if _, err := st.InFlightJobForSuite(app.ID, "", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("empty key should not match: %v", err)
	}

	st.FinishJob(a.ID, JobSuccess, "success", "[]", "")
	if _, err := st.InFlightJobForSuite(app.ID, "o/r", "aaa"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a finished job is not in flight: %v", err)
	}
}

// The suite id round-trips onto the job row. It is recorded for traceability,
// so a zero value must also be preserved rather than rejected.
func TestEnqueueJobRecordsCheckSuiteID(t *testing.T) {
	st := newTestStore(t)
	app := mustApp(t, st, "ci")
	withID, err := st.EnqueueJob(JobInput{GitHubAppID: app.ID, Repo: "o/r", SHA: "aaa", CheckSuiteID: 5150})
	if err != nil {
		t.Fatal(err)
	}
	if withID.CheckSuiteID != 5150 {
		t.Fatalf("suite id not stored: %d", withID.CheckSuiteID)
	}
	reloaded, err := st.Job(withID.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.CheckSuiteID != 5150 {
		t.Fatalf("suite id not reloaded: %d", reloaded.CheckSuiteID)
	}
	none, err := st.EnqueueJob(JobInput{GitHubAppID: app.ID, Repo: "o/r", SHA: "bbb"})
	if err != nil {
		t.Fatal(err)
	}
	if none.CheckSuiteID != 0 {
		t.Fatalf("a job with no suite id should store zero: %d", none.CheckSuiteID)
	}
}

func TestPruneJobsRespectsInFlight(t *testing.T) {
	st := newTestStore(t)
	app := mustApp(t, st, "ci")
	old, _ := st.EnqueueJob(JobInput{GitHubAppID: app.ID, Repo: "o/r", SHA: "old", DeliveryID: "d-old"})
	st.FinishJob(old.ID, JobSuccess, "success", "[]", "")
	running, _ := st.EnqueueJob(JobInput{GitHubAppID: app.ID, Repo: "o/r", SHA: "new"})

	if err := st.RecordDelivery(Delivery{ID: "d-old", GitHubAppID: app.ID, Outcome: DeliveryQueued, JobID: old.ID}); err != nil {
		t.Fatal(err)
	}

	// Backdate the finished job past the retention window.
	past := formatTime(time.Now().UTC().Add(-48 * time.Hour))
	if _, err := st.DB().Exec(`UPDATE jobs SET created_at = ? WHERE id = ?`, past, old.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE deliveries SET received_at = ? WHERE delivery_id = 'd-old'`, past); err != nil {
		t.Fatal(err)
	}
	ids, err := st.PruneJobs(24 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != old.ID {
		t.Fatalf("expected the old job pruned, got %v", ids)
	}
	if _, err := st.Job(old.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("pruned job still present")
	}
	if _, err := st.Job(running.ID); err != nil {
		t.Fatal("a queued job must never be pruned")
	}
	var deliveries int
	st.DB().QueryRow(`SELECT count(*) FROM deliveries WHERE delivery_id = 'd-old'`).Scan(&deliveries)
	if deliveries != 0 {
		t.Fatal("old delivery row was not pruned")
	}
}

func TestDeletingAppRemovesBindings(t *testing.T) {
	st := newTestStore(t)
	app := mustApp(t, st, "ci")
	st.UpsertBinding(BindingInput{GitHubAppID: app.ID, Repo: "o/r", Enabled: true})
	if err := st.DeleteGitHubApp(app.ID); err != nil {
		t.Fatal(err)
	}
	all, _ := st.ListBindings()
	if len(all) != 0 {
		t.Fatalf("bindings outlived their App: %+v", all)
	}
}

func TestDeletingCoolifyKeepsBinding(t *testing.T) {
	st := newTestStore(t)
	app := mustApp(t, st, "ci")
	inst, _ := st.CreateCoolifyInstance(CoolifyInput{Name: "c", BaseURL: "https://c.example.com", APIToken: "1|x"})
	b, err := st.UpsertBinding(BindingInput{GitHubAppID: app.ID, Repo: "o/r", CoolifyInstanceID: inst.ID, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteCoolifyInstance(inst.ID); err != nil {
		t.Fatal(err)
	}
	// The Coolify row is inventory, not a dependency of running a check.
	reloaded, err := st.Binding(b.ID)
	if err != nil {
		t.Fatalf("binding disappeared with its Coolify row: %v", err)
	}
	if reloaded.CoolifyInstanceID != 0 {
		t.Fatalf("dangling coolify reference: %d", reloaded.CoolifyInstanceID)
	}
}

// setSessionTimes rewrites a session row so the tests can stand where a clock
// would otherwise have to be injected.
func setSessionTimes(t *testing.T, st *Store, token string, created, expires time.Time) {
	t.Helper()
	if _, err := st.db.Exec(`UPDATE sessions SET created_at = ?, expires_at = ? WHERE token = ?`,
		formatTime(created), formatTime(expires), hashToken(token)); err != nil {
		t.Fatal(err)
	}
}

func sessionExpiry(t *testing.T, st *Store, token string) time.Time {
	t.Helper()
	var s string
	if err := st.db.QueryRow(`SELECT expires_at FROM sessions WHERE token = ?`, hashToken(token)).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return parseTime(s)
}

// TestSessionTokenIsNotStoredInTheClear: what a copy of ci.db yields must not
// sign anyone in.
func TestSessionTokenIsNotStoredInTheClear(t *testing.T) {
	st := newTestStore(t)
	user, err := st.CreateUser("admin", "a-long-enough-password")
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := st.CreateSession(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := st.db.QueryRow(`SELECT token FROM sessions`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == token {
		t.Fatal("the sessions table holds the raw token")
	}
	if _, err := st.UserBySession(stored); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the stored value authenticates: %v", err)
	}
	if _, err := st.UserBySession(token); err != nil {
		t.Fatalf("the issued token no longer authenticates: %v", err)
	}
	if err := st.DeleteSession(token); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UserBySession(token); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a deleted session still authenticates: %v", err)
	}
}

func TestSessionExpiresWhenIdle(t *testing.T) {
	st := newTestStore(t)
	user, err := st.CreateUser("admin", "a-long-enough-password")
	if err != nil {
		t.Fatal(err)
	}
	token, expires, err := st.CreateSession(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Until(expires); d > SessionIdleTTL+time.Minute {
		t.Fatalf("a new session lasts %s, longer than the idle window %s", d, SessionIdleTTL)
	}
	now := time.Now().UTC()
	setSessionTimes(t, st, token, now.Add(-2*SessionIdleTTL), now.Add(-time.Minute))
	if _, err := st.UserBySession(token); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an idle session still authenticates: %v", err)
	}
	var n int
	st.db.QueryRow(`SELECT count(*) FROM sessions WHERE token = ?`, hashToken(token)).Scan(&n)
	if n != 0 {
		t.Fatal("the expired session row was left behind")
	}
}

func TestSessionSlidesForwardButNotPastTheCeiling(t *testing.T) {
	st := newTestStore(t)
	user, err := st.CreateUser("admin", "a-long-enough-password")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()

	// Nearly idle, but the session is young: the window moves a full step out.
	active, _, err := st.CreateSession(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	setSessionTimes(t, st, active, now.Add(-time.Hour), now.Add(time.Hour))
	if _, err := st.UserBySession(active); err != nil {
		t.Fatalf("an in-use session was rejected: %v", err)
	}
	if got := sessionExpiry(t, st, active); got.Before(now.Add(SessionIdleTTL - time.Minute)) {
		t.Fatalf("the idle window did not slide forward: expires %s", got)
	}

	// Same, but the ceiling is two hours away: the slide must stop there.
	old, _, err := st.CreateSession(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	created := now.Add(-SessionMaxTTL).Add(2 * time.Hour)
	setSessionTimes(t, st, old, created, now.Add(time.Hour))
	if _, err := st.UserBySession(old); err != nil {
		t.Fatalf("a session inside the ceiling was rejected: %v", err)
	}
	if got := sessionExpiry(t, st, old); got.After(created.Add(SessionMaxTTL).Add(time.Minute)) {
		t.Fatalf("the slide went past the absolute ceiling: expires %s", got)
	}
}

func TestSessionDiesAtTheCeilingHoweverActive(t *testing.T) {
	st := newTestStore(t)
	user, err := st.CreateUser("admin", "a-long-enough-password")
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := st.CreateSession(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	// Kept alive right up to the ceiling, and a day past it. The stored idle
	// deadline is still in the future; only created_at says it is over.
	setSessionTimes(t, st, token, now.Add(-SessionMaxTTL-24*time.Hour), now.Add(SessionIdleTTL))
	if _, err := st.UserBySession(token); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a session past the absolute ceiling still authenticates: %v", err)
	}
}

func TestLegacyLongSessionIsPulledBackOntoTheIdleWindow(t *testing.T) {
	st := newTestStore(t)
	user, err := st.CreateUser("admin", "a-long-enough-password")
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := st.CreateSession(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	// What the old flat 14-day TTL wrote. It is still valid, and using it must
	// shorten it rather than leave a fortnight-long credential in place.
	setSessionTimes(t, st, token, now.Add(-time.Hour), now.Add(14*24*time.Hour))
	if _, err := st.UserBySession(token); err != nil {
		t.Fatalf("a legacy session was rejected: %v", err)
	}
	if got := sessionExpiry(t, st, token); got.After(now.Add(SessionIdleTTL + time.Minute)) {
		t.Fatalf("a legacy 14-day session kept its deadline: expires %s", got)
	}
}

func TestSetPasswordRevokesEverySession(t *testing.T) {
	st := newTestStore(t)
	user, err := st.CreateUser("admin", "a-long-enough-password")
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := st.CreateSession(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := st.CreateSession(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetPassword(user.ID, "another-long-password"); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{a, b} {
		if _, err := st.UserBySession(token); !errors.Is(err, ErrNotFound) {
			t.Fatalf("a session outlived the password it was issued under: %v", err)
		}
	}
}

func TestNewJobIDIsAVersion4UUID(t *testing.T) {
	// The id is the unguessable half of a shareable /runs/{id} link, and it is
	// generated by hand rather than by a library (see NewJobID). The shape and
	// the version and variant bits are therefore ours to check.
	seen := map[string]bool{}
	for range 1000 {
		id := NewJobID()
		if len(id) != 36 {
			t.Fatalf("not a uuid: %q", id)
		}
		parts := strings.Split(id, "-")
		if len(parts) != 5 ||
			len(parts[0]) != 8 || len(parts[1]) != 4 || len(parts[2]) != 4 ||
			len(parts[3]) != 4 || len(parts[4]) != 12 {
			t.Fatalf("wrong group layout: %q", id)
		}
		if _, err := hex.DecodeString(strings.ReplaceAll(id, "-", "")); err != nil {
			t.Fatalf("not hex: %q", id)
		}
		if parts[2][0] != '4' {
			t.Fatalf("version nibble is %q, want 4: %s", parts[2][0], id)
		}
		if !strings.ContainsRune("89ab", rune(parts[3][0])) {
			t.Fatalf("variant nibble is %q, want one of 8/9/a/b: %s", parts[3][0], id)
		}
		if seen[id] {
			t.Fatalf("duplicate id in 1000 draws: %s", id)
		}
		seen[id] = true
	}
}

func TestBackupCopiesAnOpenDatabase(t *testing.T) {
	st := newTestStore(t)
	app := mustApp(t, st, "ci")
	job, err := st.EnqueueJob(JobInput{GitHubAppID: app.ID, Repo: "acme/api", SHA: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "backup.db")
	if err := st.Backup(dest); err != nil {
		t.Fatal(err)
	}
	if err := st.Backup(dest); err == nil {
		t.Fatal("a second backup over an existing file should fail, not overwrite it")
	}
	box, _ := secret.New(testKey)
	restored, err := Open(dest, box)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if got, err := restored.Job(job.ID); err != nil || got.SHA != "abc" {
		t.Fatalf("job in backup: %+v %v", got, err)
	}
}

func TestDailyJobCounts(t *testing.T) {
	st := newTestStore(t)
	app := mustApp(t, st, "ci")
	day := time.Now().UTC().YearDay()
	for _, status := range []string{JobSuccess, JobSuccess, JobFailure, JobSkipped, ""} {
		j, err := st.EnqueueJob(JobInput{GitHubAppID: app.ID, Repo: "acme/api", SHA: "a"})
		if err != nil {
			t.Fatal(err)
		}
		if status != "" {
			if err := st.FinishJob(j.ID, status, status, "[]", ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	days, err := st.DailyJobCounts(14, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if time.Now().UTC().YearDay() != day {
		t.Skip("crossed UTC midnight while creating jobs")
	}
	if len(days) != 14 {
		t.Fatalf("got %d days, want 14", len(days))
	}
	today := days[13]
	if today.Passed != 2 || today.Failed != 1 || today.Other != 1 {
		t.Fatalf("today = %+v, want 2 passed, 1 failed, 1 other (queued not counted)", today)
	}
	if days[0].Passed+days[0].Failed+days[0].Other != 0 {
		t.Fatalf("13 days ago should be empty: %+v", days[0])
	}
}

func TestCountJobsIgnoresLimitAndOffset(t *testing.T) {
	st := newTestStore(t)
	app := mustApp(t, st, "ci")
	for i := 0; i < 3; i++ {
		if _, err := st.EnqueueJob(JobInput{GitHubAppID: app.ID, Repo: "acme/api", SHA: "a"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.EnqueueJob(JobInput{GitHubAppID: app.ID, Repo: "acme/web", SHA: "b"}); err != nil {
		t.Fatal(err)
	}
	n, err := st.CountJobs(JobList{Repo: "acme/api", Limit: 1, Offset: 2})
	if err != nil || n != 3 {
		t.Fatalf("CountJobs = %d, %v; want 3", n, err)
	}
	if n, _ := st.CountJobs(JobList{}); n != 4 {
		t.Fatalf("CountJobs all = %d, want 4", n)
	}
}

// A database from before the fix has re-runs of fork jobs on record as trusted.
func TestMigrationRestoresForkOnOldReruns(t *testing.T) {
	st := newTestStore(t)
	add := func(sha, event string, fork bool, pull int) string {
		t.Helper()
		j, err := st.EnqueueJob(JobInput{GitHubAppID: 1, Repo: "acme/api", SHA: sha, Event: event, IsFork: fork, PullNumber: pull})
		if err != nil {
			t.Fatal(err)
		}
		return j.ID
	}
	add("aaa", "check_suite.requested", true, 7)
	forkRerun := add("aaa", "manual.rerun", false, 0)
	add("bbb", "check_suite.requested", false, 0)
	ownRerun := add("bbb", "manual.rerun", false, 0)

	for _, m := range migrations {
		if m.name == "0011_rerun_keeps_fork" {
			if _, err := st.DB().Exec(m.stmt); err != nil {
				t.Fatal(err)
			}
		}
	}
	if j, _ := st.Job(forkRerun); !j.IsFork || j.PullNumber != 7 {
		t.Errorf("fork re-run: is_fork %v pull %d", j.IsFork, j.PullNumber)
	}
	if j, _ := st.Job(ownRerun); j.IsFork {
		t.Error("a re-run of the repository's own commit became a fork")
	}
}

// A job that takes the server down with it must not do so on every start.
func TestRequeueGivesUpOnAJobThatKeepsBeingInterrupted(t *testing.T) {
	st := newTestStore(t)
	app := mustApp(t, st, "ci")
	job, err := st.EnqueueJob(JobInput{GitHubAppID: app.ID, Repo: "o/r", SHA: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{InterruptedOnce, InterruptedTwice, InterruptedTooOften, InterruptedTooOften} {
		if _, err := st.ClaimNextJob(); err != nil {
			t.Fatal(err)
		}
		if _, err := st.RequeueStaleJobs(); err != nil {
			t.Fatal(err)
		}
		if got, _ := st.Job(job.ID); got.Error != want || got.Status != JobQueued {
			t.Fatalf("status %q error %q, want %q", got.Status, got.Error, want)
		}
	}
	// A job that ends normally leaves no trace of the restarts.
	if err := st.FinishJob(job.ID, JobSuccess, "success", "[]", ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Job(job.ID); got.Error != "" {
		t.Fatalf("error %q after success", got.Error)
	}
}
