// SPDX-License-Identifier: Apache-2.0

// Package notify posts a message to one webhook URL when a job fails.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Timeout bounds one delivery, so a dead receiver cannot hold up a shutdown.
const Timeout = 10 * time.Second

// Event names in the generic JSON body.
const (
	EventFailed = "job.failed"
	EventTest   = "test"
)

// Message is what a receiver is told. Repo, Ref and Step can come from a
// stranger's fork, so they are data and never markup.
type Message struct {
	Event      string `json:"event"`
	Text       string `json:"text"`
	Job        string `json:"job,omitempty"`
	Repo       string `json:"repo,omitempty"`
	Ref        string `json:"ref,omitempty"`
	SHA        string `json:"sha,omitempty"`
	Conclusion string `json:"conclusion,omitempty"`
	Step       string `json:"step,omitempty"`
	URL        string `json:"url,omitempty"`
}

// ParseURL checks a webhook URL before it is stored.
func ParseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		// The URL usually holds a token, so the error does not repeat it.
		return nil, errors.New("the webhook URL must start with https:// or http:// and have a host")
	}
	return u, nil
}

var client = &http.Client{
	// A webhook answers where it is. Following a redirect would resend the
	// message to an address nobody configured.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Send posts the message in the shape the receiver expects. No error contains
// the URL: for Slack and Discord the URL is the credential.
func Send(ctx context.Context, rawURL string, m Message) error {
	u, err := ParseURL(rawURL)
	if err != nil {
		return err
	}
	buf, err := json.Marshal(body(u.Hostname(), m))
	if err != nil {
		return fmt.Errorf("notify: encode: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(buf))
	if err != nil {
		return errors.New("notify: the webhook URL is not usable")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "openpreflight")
	res, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("could not reach %s: %w", u.Host, err)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		reply, _ := io.ReadAll(io.LimitReader(res.Body, 200))
		return fmt.Errorf("%s answered %d %s", u.Host, res.StatusCode, strings.TrimSpace(string(reply)))
	}
	return nil
}

// body picks the payload by host. Slack and Discord each want their own one
// field; anything else gets every field, with "text" for the chat servers that
// copy Slack's format.
func body(host string, m Message) any {
	switch {
	case host == "hooks.slack.com" || host == "hooks.slack-gov.com":
		// Slack reads <!channel> and <url|label> as markup.
		esc := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
		return map[string]string{"text": esc.Replace(m.Text)}
	case host == "discord.com" || host == "discordapp.com" || strings.HasSuffix(host, ".discord.com"):
		text := m.Text
		if r := []rune(text); len(r) > 1900 {
			text = string(r[:1900]) + "…"
		}
		return map[string]any{
			"content": text,
			// Without this, a branch named @everyone pings everyone.
			"allowed_mentions": map[string]any{"parse": []string{}},
		}
	}
	return m
}
