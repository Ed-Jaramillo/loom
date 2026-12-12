// Copyright 2026 Teradata
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
package observability

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
)

// PII redaction patterns (compiled once at package init).
// Shared by HawkTracer and OTelTracer.
var (
	emailPattern      = regexp.MustCompile(`[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}`)
	phonePattern      = regexp.MustCompile(`\b\d{3}[-.]?\d{3}[-.]?\d{4}\b`)
	ssnPattern        = regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)
	creditCardPattern = regexp.MustCompile(`\b\d{4}[-\s]?\d{4}[-\s]?\d{4}[-\s]?\d{4}\b`)
)

// RedactPIIText replaces supported PII patterns in text.
func RedactPIIText(s string) string {
	r := emailPattern.ReplaceAllString(s, "[EMAIL_REDACTED]")
	r = phonePattern.ReplaceAllString(r, "[PHONE_REDACTED]")
	r = ssnPattern.ReplaceAllString(r, "[SSN_REDACTED]")
	r = creditCardPattern.ReplaceAllString(r, "[CARD_REDACTED]")
	return r
}

func sanitizeAttributeValue(value interface{}, cfg PrivacyConfig) (interface{}, error) {
	return sanitizeValue(value, cfg, "")
}

func sanitizeValue(value interface{}, cfg PrivacyConfig, fieldName string) (interface{}, error) {
	if value == nil {
		return nil, nil
	}
	if cfg.RedactCredentials && fieldName != "" && isCredentialField(fieldName) {
		return "[REDACTED]", nil
	}

	switch v := value.(type) {
	case string:
		result := v
		if cfg.RedactCredentials {
			result = RedactText(result)
		}
		if cfg.RedactPII {
			result = RedactPIIText(result)
		}
		return result, nil
	}

	rv := reflect.ValueOf(value)
	for rv.Kind() == reflect.Interface || rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil, nil
		}
		rv = rv.Elem()
		value = rv.Interface()
	}

	switch rv.Kind() {
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			encoded, err := json.Marshal(value)
			if err != nil {
				return nil, fmt.Errorf("unsupported attribute value %T: %w", value, err)
			}
			var decoded interface{}
			if err := json.Unmarshal(encoded, &decoded); err != nil {
				return nil, fmt.Errorf("unsupported attribute value %T: %w", value, err)
			}
			return sanitizeValue(decoded, cfg, "")
		}

		result := make(map[string]interface{}, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			key := iter.Key().String()
			child := iter.Value()
			var childValue interface{}
			if child.IsValid() {
				if child.Kind() == reflect.Interface && !child.IsNil() {
					childValue = child.Elem().Interface()
				} else if child.CanInterface() {
					childValue = child.Interface()
				}
			}
			allowed := false
			for _, allowedKey := range cfg.AllowedAttributes {
				if allowedKey == key {
					allowed = true
					break
				}
			}
			if allowed {
				result[key] = childValue
				continue
			}
			redacted, err := sanitizeValue(childValue, cfg, key)
			if err != nil {
				return nil, err
			}
			result[key] = redacted
		}
		return result, nil

	case reflect.Slice, reflect.Array:
		result := make([]interface{}, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			child := rv.Index(i)
			var childValue interface{}
			if child.CanInterface() {
				childValue = child.Interface()
			}
			redacted, err := sanitizeValue(childValue, cfg, "")
			if err != nil {
				return nil, err
			}
			result[i] = redacted
		}
		return result, nil

	case reflect.Struct:
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, fmt.Errorf("unsupported attribute value %T: %w", value, err)
		}
		var decoded interface{}
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			return nil, fmt.Errorf("unsupported attribute value %T: %w", value, err)
		}
		return sanitizeValue(decoded, cfg, "")

	case reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return rv.Interface(), nil

	default:
		if _, err := json.Marshal(value); err != nil {
			return nil, fmt.Errorf("unsupported attribute value %T: %w", value, err)
		}
		return value, nil
	}
}
