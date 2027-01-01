// SPDX-License-Identifier: Apache-2.0

package store

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

const jobCols = `id, COALESCE(binding_id, 0), github_app_id, repo, sha, ref, event, delivery_id,
	installation_id, check_suite_id, check_run_id, check_name, status, conclusion, steps_json, error,
	log_bytes, shareable_logs, is_fork, pull_number, skip_reason, runtime, plan_source,
	plan_origins, base_sha, created_at, started_at, finished_at`

func scanJob(sc interface{ Scan(...any) error }) (Job, error) {
	var (
		j                 Job
		shared, isFork    int
		pullNumber        int
		created           string
		started, finished sql.NullString
	)
	if err := sc.Scan(&j.ID, &j.BindingID, &j.GitHubAppID, &j.Repo, &j.SHA, &j.Ref, &j.Event,
		&j.DeliveryID, &j.InstallationID, &j.CheckSuiteID, &j.CheckRunID, &j.CheckName, &j.Status, &j.Conclusion,
		&j.StepsJSON, &j.Error, &j.LogBytes, &shared, &isFork, &pullNumber, &j.SkipReason,
		&j.Runtime, &j.PlanSource, &j.PlanOrigins, &j.BaseSHA, &created, &started, &finished); err != nil {
		return Job{}, err
	}
	j.ShareableLogs = shared != 0
	j.IsFork = isFork != 0
	j.PullNumber = pullNumber
	j.CreatedAt = parseTime(created)
	j.StartedAt = parseTimePtr(started)
	j.FinishedAt = parseTimePtr(finished)
	return j, nil
}

// NewJobID returns a random UUIDv4 string. Job ids are never sequential: they
// are the unguessable part of a shareable /runs/{id} link.
//
// This formats the twelve lines by hand rather than calling github.com/google/uuid,
// which is already in the module graph as an indirect dependency. That is
// deliberate, not an oversight:
//
//   - The whole of what we want from a UUID library is here. There is no
//     parsing, no validating, no v1/v5/v7, no comparison, no text
//     unmarshalling — one generator whose output is stored and compared as an
//     opaque string.
//   - Indirect and direct are different commitments. google/uuid is in the
//     graph because modernc.org/sqlite's libc needs it, not because we asked
//     for it; it can leave whenever that chain changes. A direct dependency is
//     ours to audit, upgrade and keep for the lifetime of the project. The
//     binary and its supply chain are the product here, so the bar for adding a
//     name to the direct require block is higher than "it would save twelve
//     lines".
//   - Correctness is checkable by reading it. RFC 4122 §4.4 is 16 random bytes
//     with the version nibble set to 4 and the variant bits to 10; both are
//     below, and TestNewJobIDIsAVersion4UUID covers them. There is no subtlety
//     here for a library to get right on our behalf.
//
// What would change the decision: needing to parse or validate ids, wanting
// UUIDv7 so job ids sort by time, or callers beyond the two here (a job id and
// a throwaway resolve workspace name). At that point take the dependency rather
// than growing this function. See ADR 006.
//
// Note the panic: crypto/rand is the only source, and a predictable id is a
// disclosed log, so failing loudly beats degrading to math/rand.
func NewJobID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand does not fail in practice; a panic here beats issuing a
		// predictable id that ends up in a shareable log URL.
		panic("store: crypto/rand failed: " + err.Error())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// JobInput is what the webhook handler knows at enqueue time.
type JobInput struct {
	BindingID   int64
	GitHubAppID int64
	Repo        string
	SHA         string
	// BaseSHA starts the range the path filter reads; "" means the head commit only.
	BaseSHA        string
	Ref            string
	Event          string
	DeliveryID     string
	InstallationID int64
	CheckSuiteID   int64
	CheckName      string
	ShareableLogs  bool
	IsFork         bool
	PullNumber     int
	// SkipReason, when set, means the webhook already decided this job cannot
	// run. The runner still opens and completes a Check Run so a required check
	// resolves instead of hanging; it does not clone or run a pipeline.
	SkipReason string
}

