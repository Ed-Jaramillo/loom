// Copyright 2026 Teradata
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
package observability

import (
	"strings"
	"unicode"
)

// isCredentialField reports whether a normalized attribute or JSON field name
// represents credential material. Token counters are retained.
func isCredentialField(name string) bool {
	normalized := normalizeCredentialFieldName(name)
	if normalized == "" {
		return false
	}
	if normalized == "token" {
		return true
	}
	if strings.HasSuffix(normalized, "_token") {
		return true
	}
	for _, credential := range []string{"password", "secret", "authorization", "cookie", "private_key", "ssh_key", "aws_secret", "access_key", "bearer", "apikey", "credentials", "credential"} {
		if normalized == credential || strings.Contains(normalized, credential) {
			return true
		}
	}
	return strings.Contains(normalized, "api_key")
}

func normalizeCredentialFieldName(name string) string {
	name = strings.Trim(name, `"'`)
	var b strings.Builder
	runes := []rune(name)
	for i, r := range runes {
		if r == '-' || r == '.' || r == '/' || r == ':' || r == ' ' {
			r = '_'
		}
		if i > 0 && unicode.IsUpper(r) {
			prev := runes[i-1]
			next := rune(0)
			if i+1 < len(runes) {
				next = runes[i+1]
			}
			if unicode.IsLower(prev) || unicode.IsDigit(prev) ||
				(unicode.IsUpper(prev) && unicode.IsLower(next)) {
				b.WriteRune('_')
			}
		}
		b.WriteRune(unicode.ToLower(r))
	}
	normalized := strings.Trim(strings.ReplaceAll(b.String(), "__", "_"), "_")
	return normalized
}
