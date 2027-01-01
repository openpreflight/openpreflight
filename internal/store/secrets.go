// SPDX-License-Identifier: Apache-2.0

package store

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// maxSecretBytes keeps a value under Linux's 128 KiB limit for one environment
// string, above which the step would fail to start with "argument list too long".
const maxSecretBytes = 64 << 10

var secretNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// reservedSecretNames would change the job environment the runner builds, or the
// docker CLI that the value passes through on its way into a container.
var reservedSecretNames = map[string]bool{
	"PATH": true, "HOME": true, "TMPDIR": true, "CI": true, "CONTINUOUS_INTEGRATION": true,
	"npm_config_cache": true, "GITHUB_REPOSITORY": true, "GITHUB_SHA": true, "GITHUB_REF_NAME": true,
	"CI_JOB_ID":   true,
	"DOCKER_HOST": true, "DOCKER_CONFIG": true, "DOCKER_CONTEXT": true, "DOCKER_TLS": true,
	"DOCKER_TLS_VERIFY": true, "DOCKER_CERT_PATH": true, "DOCKER_API_VERSION": true,
	"DOCKER_DEFAULT_PLATFORM": true, "DOCKER_CONTENT_TRUST": true,
	"DOCKER_CONTENT_TRUST_SERVER": true, "DOCKER_CUSTOM_HEADERS": true,
}

// BindingSecret is what the API and the UI may know about a secret. The value is
// not here, redacted or otherwise: it can be replaced but never read back.
type BindingSecret struct {
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// SecretValue is a decrypted secret on its way into a job.
type SecretValue struct {
	Name  string
	Value string
}

func validateSecret(name, value string) error {
	switch {
	case !secretNamePattern.MatchString(name):
		return errors.New("a secret name has letters, digits and underscores only, does not start with a digit, and is at most 128 characters")
	case reservedSecretNames[name] || strings.HasPrefix(name, "LD_"):
		return fmt.Errorf("%s is set by the server or changes how it starts a job, so a secret cannot use that name", name)
	case value == "":
		return errors.New("a secret needs a value")
	case len(value) > maxSecretBytes:
		return fmt.Errorf("a secret is at most %d KiB", maxSecretBytes>>10)
	case strings.ContainsRune(value, 0):
		return errors.New("a secret cannot contain a NUL byte")
	}
	return nil
}

// SetBindingSecret creates or replaces one secret.
func (s *Store) SetBindingSecret(bindingID int64, name, value string) error {
	if err := validateSecret(name, value); err != nil {
		return err
	}
	sealed, err := s.box.Seal(value)
	if err != nil {
		return err
	}
	ts := formatTime(now())
	if _, err := s.db.Exec(`INSERT INTO binding_secrets (binding_id, name, value_enc, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (binding_id, name) DO UPDATE SET value_enc = excluded.value_enc, updated_at = excluded.updated_at`,
		bindingID, name, sealed, ts, ts); err != nil {
		return fmt.Errorf("store: set secret: %w", err)
	}
	return nil
}

// ListBindingSecrets returns the names a binding has, without values.
func (s *Store) ListBindingSecrets(bindingID int64) ([]BindingSecret, error) {
	rows, err := s.db.Query(`SELECT name, created_at, updated_at FROM binding_secrets
		WHERE binding_id = ? ORDER BY name`, bindingID)
	if err != nil {
		return nil, fmt.Errorf("store: list secrets: %w", err)
	}
	defer rows.Close()
	out := []BindingSecret{}
	for rows.Next() {
		var b BindingSecret
		var ca, ua string
		if err := rows.Scan(&b.Name, &ca, &ua); err != nil {
			return nil, fmt.Errorf("store: scan secret: %w", err)
		}
		b.CreatedAt, b.UpdatedAt = parseTime(ca), parseTime(ua)
		out = append(out, b)
	}
	return out, rows.Err()
}

// DecryptBindingSecrets returns every secret of a binding with its value. Only
// the runner calls it, and only for a job that is not from a fork.
func (s *Store) DecryptBindingSecrets(bindingID int64) ([]SecretValue, error) {
	rows, err := s.db.Query(`SELECT name, value_enc FROM binding_secrets WHERE binding_id = ? ORDER BY name`, bindingID)
	if err != nil {
		return nil, fmt.Errorf("store: read secrets: %w", err)
	}
	defer rows.Close()
	var out []SecretValue
	for rows.Next() {
		var v SecretValue
		var sealed string
		if err := rows.Scan(&v.Name, &sealed); err != nil {
			return nil, fmt.Errorf("store: scan secret: %w", err)
		}
		if v.Value, err = s.box.Open(sealed); err != nil {
			return nil, fmt.Errorf("secret %s: %w", v.Name, err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// DeleteBindingSecret removes one secret.
func (s *Store) DeleteBindingSecret(bindingID int64, name string) error {
	res, err := s.db.Exec(`DELETE FROM binding_secrets WHERE binding_id = ? AND name = ?`, bindingID, name)
	if err != nil {
		return fmt.Errorf("store: delete secret: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
