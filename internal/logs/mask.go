// SPDX-License-Identifier: Apache-2.0

package logs

import (
	"bytes"
	"sort"
	"strings"
)

const (
	// maskText replaces a secret in the log.
	maskText = "***"
	// minMask is the shortest value that is masked. Anything shorter turns up in
	// ordinary output all the time, and masking it would ruin the log.
	minMask = 4
	// minMaskLine is the same for one line of a multi-line value, where lines
	// such as "}" or "  {" are not secret.
	minMaskLine = 8
)

// maskFilter replaces secret values in a byte stream. It is stateful because a
// value can straddle two writes: when a write ends in what may be the start of a
// secret, those bytes are held until the next write decides.
type maskFilter struct {
	values [][]byte // longest first
	first  [256]bool
	held   []byte
}

// set derives what to look for. A multi-line value is also matched line by line,
// because tools print a key or a JSON document that way, often indented.
func (m *maskFilter) set(secrets []string) {
	seen := map[string]bool{}
	add := func(v string, min int) {
		if v = strings.TrimSpace(v); len(v) >= min && !seen[v] {
			seen[v] = true
			m.values = append(m.values, []byte(v))
			m.first[v[0]] = true
		}
	}
	for _, s := range secrets {
		add(s, minMask)
		if lines := strings.Split(strings.TrimSpace(s), "\n"); len(lines) > 1 {
			for _, l := range lines {
				add(l, minMaskLine)
			}
		}
	}
	sort.SliceStable(m.values, func(i, j int) bool { return len(m.values[i]) > len(m.values[j]) })
}

// filter returns p with every secret replaced. With final set nothing is held
// back.
func (m *maskFilter) filter(p []byte, final bool) []byte {
	if len(m.values) == 0 {
		return p
	}
	buf := append(m.held, p...)
	m.held = nil
	out := make([]byte, 0, len(buf))
scan:
	for i := 0; i < len(buf); {
		if !m.first[buf[i]] {
			out = append(out, buf[i])
			i++
			continue
		}
		rest := buf[i:]
		// Longest first, so a longer secret that may still complete is waited
		// for before a shorter one inside it is accepted.
		for _, v := range m.values {
			if bytes.HasPrefix(rest, v) {
				out = append(out, maskText...)
				i += len(v)
				continue scan
			}
			if !final && len(rest) < len(v) && bytes.HasPrefix(v, rest) {
				m.held = append([]byte(nil), rest...)
				return out
			}
		}
		out = append(out, buf[i])
		i++
	}
	return out
}
