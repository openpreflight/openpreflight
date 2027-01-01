// SPDX-License-Identifier: Apache-2.0

package store

import "time"

// Settings holds the global defaults. Precedence at run time is
// binding → github app → these.
type Settings struct {
	PublicBaseURL         string `json:"public_base_url"`
	DefaultCheckName      string `json:"default_check_name"`
	DefaultPipelineFile   string `json:"default_pipeline_file"`
	DefaultTimeoutSeconds int    `json:"default_timeout_seconds"`
	MaxConcurrentJobs     int    `json:"max_concurrent_jobs"`
	MaxLogBytes           int64  `json:"max_log_bytes"`
	MaxWorkspaceBytes     int64  `json:"max_workspace_bytes"`
	LogRetentionDays      int    `json:"log_retention_days"`
	SkipForkPRs           bool   `json:"skip_fork_prs"`
	DefaultRuntime        string `json:"default_runtime"`
	// DockerOnly keeps every job off this host: one with no runtime: gets
	// DefaultRuntime, and fails if that is empty or Docker is not reachable.
	DockerOnly bool `json:"docker_only"`
	// What one Docker job may use; 0 is no limit. A job that runs as a process
	// on the host has no limits.
	JobMemoryMB  int     `json:"job_memory_mb"`
	JobCPUs      float64 `json:"job_cpus"`
	JobPidsLimit int     `json:"job_pids_limit"`
	// RepoCacheMB is how large one repository's cache may grow. 0 is no limit.
	RepoCacheMB int `json:"repo_cache_mb"`
}

// User is a configurator admin. v1 has exactly one.
type User struct {
	ID        int64     `json:"id"`
	Username  string    `json:"username"`
	CreatedAt time.Time `json:"created_at"`

	passwordHash string
}

// CoolifyInstance is one (base URL, team token) pair — not a whole host. The
// token is team-scoped, so a second team on the same host is a second row.
type CoolifyInstance struct {
	ID                 int64      `json:"id"`
	Name               string     `json:"name"`
	BaseURL            string     `json:"base_url"`
	TeamID             string     `json:"team_id"`
	TeamName           string     `json:"team_name"`
	DefaultServerUUID  string     `json:"default_server_uuid"`
	DefaultProjectUUID string     `json:"default_project_uuid"`
	LastSeenAt         *time.Time `json:"last_seen_at"`
	LastError          string     `json:"last_error"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`

	// APITokenRedacted is safe to serialise; the plaintext never leaves the
	// store except through DecryptAPIToken.
	APITokenRedacted string `json:"api_token"`

	apiTokenEnc string
}

// GitHubApp is our CI App: webhook receiver, Check Run author, clone credential.
type GitHubApp struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	Slug       string     `json:"slug"`
	AppID      int64      `json:"app_id"`
	APIURL     string     `json:"api_url"`
	CheckName  string     `json:"check_name"`
	LastSeenAt *time.Time `json:"last_seen_at"`
	LastError  string     `json:"last_error"`
	// OwnerOrg is the owning organization's login, or '' for a personal account.
	OwnerOrg  string    `json:"owner_org"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	PEMRedacted           string `json:"pem"`
	WebhookSecretRedacted string `json:"webhook_secret"`

	pemEnc           string
	webhookSecretEnc string
}

// RepoBinding is the allow-list entry for one repo. The worker runs nothing
// that does not have an enabled binding.
type RepoBinding struct {
	ID                int64  `json:"id"`
	GitHubAppID       int64  `json:"github_app_id"`
	CoolifyInstanceID int64  `json:"coolify_instance_id"`
	Repo              string `json:"repo"`
	Enabled           bool   `json:"enabled"`
	Branches          string `json:"branches"`
	Paths             string `json:"paths"`
	CheckName         string `json:"check_name"`
	PipelineFile      string `json:"pipeline_file"`
	TimeoutSeconds    int    `json:"timeout_seconds"`
	InstallCmd        string `json:"install_cmd"`
	TestCmd           string `json:"test_cmd"`
	BuildCmd          string `json:"build_cmd"`
	ShareableLogs     bool   `json:"shareable_logs"`
	OnEmptyPipeline   string `json:"on_empty_pipeline"`
	// Cache keeps what package managers download between this repo's jobs.
	Cache     bool      `json:"cache"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// on_empty_pipeline values. A pipeline that resolves to no steps is usually a
