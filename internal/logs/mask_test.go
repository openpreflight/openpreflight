// SPDX-License-Identifier: Apache-2.0

package logs

import (
	"testing"
)

func maskedLog(t *testing.T, secrets []string, chunks ...string) string {
	t.Helper()
	dir := t.TempDir()
	w, err := Create(dir, "job", 0)
	if err != nil {
		t.Fatal(err)
	}
	w.Mask(secrets)
	for _, c := range chunks {
		if n, err := w.Write([]byte(c)); err != nil || n != len(c) {
			t.Fatalf("write %q: %d, %v", c, n, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := Read(dir, "job")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestMask(t *testing.T) {
	key := "-----BEGIN KEY-----\nMIIabcdefgh\n}\n-----END KEY-----\n"
	for _, tc := range []struct {
		name    string
		secrets []string
		in      string
		want    string
	}{
		{"no secrets", nil, "hello", "hello"},
		{"plain", []string{"s3cret-token"}, "a s3cret-token b s3cret-token", "a *** b ***"},
		{"trailing newline in the value", []string{"s3cret-token\n"}, "[s3cret-token]", "[***]"},
		{"longest wins", []string{"abcd", "abcdefgh"}, "abcdefgh abcd abcdef", "*** *** ***ef"},
		{"near miss", []string{"abcabd"}, "abcabcabd", "abc***"},
		{"ends in a partial match", []string{"s3cret-token"}, "done s3cret", "done s3cret"},
		{"ends in a shorter secret", []string{"abcd", "abcdefgh"}, "x abcd", "x ***"},
		{"too short to mask", []string{"1"}, "exit 1", "exit 1"},
		{"lines of a key, indented", []string{key}, "  MIIabcdefgh\n  }\n", "  ***\n  }\n"},
		{"coloured", []string{"s3cret-token"}, "s3cret\x1b[1m-token\x1b[0m", "***"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := maskedLog(t, tc.secrets, tc.in); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			// Pipes cut output anywhere, so every split must give the same log.
			for i := range tc.in {
				if got := maskedLog(t, tc.secrets, tc.in[:i], tc.in[i:]); got != tc.want {
					t.Fatalf("split at %d: got %q, want %q", i, got, tc.want)
				}
			}
			var bytewise []string
			for i := range len(tc.in) {
				bytewise = append(bytewise, tc.in[i:i+1])
			}
			if got := maskedLog(t, tc.secrets, bytewise...); got != tc.want {
				t.Fatalf("byte by byte: got %q, want %q", got, tc.want)
			}
		})
	}
}
