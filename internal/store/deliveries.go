// SPDX-License-Identifier: Apache-2.0

package store

import (
	"fmt"
	"time"
)

// What the server answered a webhook delivery with.
const (
	DeliveryQueued    = "queued"    // it made a job
	DeliveryDuplicate = "duplicate" // a live job already covers the commit
	DeliveryIgnored   = "ignored"   // valid, and nothing to do; Reason says why
	DeliveryPing      = "ping"      // GitHub's test when a webhook is set up
	DeliveryError     = "error"     // we failed; the server log has the cause
)

// DeliveryOutcomes is every outcome, in the order a filter lists them.
var DeliveryOutcomes = []string{DeliveryQueued, DeliveryDuplicate, DeliveryIgnored, DeliveryPing, DeliveryError}

// maxDeliveries bounds the log. Retention can be off, and every job makes at
// least one delivery that is ignored, so age alone does not bound it.
const maxDeliveries = 2000

// Delivery is one signed webhook and what we did with it. The payload is not
// kept: GitHub has it, under the same id.
type Delivery struct {
	ID          string    `json:"id"`
	GitHubAppID int64     `json:"github_app_id"`
	Event       string    `json:"event"`
	Repo        string    `json:"repo"`
	Outcome     string    `json:"outcome"`
	Reason      string    `json:"reason"`
	JobID       string    `json:"job_id"`
	ReceivedAt  time.Time `json:"received_at"`
}

// RecordDelivery stores the answer to a delivery. A redelivery keeps its id, so
// it replaces the earlier answer and becomes the newest row: REPLACE gives it a
// new rowid, which is what the log is sorted by. received_at is text without
// trailing zeros, so it does not sort within a second.
func (s *Store) RecordDelivery(d Delivery) error {
	if d.ID == "" {
		return nil
	}
	_, err := s.db.Exec(`INSERT OR REPLACE INTO deliveries (delivery_id, github_app_id, event, repo, outcome, reason, job_id, received_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.GitHubAppID, d.Event, d.Repo, d.Outcome, d.Reason, d.JobID, formatTime(now()))
	if err != nil {
		return fmt.Errorf("store: record delivery: %w", err)
	}
	return nil
}

// ListDeliveries returns the newest deliveries first. An empty outcome or repo
// matches all. JobID is empty when the job has been pruned.
func (s *Store) ListDeliveries(outcome, repo string, limit int) ([]Delivery, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.Query(`SELECT d.delivery_id, d.github_app_id, d.event, d.repo, d.outcome, d.reason,
			COALESCE(j.id, ''), d.received_at
		FROM deliveries d LEFT JOIN jobs j ON j.id = d.job_id
		WHERE (? = '' OR d.outcome = ?) AND (? = '' OR d.repo = ? COLLATE NOCASE)
		ORDER BY d.rowid DESC LIMIT ?`, outcome, outcome, repo, repo, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list deliveries: %w", err)
	}
	defer rows.Close()
	out := []Delivery{}
	for rows.Next() {
		var d Delivery
		var at string
		if err := rows.Scan(&d.ID, &d.GitHubAppID, &d.Event, &d.Repo, &d.Outcome, &d.Reason, &d.JobID, &at); err != nil {
			return nil, fmt.Errorf("store: scan delivery: %w", err)
		}
		d.ReceivedAt = parseTime(at)
		out = append(out, d)
	}
	return out, rows.Err()
}

// TrimDeliveries keeps the newest maxDeliveries.
func (s *Store) TrimDeliveries() error {
	_, err := s.db.Exec(`DELETE FROM deliveries WHERE rowid NOT IN (
		SELECT rowid FROM deliveries ORDER BY rowid DESC LIMIT ?)`, maxDeliveries)
	if err != nil {
		return fmt.Errorf("store: trim deliveries: %w", err)
	}
	return nil
}
