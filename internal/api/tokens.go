// SPDX-License-Identifier: Apache-2.0

package api

import (
	"cmp"
	"errors"
	"net/http"
	"time"

	"github.com/openpreflight/openpreflight/internal/store"
	"github.com/openpreflight/openpreflight/internal/web"
)

const tokensPath = "/settings/tokens"

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request, _ store.User) {
	tokens, err := s.store.ListAPITokens()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": tokens})
}

// createToken answers with the token itself, once. A browser gets the page in
// this response and not after a redirect: a redirect would have to carry the
// token in a URL or a cookie.
func (s *Server) createToken(w http.ResponseWriter, r *http.Request, user store.User) {
	in, err := readInput(r)
	if err != nil {
		s.badRequest(w, r, err)
		return
	}
	days := in.Int("expires_in_days", 90)
	if days < 0 || days > 3650 {
		s.badRequest(w, r, errors.New("expires_in_days must be from 1 to 3650, or 0 for a token that does not expire"))
		return
	}
	// Full access has to be asked for by name.
	access := cmp.Or(in.Str("access"), store.TokenRead)
	switch access {
	case store.TokenRead, store.TokenRun, store.TokenFull:
	default:
		s.badRequest(w, r, errors.New(`access must be "read", "run" or "full"`))
		return
	}
	value, token, err := s.store.CreateAPIToken(user.ID, in.Str("name"), access, time.Duration(days)*24*time.Hour)
	if err != nil {
		s.badRequest(w, r, err)
		return
	}
	s.log.Info("api token created", "token_id", token.ID, "name", token.Name, "access", token.Access)
	w.Header().Set("Cache-Control", "no-store")
	if wantsJSON(r) {
		writeJSON(w, http.StatusCreated, map[string]any{"token": value, "details": token})
		return
	}
	s.renderTokens(w, r, user, value)
}

func (s *Server) deleteToken(w http.ResponseWriter, r *http.Request, _ store.User) {
	id, err := pathID(r)
	if err != nil {
		s.badRequest(w, r, err)
		return
	}
	if err := s.store.DeleteAPIToken(id); err != nil {
		s.notFound(w, r, err)
		return
	}
	s.reply(w, r, http.StatusOK, map[string]string{"status": "deleted"}, tokensPath, "Token revoked.", "ok")
}

func (s *Server) pageSettingsTokens(w http.ResponseWriter, r *http.Request, user store.User) {
	s.renderTokens(w, r, user, "")
}

func (s *Server) renderTokens(w http.ResponseWriter, r *http.Request, user store.User, created string) {
	tokens, err := s.store.ListAPITokens()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p := s.page(w, r, &user, "API tokens", "settings", map[string]any{
		"Section": "tokens",
		"Tokens":  tokens,
		"Created": created,
		"MCPURL":  s.publicURL("/mcp"),
	})
	p.Crumbs = []web.Crumb{{Label: "Settings", Href: "/settings"}, {Label: "API tokens"}}
	s.render(w, "settings", p)
}
