// SPDX-License-Identifier: Apache-2.0

package store

import (
	"strings"
	"testing"

	"github.com/openpreflight/openpreflight/internal/secret"
)

func newTestBinding(t *testing.T, st *Store) RepoBinding {
	t.Helper()
	app, err := st.CreateGitHubApp(GitHubAppInput{Name: "ci", AppID: 1, PEM: "pem", WebhookSecret: "webhook-secret"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.UpsertBinding(BindingInput{GitHubAppID: app.ID, Repo: "acme/api", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBindingSecrets(t *testing.T) {
	st := newTestStore(t)
	b := newTestBinding(t, st)
	const value = "  first\nsecond  \n" // kept exactly, whitespace included
	for _, v := range []string{"old-value", value} {
		if err := st.SetBindingSecret(b.ID, "NPM_TOKEN", v); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.DecryptBindingSecrets(b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != (SecretValue{"NPM_TOKEN", value}) {
		t.Fatalf("secrets: %+v", got)
	}
	var sealed string
	if err := st.DB().QueryRow(`SELECT value_enc FROM binding_secrets`).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sealed, "first") || !strings.HasPrefix(sealed, "v1:") {
		t.Fatalf("value is not sealed: %q", sealed)
	}

	// Removing the repository removes its secrets.
	if err := st.DeleteBinding(b.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st.DB().QueryRow(`SELECT count(*) FROM binding_secrets`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d secrets left, err %v", n, err)
	}
}

func TestBindingSecretRejectsBadInput(t *testing.T) {
	st := newTestStore(t)
	b := newTestBinding(t, st)
	for _, tc := range []struct{ name, value string }{
		{"", "v"}, {"1TOKEN", "v"}, {"MY-TOKEN", "v"}, {"A=B", "v"}, {"A B", "v"},
		{"PATH", "v"}, {"DOCKER_HOST", "v"}, {"LD_PRELOAD", "v"}, {"GITHUB_SHA", "v"},
		{"OK", ""}, {"OK", "a\x00b"}, {"OK", strings.Repeat("x", maxSecretBytes+1)},
	} {
		if err := st.SetBindingSecret(b.ID, tc.name, tc.value); err == nil {
			t.Errorf("accepted name %q, value of %d bytes", tc.name, len(tc.value))
		}
	}
	// Close to reserved names, and wanted.
	for _, name := range []string{"GITHUB_TOKEN", "DOCKER_PASSWORD", "_x"} {
		if err := st.SetBindingSecret(b.ID, name, "v"); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRotateReseals(t *testing.T) {
	st := newTestStore(t)
	b := newTestBinding(t, st)
	if err := st.SetBindingSecret(b.ID, "NPM_TOKEN", "value"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetFailureWebhook("https://hooks.example.com/token"); err != nil {
		t.Fatal(err)
	}
	old := st.box
	next, err := secret.New(strings.Repeat("n", 40))
	if err != nil {
		t.Fatal(err)
	}
	st.box = next
	if _, err := st.DecryptBindingSecrets(b.ID); err == nil {
		t.Fatal("the new key should not open the value yet")
	}
	if n, err := st.RotateSecrets(old); err != nil || n != 3 { // the App, the secret and the webhook
		t.Fatalf("rotated %d, err %v", n, err)
	}
	got, err := st.DecryptBindingSecrets(b.ID)
	if err != nil || len(got) != 1 || got[0].Value != "value" {
		t.Fatalf("after rotation: %+v, err %v", got, err)
	}
	if u, err := st.FailureWebhook(); err != nil || u != "https://hooks.example.com/token" {
		t.Fatalf("webhook after rotation: %q, err %v", u, err)
	}
	if n, err := st.RotateSecrets(old); err != nil || n != 0 {
		t.Fatalf("a second rotation rewrote %d, err %v", n, err)
	}
}
