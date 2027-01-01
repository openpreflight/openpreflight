// SPDX-License-Identifier: Apache-2.0

package api

import (
	"errors"
	"net/http"

	"github.com/openpreflight/openpreflight/internal/notify"
	"github.com/openpreflight/openpreflight/internal/store"
)

const notificationsPath = "/settings/notifications"

// webhookHost is the part of the saved URL that is safe to show, or "".
func (s *Server) webhookHost() (string, error) {
	raw, err := s.store.FailureWebhook()
	if err != nil || raw == "" {
		return "", err
	}
	u, err := notify.ParseURL(raw)
	if err != nil {
		return "", err
	}
	return u.Host, nil
}

// getFailureWebhook says whether one is set and where it goes. The URL itself
// does not come back: for a chat webhook it is the credential.
func (s *Server) getFailureWebhook(w http.ResponseWriter, r *http.Request, _ store.User) {
	host, err := s.webhookHost()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"set": host != "", "host": host})
}

func (s *Server) setFailureWebhook(w http.ResponseWriter, r *http.Request, _ store.User) {
	in, err := readInput(r)
	if err != nil {
		s.badRequest(w, r, err)
		return
	}
	u, err := notify.ParseURL(in.Str("url"))
	if err != nil {
		s.badRequest(w, r, err)
		return
	}
	if err := s.store.SetFailureWebhook(u.String()); err != nil {
		s.fail(w, r, err)
		return
	}
	s.reply(w, r, http.StatusOK, map[string]any{"set": true, "host": u.Host},
		notificationsPath, "Saved. Send a test to check that it arrives.", "ok")
}

func (s *Server) deleteFailureWebhook(w http.ResponseWriter, r *http.Request, _ store.User) {
	if err := s.store.SetFailureWebhook(""); err != nil {
		s.fail(w, r, err)
		return
	}
	s.reply(w, r, http.StatusOK, map[string]any{"set": false, "host": ""},
		notificationsPath, "Webhook removed.", "ok")
}

func (s *Server) testFailureWebhook(w http.ResponseWriter, r *http.Request, _ store.User) {
	raw, err := s.store.FailureWebhook()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if raw == "" {
		s.badRequest(w, r, errors.New("no failure webhook is set"))
		return
	}
	err = notify.Send(r.Context(), raw, notify.Message{
		Event: notify.EventTest,
		Text:  "Test from openpreflight. A job that fails posts here.",
	})
	if err != nil {
		s.reply(w, r, http.StatusBadGateway, map[string]string{"error": err.Error()},
			notificationsPath, "The test did not arrive: "+err.Error(), "err")
		return
	}
	s.reply(w, r, http.StatusOK, map[string]string{"status": "sent"}, notificationsPath, "Test sent.", "ok")
}