// EnqueueJob inserts a queued job and returns it.
func (s *Store) EnqueueJob(in JobInput) (Job, error) {
	if in.Repo == "" || in.SHA == "" {
		return Job{}, errors.New("store: job needs repo and sha")
	}
	id := NewJobID()
	_, err := s.db.Exec(`INSERT INTO jobs (id, binding_id, github_app_id, repo, sha, ref, event,
		delivery_id, installation_id, check_suite_id, check_name, status, shareable_logs, is_fork,
		pull_number, skip_reason, base_sha, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, nullInt64(in.BindingID), in.GitHubAppID, in.Repo, in.SHA, in.Ref, in.Event,
		in.DeliveryID, in.InstallationID, in.CheckSuiteID, in.CheckName, JobQueued,
		boolInt(in.ShareableLogs), boolInt(in.IsFork), in.PullNumber, in.SkipReason, in.BaseSHA, formatTime(now()))
	if err != nil {
		return Job{}, fmt.Errorf("store: enqueue job: %w", err)
	}
	if in.DeliveryID != "" {
		// Remember which job a delivery produced so a Redeliver while that job
		// is still running is a no-op, and after it finishes is a new job.
		if _, err := s.db.Exec(`INSERT INTO deliveries (delivery_id, github_app_id, event, action, job_id, received_at)
			VALUES (?, ?, ?, '', ?, ?)
			ON CONFLICT (delivery_id) DO UPDATE SET job_id = excluded.job_id, received_at = excluded.received_at`,
			in.DeliveryID, in.GitHubAppID, in.Event, id, formatTime(now())); err != nil {
			return Job{}, fmt.Errorf("store: record delivery: %w", err)
		}
	}
	return s.Job(id)
}

// Job loads one job.
func (s *Store) Job(id string) (Job, error) {
	j, err := scanJob(s.db.QueryRow(`SELECT `+jobCols+` FROM jobs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, fmt.Errorf("store: job %s: %w", id, err)
	}
	return j, nil
}

// JobList filters ListJobs. Empty Repo or Status means all. Unknown Status is
// an error. Limit defaults to 100 and is capped at 500. Offset below 0 is 0.
type JobList struct {
	Repo   string
	Status string
	Limit  int
	Offset int
}

func (f JobList) clamp() (JobList, error) {
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 100
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	if f.Status != "" && !ValidJobStatus(f.Status) {
		return f, fmt.Errorf("%w: %q", ErrInvalidJobStatus, f.Status)
	}
	return f, nil
}

// ListJobs returns the most recent jobs first, optionally filtered by repo
// (exact owner/name) and status.
func (s *Store) ListJobs(f JobList) ([]Job, error) {
	f, err := f.clamp()
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT `+jobCols+` FROM jobs
		WHERE (? = '' OR repo = ?) AND (? = '' OR status = ?)
		ORDER BY created_at DESC, id
		LIMIT ? OFFSET ?`,
		f.Repo, f.Repo, f.Status, f.Status, f.Limit, f.Offset)
	if err != nil {
		return nil, fmt.Errorf("store: list jobs: %w", err)
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan job: %w", err)
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// CountInFlight returns how many jobs are queued or running.
func (s *Store) CountInFlight() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM jobs WHERE status IN (?, ?)`, JobQueued, JobInProgress).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("store: count in-flight: %w", err)
	}
	return n, nil
}