// configuration mistake, but it is a legitimate intention for a repo that is
// only sometimes checkable, so the operator chooses.
const (
	OnEmptyPipelineSkip = "skip"
	OnEmptyPipelineFail = "fail"
)

// Skip reasons recorded on a job. These separate cases that all concluded
// `skipped` with no way to tell them apart, and the fork cases used to produce
// no Check Run at all.
const (
	SkipReasonPathFilter    = "path_filter"
	SkipReasonNoPipeline    = "no_pipeline"
	SkipReasonForkDisabled  = "fork_disabled"
	SkipReasonForkNoDocker  = "fork_no_docker"
	SkipReasonForkNoRuntime = "fork_no_runtime"
)

// Events of a job that a person started here. Every other event is GitHub's own
// name and action, such as check_suite.requested.
const (
	EventManualRerun = "manual.rerun"
	EventManualRun   = "manual.run"
)

// Job statuses. queued/in_progress are the in-flight set used for delivery
// dedup; the rest are terminal.
const (
	JobQueued     = "queued"
	JobInProgress = "in_progress"
	JobSuccess    = "success"
	JobFailure    = "failure"
	JobSkipped    = "skipped"
	JobCancelled  = "cancelled"
	JobError      = "error"
)

// JobStatuses is the closed set of job status values, in the order the Jobs
// filter form lists them.
var JobStatuses = []string{
	JobQueued, JobInProgress, JobSuccess, JobFailure, JobSkipped, JobCancelled, JobError,
}

// ValidJobStatus reports whether s is one of the Job* constants. The empty
// string is not a status; ListJobs treats it as "all".
func ValidJobStatus(s string) bool {
	switch s {
	case JobQueued, JobInProgress, JobSuccess, JobFailure, JobSkipped, JobCancelled, JobError:
		return true
	}
	return false
}

// Job is one pipeline run against one SHA.
type Job struct {
	ID             string     `json:"id"`
	BindingID      int64      `json:"binding_id"`
	GitHubAppID    int64      `json:"github_app_id"`
	Repo           string     `json:"repo"`
	SHA            string     `json:"sha"`
	BaseSHA        string     `json:"base_sha"`
	Ref            string     `json:"ref"`
	Event          string     `json:"event"`
	DeliveryID     string     `json:"delivery_id"`
	InstallationID int64      `json:"installation_id"`
	CheckSuiteID   int64      `json:"check_suite_id"`
	CheckRunID     int64      `json:"check_run_id"`
	CheckName      string     `json:"check_name"`
	Status         string     `json:"status"`
	Conclusion     string     `json:"conclusion"`
	StepsJSON      string     `json:"steps"`
	Error          string     `json:"error"`
	LogBytes       int64      `json:"log_bytes"`
	ShareableLogs  bool       `json:"shareable_logs"`
	IsFork         bool       `json:"is_fork"`
	PullNumber     int        `json:"pull_number"`
	SkipReason     string     `json:"skip_reason"`
	Runtime        string     `json:"runtime"`
	PlanSource     string     `json:"plan_source"`
	PlanOrigins    string     `json:"plan_origins"`
	CreatedAt      time.Time  `json:"created_at"`
	StartedAt      *time.Time `json:"started_at"`
	FinishedAt     *time.Time `json:"finished_at"`
}

// InFlight reports whether the job still holds its delivery id.
func (j Job) InFlight() bool { return j.Status == JobQueued || j.Status == JobInProgress }

// Duration is the wall time of a finished job, or the elapsed time so far. It is
// unrounded: the view decides how to render it.
func (j Job) Duration() time.Duration {
	if j.StartedAt == nil {
		return 0
	}
	end := time.Now().UTC()
	if j.FinishedAt != nil {
		end = *j.FinishedAt
	}
	return end.Sub(*j.StartedAt)
}
