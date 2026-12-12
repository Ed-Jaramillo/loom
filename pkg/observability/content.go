// Copyright 2026 Teradata
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
package observability

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	previewMaxRunes  = 200
	previewWindow    = 4096
	redactionMaxPass = 8
)

var (
	credentialPairPattern = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])("?[A-Za-z][A-Za-z0-9_.-]*"?|'[A-Za-z][A-Za-z0-9_.-]*')\s*[:=]\s*`)
	jwtPrefixPattern      = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]*(?:\.[A-Za-z0-9_-]*){1,2}`)
)

// TruncateContent bounds text to 200 runes.
func TruncateContent(s string) string {
	runes := make([]rune, 0, previewMaxRunes)
	count := 0
	for _, r := range s {
		if count == previewMaxRunes {
			return string(runes) + "..."
		}
		runes = append(runes, r)
		count++
	}
	return string(runes)
}

// RedactPreview redacts credentials and PII in a bounded 4,096-rune window,
// then returns at most 200 runes.
func RedactPreview(s string) string {
	window := boundedWindow(s, previewWindow)
	return TruncateContent(RedactText(window))
}

// RedactPreviewWhole redacts credentials and PII in a bounded 4,096-rune window
// and returns the redacted window without the shorter preview limit.
func RedactPreviewWhole(s string) string {
	window := boundedWindow(s, previewWindow)
	return RedactText(window)
}

// RedactText redacts recognized credential key/value pairs. It is bounded to
// eight passes and fails closed if a still-changing result reaches that limit.
func RedactText(s string) string {
	current := s
	for pass := 0; pass < redactionMaxPass; pass++ {
		next, changed := redactCredentialPairs(current)
		next = jwtPrefixPattern.ReplaceAllString(next, "[REDACTED]")
		if !changed {
			return RedactPIIText(next)
		}
		current = next
	}
	return "[REDACTED]"
}

func boundedWindow(s string, limit int) (window string) {
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= limit {
			return b.String()
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

func redactCredentialPairs(s string) (string, bool) {
	changed := false
	var b strings.Builder
	cursor := 0
	matches := credentialPairPattern.FindAllStringSubmatchIndex(s, -1)
	for _, match := range matches {
		if len(match) < 4 {
			continue
		}
		keyStart, keyEnd := match[2], match[3]
		if keyStart < 0 || keyEnd < 0 {
			continue
		}
		key := strings.Trim(s[keyStart:keyEnd], `"'`)
		if !isCredentialField(key) {
			continue
		}
		valueStart := credentialValueStart(s, match[0], match[1])
		if valueStart < 0 || valueStart < cursor {
			continue
		}
		valueEnd, replacement := credentialValueEnd(s, valueStart)
		if valueEnd < valueStart {
			continue
		}
		b.WriteString(s[cursor:valueStart])
		b.WriteString(replacement)
		cursor = valueEnd
		changed = true
	}
	if changed {
		b.WriteString(s[cursor:])
		s = b.String()
	}
	return s, changed
}

func credentialValueStart(s string, matchStart, matchEnd int) int {
	if matchStart < 0 || matchEnd < 0 || matchEnd > len(s) {
		return -1
	}
	// matchEnd is the end of the full regexp match; its submatch capture layout
	// leaves it just after the separator and whitespace.
	i := matchEnd
	for i < len(s) {
		c := s[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			i++
			continue
		}
		return i
	}
	return -1
}

func credentialValueEnd(s string, start int) (int, string) {
	if start >= len(s) {
		return start, `"[REDACTED]"`
	}

	if s[start] == '"' || s[start] == '\'' {
		quote := s[start]
		for i := start + 1; i < len(s); i++ {
			if s[i] == '\\' {
				i++
				continue
			}
			if s[i] == quote {
				return i + 1, `"` + "[REDACTED]" + `"`
			}
		}
		return len(s), `"` + "[REDACTED]" + `"`
	}

	if s[start] == '{' || s[start] == '[' {
		closeOffset := balancedClose(s, start, s[start])
		if closeOffset < 0 {
			return len(s), `"[REDACTED]"`
		}
		return closeOffset + 1, `"[REDACTED]"`
	}

	if s[start] == '(' {
		closeOffset := balancedClose(s, start, '(')
		if closeOffset >= 0 {
			return closeOffset + 1, "[REDACTED]"
		}
	}

	i := start
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == ',' || r == ';' || r == '}' || r == ']' || r == '\n' || r == '\r' || r == ' ' || r == '\t' {
			break
		}
		i += size
	}
	if i == start {
		return start + 1, "[REDACTED]"
	}
	return i, "[REDACTED]"
}

func balancedClose(s string, start int, opening byte) int {
	closing := byte('}')
	switch opening {
	case '[':
		closing = ']'
	case '(':
		closing = ')'
	}
	depth := 0
	inString := byte(0)
	escaped := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inString != 0 {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == inString {
				inString = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			inString = c
			continue
		}
		if c == opening {
			depth++
		} else if c == closing {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}
