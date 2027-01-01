// SPDX-License-Identifier: Apache-2.0

package store

import "fmt"

// FailureWebhook returns the URL to call when a job fails, or "" when there is
// none. It is sealed in the database, and not a field of Settings, because a
// chat webhook's URL is its password: whoever has it can post.
func (s *Store) FailureWebhook() (string, error) {
	if _, err := s.Settings(); err != nil { // creates the row on first use
		return "", err
	}
	var enc string
	if err := s.db.QueryRow(`SELECT failure_webhook_enc FROM settings WHERE id = 1`).Scan(&enc); err != nil {
		return "", fmt.Errorf("store: read failure webhook: %w", err)
	}
	if enc == "" {
		return "", nil
	}
	return s.box.Open(enc)
}

// SetFailureWebhook stores the URL. An empty one turns the webhook off.
func (s *Store) SetFailureWebhook(url string) error {
	if _, err := s.Settings(); err != nil {
		return err
	}
	enc := ""
	if url != "" {
		var err error
		if enc, err = s.box.Seal(url); err != nil {
			return err
		}
	}
	if _, err := s.db.Exec(`UPDATE settings SET failure_webhook_enc = ?, updated_at = ? WHERE id = 1`,
		enc, formatTime(now())); err != nil {
		return fmt.Errorf("store: save failure webhook: %w", err)
	}
	return nil
}