// ListInFlight returns queued and running jobs, newest first.
func (s *Store) ListInFlight() ([]Job, error) {
	rows, err := s.db.Query(`SELECT `+jobCols+` FROM jobs WHERE status IN (?, ?) ORDER BY created_at DESC, id`,
		JobQueued, JobInProgress)
	if err != nil {
		return nil, fmt.Errorf("store: list in-flight: %w", err)
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan in-flight: %w", err)
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// ListUnannounced returns queued jobs with no Check Run yet, oldest first.
func (s *Store) ListUnannounced() ([]Job, error) {
	rows, err := s.db.Query(`SELECT `+jobCols+` FROM jobs
		WHERE status = ? AND check_run_id = 0 ORDER BY created_at`, JobQueued)
	if err != nil {
		return nil, fmt.Errorf("store: list unannounced: %w", err)
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan unannounced: %w", err)
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// ClaimNextJob marks the oldest queued job in_progress and returns it. The
// single-writer connection makes the select-then-update atomic enough.
func (s *Store) ClaimNextJob() (Job, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Job{}, fmt.Errorf("store: claim begin: %w", err)
	}
	defer tx.Rollback()
	j, err := scanJob(tx.QueryRow(`SELECT ` + jobCols + ` FROM jobs WHERE status = '` + JobQueued +
		`' ORDER BY created_at LIMIT 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, fmt.Errorf("store: claim select: %w", err)
	}
	started := now()
	if _, err := tx.Exec(`UPDATE jobs SET status = ?, started_at = ? WHERE id = ?`,
		JobInProgress, formatTime(started), j.ID); err != nil {
		return Job{}, fmt.Errorf("store: claim update: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Job{}, fmt.Errorf("store: claim commit: %w", err)
	}
	j.Status = JobInProgress
	j.StartedAt = &started
	return j, nil
}

// InFlightJobForDelivery finds a queued or running job for a delivery id. A
// completed or missing one means GitHub's Redeliver should start a new job.
func (s *Store) InFlightJobForDelivery(deliveryID string) (Job, error) {
	if deliveryID == "" {
		return Job{}, ErrNotFound
	}
	j, err := scanJob(s.db.QueryRow(`SELECT `+jobCols+` FROM jobs
		WHERE delivery_id = ? AND status IN (?, ?) ORDER BY created_at DESC LIMIT 1`,
		deliveryID, JobQueued, JobInProgress))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, fmt.Errorf("store: delivery lookup: %w", err)
	}
	return j, nil
}

// InFlightJobForSuite finds the queued or running job for one commit of one
// App. GitHub creates at most one check suite per (App, commit), so this is the
// "is the suite already running" question, keyed on data we always have —
// unlike check_suite_id, which is recorded but may be absent (ADR 005).
//
// Keyed on (github_app_id, repo, sha) and not on ref: the same commit can arrive
// on a second branch, which is exactly the duplicate InFlightJobsForRef cannot
// see.
func (s *Store) InFlightJobForSuite(appID int64, repo, sha string) (Job, error) {
	if repo == "" || sha == "" {
		return Job{}, ErrNotFound
	}
	j, err := scanJob(s.db.QueryRow(`SELECT `+jobCols+` FROM jobs
		WHERE github_app_id = ? AND repo = ? AND sha = ? AND status IN (?, ?)
		ORDER BY created_at DESC LIMIT 1`, appID, repo, sha, JobQueued, JobInProgress))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, fmt.Errorf("store: suite lookup: %w", err)
	}
	return j, nil
}

// InFlightJobsForRef lists queued/running jobs for a repo+ref so a newer push
// can cancel them.
func (s *Store) InFlightJobsForRef(repo, ref string) ([]Job, error) {
	rows, err := s.db.Query(`SELECT `+jobCols+` FROM jobs
		WHERE repo = ? AND ref = ? AND status IN (?, ?)`, repo, ref, JobQueued, JobInProgress)
	if err != nil {
		return nil, fmt.Errorf("store: in-flight for ref: %w", err)
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan job: %w", err)
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// SetJobCheckRun records the Check Run id we created for this job.
func (s *Store) SetJobCheckRun(id string, checkRunID int64) error {
	_, err := s.db.Exec(`UPDATE jobs SET check_run_id = ? WHERE id = ?`, checkRunID, id)
	return err
}

// SetJobCheckName writes the name that was actually sent to GitHub, including
// the App/global fallback when the binding left it blank.
func (s *Store) SetJobCheckName(id, name string) error {
	_, err := s.db.Exec(`UPDATE jobs SET check_name = ? WHERE id = ?`, name, id)
	return err
}

// SetJobPlan records what the runner resolved once the checkout existed: the
// executor (empty means the worker process, otherwise a Docker image) and where
// the commands came from. Both are decided after the job row is written.
func (s *Store) SetJobPlan(id, runtime, planSource, planOriginsJSON string) error {
	_, err := s.db.Exec(`UPDATE jobs SET runtime = ?, plan_source = ?, plan_origins = ? WHERE id = ?`,
		runtime, planSource, planOriginsJSON, id)
	return err
}

// SetJobLogBytes records how much log the job wrote.
func (s *Store) SetJobLogBytes(id string, n int64) error {
	_, err := s.db.Exec(`UPDATE jobs SET log_bytes = ? WHERE id = ?`, n, id)
	return err
}

// FinishJob writes the terminal state.
func (s *Store) FinishJob(id, status, conclusion, stepsJSON, errMsg string) error {
	return s.FinishJobWithSkipReason(id, status, conclusion, stepsJSON, errMsg, "")
}

// FinishJobWithSkipReason is FinishJob plus the machine-readable reason a job was
// skipped, so the API and the UI can tell an intentional path-filter skip from a
// misconfigured pipeline. Empty reason leaves the column untouched.
func (s *Store) FinishJobWithSkipReason(id, status, conclusion, stepsJSON, errMsg, skipReason string) error {
	if stepsJSON == "" {
		stepsJSON = "[]"
	}
	if skipReason == "" {
		_, err := s.db.Exec(`UPDATE jobs SET status = ?, conclusion = ?, steps_json = ?, error = ?,
			finished_at = ? WHERE id = ?`, status, conclusion, stepsJSON, errMsg, formatTime(now()), id)
		if err != nil {
			return fmt.Errorf("store: finish job: %w", err)
		}
		return nil
	}
	_, err := s.db.Exec(`UPDATE jobs SET status = ?, conclusion = ?, steps_json = ?, error = ?,
		skip_reason = ?, finished_at = ? WHERE id = ?`,
		status, conclusion, stepsJSON, errMsg, skipReason, formatTime(now()), id)
	if err != nil {
		return fmt.Errorf("store: finish job: %w", err)
	}
	return nil
}

// The error of a job that waits or runs again after a restart stopped it.
const (
	InterruptedOnce     = "A server restart stopped this job, so it runs again."
	InterruptedTwice    = "Server restarts stopped this job twice, so it runs one last time."
	InterruptedTooOften = "Server restarts stopped this job three times, so it does not run again. " +
		"The job itself can be the cause, for example if it uses all the memory. Use Re-run to try again."
)

// RequeueStaleJobs moves jobs that were running when the process died back to
// queued. Coolify restarts the container on every deploy; without this, a job
// interrupted mid-run would sit in_progress forever and block its delivery id.
//
// check_run_id is deliberately NOT cleared. The requeued job has to land on the
// Check Run it already created, or the original stays in_progress forever and a
// required check on that commit never resolves. The runner reopens it; see
// queue.Runner.runJob.
//
// A job can be what killed the process, by using up the memory for one. So the
// error column, which a job does not use until it ends, counts the restarts, and
// after the third the runner fails the job instead of running it.
func (s *Store) RequeueStaleJobs() (int64, error) {
	res, err := s.db.Exec(`UPDATE jobs SET status = ?, started_at = NULL,
		error = CASE error WHEN ? THEN ? WHEN ? THEN ? WHEN ? THEN ? ELSE ? END
		WHERE status = ?`, JobQueued,
		InterruptedOnce, InterruptedTwice,
		InterruptedTwice, InterruptedTooOften,
		InterruptedTooOften, InterruptedTooOften,
		InterruptedOnce, JobInProgress)
	if err != nil {
		return 0, fmt.Errorf("store: requeue stale: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// PruneJobs deletes job rows older than the retention window and returns the ids
// removed so their log files can be deleted too.
func (s *Store) PruneJobs(olderThan time.Duration) ([]string, error) {
	cutoff := formatTime(now().Add(-olderThan))
	rows, err := s.db.Query(`SELECT id FROM jobs WHERE created_at < ? AND status NOT IN (?, ?)`,
		cutoff, JobQueued, JobInProgress)
	if err != nil {
		return nil, fmt.Errorf("store: prune select: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range ids {
		if _, err := s.db.Exec(`DELETE FROM jobs WHERE id = ?`, id); err != nil {
			return ids, fmt.Errorf("store: prune delete %s: %w", id, err)
		}
	}
	// Deliveries outlive their jobs otherwise, and the table only exists to
	// answer "is there a job in flight for this delivery".
	if _, err := s.db.Exec(`DELETE FROM deliveries WHERE received_at < ?`, cutoff); err != nil {
		return ids, fmt.Errorf("store: prune deliveries: %w", err)
	}
	return ids, nil
}

// DayCount is one UTC day's finished runs, by outcome.
type DayCount struct {
	Day    time.Time // midnight UTC
	Passed int
	Failed int // failure or error
	Other  int // skipped or cancelled
}

// DailyJobCounts returns the last `days` UTC days, oldest first, including
// days with no runs. Queued and running jobs are not outcomes yet.
func (s *Store) DailyJobCounts(days int, until time.Time) ([]DayCount, error) {
	end := until.UTC().Truncate(24 * time.Hour)
	start := end.AddDate(0, 0, -(days - 1))
	rows, err := s.db.Query(`SELECT substr(created_at, 1, 10), status, count(*) FROM jobs
		WHERE created_at >= ? AND status NOT IN (?, ?)
		GROUP BY 1, 2`, start.Format("2006-01-02"), JobQueued, JobInProgress)
	if err != nil {
		return nil, fmt.Errorf("store: daily counts: %w", err)
	}
	defer rows.Close()
	out := make([]DayCount, days)
	for i := range out {
		out[i].Day = start.AddDate(0, 0, i)
	}
	for rows.Next() {
		var day, status string
		var n int
		if err := rows.Scan(&day, &status, &n); err != nil {
			return nil, fmt.Errorf("store: scan daily counts: %w", err)
		}
		d, err := time.Parse("2006-01-02", day)
		if err != nil {
			continue
		}
		i := int(d.Sub(start).Hours() / 24)
		if i < 0 || i >= days {
			continue
		}
		switch status {
		case JobSuccess:
			out[i].Passed += n
		case JobFailure, JobError:
			out[i].Failed += n
		default:
			out[i].Other += n
		}
	}
	return out, rows.Err()
}

// CountJobs is how many jobs match a filter's repo and status, ignoring its
// limit and offset: the total a paged list counts against.
func (s *Store) CountJobs(f JobList) (int, error) {
	f, err := f.clamp()
	if err != nil {
		return 0, err
	}
	var n int
	err = s.db.QueryRow(`SELECT count(*) FROM jobs
		WHERE (? = '' OR repo = ?) AND (? = '' OR status = ?)`,
		f.Repo, f.Repo, f.Status, f.Status).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("store: count jobs: %w", err)
	}
	return n, nil
}
