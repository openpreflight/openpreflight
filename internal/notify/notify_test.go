// SPDX-License-Identifier: Apache-2.0

package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Repo and branch names reach the text from forks. They must not become a ping
// or a link in the operator's channel.
func TestBodyPerReceiver(t *testing.T) {
	m := Message{Event: EventFailed, Repo: "acme/api", Text: "acme/api failed on <!channel> & @everyone"}
	for host, want := range map[string]string{
		"hooks.slack.com": `{"text":"acme/api failed on &lt;!channel&gt; &amp; @everyone"}`,
		"discord.com":     `{"allowed_mentions":{"parse":[]},"content":"acme/api failed on <!channel> & @everyone"}`,
		"ci.example.com":  `{"event":"job.failed","text":"acme/api failed on <!channel> & @everyone","repo":"acme/api"}`,
	} {
		var b strings.Builder
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(body(host, m)); err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(b.String()); got != want {
			t.Errorf("%s:\n got %s\nwant %s", host, got, want)
		}
	}
	long := body("discord.com", Message{Text: strings.Repeat("ü", 5000)}).(map[string]any)["content"].(string)
	if n := len([]rune(long)); n > 2000 {
		t.Errorf("discord refuses %d characters", n)
	}
}

func TestSendErrorsDoNotContainTheURL(t *testing.T) {
	refused := httptest.NewServer(http.NotFoundHandler())
	refused.Close()
	moved := httptest.NewServer(http.RedirectHandler("https://elsewhere.example.com/", http.StatusTemporaryRedirect))
	defer moved.Close()
	gone := httptest.NewServer(http.NotFoundHandler())
	defer gone.Close()

	for name, base := range map[string]string{"down": refused.URL, "redirect": moved.URL, "404": gone.URL, "scheme": "ftp://x"} {
		err := Send(context.Background(), base+"/services/T0/the-token", Message{Text: "x"})
		if err == nil {
			t.Errorf("%s: no error", name)
		} else if strings.Contains(err.Error(), "the-token") {
			t.Errorf("%s: the error has the token: %v", name, err)
		}
	}
}
