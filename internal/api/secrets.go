// SPDX-License-Identifier: Apache-2.0

package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/openpreflight/openpreflight/internal/store"
)

// secretBinding loads the binding in the path, or answers and returns false.
func (s *Server) secretBinding(w http.ResponseWriter, r *http.Request) (store.RepoBinding, bool) {
	id, err := pathID(r)
	if err != nil {
		s.badRequest(w, r, err)
		return store.RepoBinding{}, false
	}
	binding, err := s.store.Binding(id)
	if err != nil {
		s.notFound(w, r, err)
		return store.RepoBinding{}, false
	}
	return binding, true
}

// listSecrets returns names only. No endpoint returns a value.
func (s *Server) listSecrets(w http.ResponseWriter, r *http.Request, _ store.User) {
	binding, ok := s.secretBinding(w, r)
	if !ok {
		return
	}
	secrets, err := s.store.ListBindingSecrets(binding.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"secrets": secrets})
}

func (s *Server) setSecret(w http.ResponseWriter, r *http.Request, _ store.User) {
	binding, ok := s.secretBinding(w, r)
	if !ok {
		return
	}
	in, err := readInput(r)
	if err != nil {
		s.badRequest(w, r, err)
		return
	}
	value := in.Raw("value")
	if in.json == nil {
		// A browser submits a textarea with CRLF line ends. Nobody typed them,
		// and a PEM key with them does not parse everywhere.
		value = strings.ReplaceAll(value, "\r\n", "\n")
	}
	name := in.Str("name")
	if err := s.store.SetBindingSecret(binding.ID, name, value); err != nil {
		s.badRequest(w, r, err)
		return
	}
	s.reply(w, r, http.StatusOK, map[string]string{"status": "saved", "name": name},
		repoPath(binding.ID), "Secret "+name+" saved. The next job for "+binding.Repo+" gets it.", "ok")
}

func (s *Server) deleteSecret(w http.ResponseWriter, r *http.Request, _ store.User) {
	binding, ok := s.secretBinding(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if err := s.store.DeleteBindingSecret(binding.ID, name); err != nil {
		s.notFound(w, r, err)
		return
	}
	s.reply(w, r, http.StatusOK, map[string]string{"status": "deleted"},
		repoPath(binding.ID), "Secret "+name+" removed.", "ok")
}

func repoPath(bindingID int64) string { return fmt.Sprintf("/repos/%d", bindingID) }
