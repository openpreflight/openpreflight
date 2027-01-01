// SPDX-License-Identifier: Apache-2.0

package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// defaultSettings seed the settings row on first read, and are the only place
// the default check name comes from — the DEFAULT in migration 0001's DDL is
// never exercised because seedSettings always supplies the column.
//
// Changing this name therefore affects new installs only. That is deliberate:
// GitHub matches a required status check by its name string, so renaming a live
// install's check would leave its branch protection rule permanently
// unsatisfiable ("Expected — waiting for status to be reported"). Existing
// installs keep the name already in their database until an operator changes it
// in the UI. See https://docs.openpreflight.xyz/configure/configuration/.
func defaultSettings() Settings {
	return Settings{
		DefaultCheckName:      "openpreflight",
		DefaultPipelineFile:   ".ci.yml",
		DefaultTimeoutSeconds: 900,
		MaxConcurrentJobs:     1,
		MaxLogBytes:           10 << 20,
		MaxWorkspaceBytes:     1 << 30,
		LogRetentionDays:      14,
		SkipForkPRs:           true,
		DefaultRuntime:        "",
		JobPidsLimit:          4096,
		RepoCacheMB:           2048,
	}
}

// Settings returns the single settings row, creating it on first read so the
// rest of the code never has to handle "not configured yet".
func (s *Store) Settings() (Settings, error) {
	var (
		out         Settings
		skipForks   int
		dockerOnly  int
		scanErr     error
		selectQuery = `SELECT public_base_url, default_check_name, default_pipeline_file,
			default_timeout_seconds, max_concurrent_jobs, max_log_bytes, max_workspace_bytes,
			log_retention_days, skip_fork_prs, default_runtime, docker_only,
			job_memory_mb, job_cpus, job_pids_limit, repo_cache_mb
			FROM settings WHERE id = 1`
	)
	scanErr = s.db.QueryRow(selectQuery).Scan(
		&out.PublicBaseURL, &out.DefaultCheckName, &out.DefaultPipelineFile,
		&out.DefaultTimeoutSeconds, &out.MaxConcurrentJobs, &out.MaxLogBytes,
		&out.MaxWorkspaceBytes, &out.LogRetentionDays, &skipForks, &out.DefaultRuntime, &dockerOnly,
		&out.JobMemoryMB, &out.JobCPUs, &out.JobPidsLimit, &out.RepoCacheMB,
	)
	if errors.Is(scanErr, sql.ErrNoRows) {
		d := defaultSettings()
		if err := s.seedSettings(d); err != nil {
			return Settings{}, err
		}
		return d, nil
	}
	if scanErr != nil {
		return Settings{}, fmt.Errorf("store: settings: %w", scanErr)
	}
	out.SkipForkPRs = skipForks != 0
	out.DockerOnly = dockerOnly != 0
	return out, nil
}

func (s *Store) seedSettings(v Settings) error {
	ts := formatTime(now())
	_, err := s.db.Exec(`INSERT OR IGNORE INTO settings (id, public_base_url, default_check_name,
		default_pipeline_file, default_timeout_seconds, max_concurrent_jobs, max_log_bytes,
		max_workspace_bytes, log_retention_days, skip_fork_prs, default_runtime, docker_only,
		job_memory_mb, job_cpus, job_pids_limit, repo_cache_mb, created_at, updated_at)
		VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		v.PublicBaseURL, v.DefaultCheckName, v.DefaultPipelineFile, v.DefaultTimeoutSeconds,
		v.MaxConcurrentJobs, v.MaxLogBytes, v.MaxWorkspaceBytes, v.LogRetentionDays,
		boolInt(v.SkipForkPRs), v.DefaultRuntime, boolInt(v.DockerOnly), v.JobMemoryMB, v.JobCPUs, v.JobPidsLimit, v.RepoCacheMB, ts, ts)
	if err != nil {
		return fmt.Errorf("store: seed settings: %w", err)
	}
	return nil
}

// SaveSettings writes the whole row. Callers read-modify-write so a PATCH of one
// field cannot silently reset the others.
func (s *Store) SaveSettings(v Settings) error {
	if _, err := s.Settings(); err != nil { // ensure the row exists
		return err
	}
	_, err := s.db.Exec(`UPDATE settings SET public_base_url = ?, default_check_name = ?,
		default_pipeline_file = ?, default_timeout_seconds = ?, max_concurrent_jobs = ?,
		max_log_bytes = ?, max_workspace_bytes = ?, log_retention_days = ?,
		skip_fork_prs = ?, default_runtime = ?, docker_only = ?, job_memory_mb = ?, job_cpus = ?,
		job_pids_limit = ?, repo_cache_mb = ?, updated_at = ? WHERE id = 1`,
		v.PublicBaseURL, v.DefaultCheckName, v.DefaultPipelineFile, v.DefaultTimeoutSeconds,
		v.MaxConcurrentJobs, v.MaxLogBytes, v.MaxWorkspaceBytes, v.LogRetentionDays,
		boolInt(v.SkipForkPRs), v.DefaultRuntime, boolInt(v.DockerOnly), v.JobMemoryMB, v.JobCPUs, v.JobPidsLimit, v.RepoCacheMB, formatTime(now()))
	if err != nil {
		return fmt.Errorf("store: save settings: %w", err)
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
