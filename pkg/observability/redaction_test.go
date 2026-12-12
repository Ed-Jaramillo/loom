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
	"testing"
)

func TestIsCredentialField(t *testing.T) {
	credentials := map[string]bool{
		"accessToken": true, "refreshToken": true, "SessionToken": true,
		"authToken": true, "XApiKey": true,
	}
	for key, want := range credentials {
		if got := isCredentialField(key); got != want {
			t.Errorf("isCredentialField(%q) = %v, want %v", key, got, want)
		}
	}
	for _, key := range []string{"maxTokens", "inputTokenCount", "max_tokens", "token_value"} {
		if isCredentialField(key) {
			t.Errorf("isCredentialField(%q) unexpectedly recognized credential", key)
		}
	}
}

func TestRedactTextNestedAndAdjacent(t *testing.T) {
	input := `tool: {"credentials":{"meta":{"v":1},"value":"S3cr3tValueXYZ"}}`
	output := RedactText(input)
	if strings.Contains(output, "S3cr3tValueXYZ") {
		t.Fatalf("nested secret survived: %q", output)
	}

	adjacent := `password=one;apiKey=two;refreshToken=three`
	output = RedactText(adjacent)
	for _, secret := range []string{"one", "two", "three"} {
		if strings.Contains(output, secret) {
			t.Fatalf("adjacent secret %q survived: %q", secret, output)
		}
	}

	mixed := `password=(hunter2) secret=(private)`
	output = RedactText(mixed)
	if strings.Contains(output, "hunter2") || strings.Contains(output, "private") {
		t.Fatalf("parenthesized credentials survived: %q", output)
	}
}

func TestRedactPreviewNestedBeyondWindow(t *testing.T) {
	prefix := `{"password":{"nested":"S3cr3tValueXYZ`
	padding := strings.Repeat("x", 7866-len(prefix)-2)
	input := prefix + padding + `"}}`
	control := TruncateContent(input)
	if !strings.Contains(control, "S3cr3tValueXYZ") {
		t.Fatalf("planted secret was not in the unredacted control: %q", control)
	}
	output := RedactPreview(input)
	if strings.Contains(output, "S3cr3tValueXYZ") {
		t.Fatalf("nested secret survived preview: %q", output)
	}
}

func TestRedactPreviewJWT(t *testing.T) {
	input := "eyJhbGciOiJIUzI1NiJ9." + strings.Repeat("a", 4000) + ".signature"
	control := TruncateContent(input)
	if !strings.Contains(control, "eyJhbGciOiJIUzI1NiJ9") {
		t.Fatalf("JWT prefix was not in the unredacted control: %q", control)
	}
	output := RedactPreview(input)
	if strings.Contains(output, "eyJ") {
		t.Fatalf("JWT prefix survived preview: %q", output)
	}
}

func TestRedactSpanNestedValuesStatusAndCaller(t *testing.T) {
	span := &Span{
		Attributes: map[string]interface{}{
			"tool.args": map[string]interface{}{
				"credentials": []string{"password=hunter2", "email=user@example.com"},
			},
			"maxTokens":   int64(100),
			"accessToken": "plain",
		},
		Events: []Event{{Attributes: map[string]interface{}{
			"content": map[string]interface{}{"password": "nested-secret", "email": "user@test.org"},
		}}},
		Status: Status{Code: StatusError, Message: "password=hunter2 contact user@example.com"},
	}

	out := redactOTelSpan(span, PrivacyConfig{RedactCredentials: true, RedactPII: true})
	if _, ok := out.Attributes["accessToken"]; ok {
		t.Fatal("camelCase credential span key survived")
	}
	if out.Attributes["maxTokens"] != int64(100) {
		t.Fatal("token counter was removed")
	}
	if strings.Contains(out.Status.Message, "hunter2") || strings.Contains(out.Status.Message, "user@example.com") {
		t.Fatalf("status message was not redacted: %q", out.Status.Message)
	}
	if span.Attributes["accessToken"] != "plain" {
		t.Fatal("caller span was mutated")
	}
	if !strings.Contains(span.Status.Message, "hunter2") {
		t.Fatal("caller status was mutated")
	}
}

func TestRedactSpanOmitsUnsupportedValues(t *testing.T) {
	span := &Span{Attributes: map[string]interface{}{
		"unsupported": make(chan int),
		"safe":        "visible",
	}}
	out := redactOTelSpan(span, PrivacyConfig{RedactCredentials: true})
	if _, ok := out.Attributes["unsupported"]; ok {
		t.Fatal("unsupported value passed through")
	}
	if out.Attributes["safe"] != "visible" {
		t.Fatal("supported value changed")
	}
	if !strings.Contains(out.Status.Message, "unsupported attribute") {
		t.Fatalf("unsupported value was not reported: %q", out.Status.Message)
	}
}

func FuzzRedactCredentialString(f *testing.F) {
	f.Add(`{"password":"S3cr3tValueXYZ"}`)
	f.Add(`tool: {"credentials":{"meta":{"v":1},"value":"S3cr3tValueXYZ"}}`)
	f.Add(strings.Repeat("x", 5000))
	f.Fuzz(func(t *testing.T, input string) {
		candidate := `password="S3cr3tValueXYZ"` + "\n" + input
		output := RedactText(candidate)
		if strings.Contains(output, "S3cr3tValueXYZ") {
			t.Fatal("planted credential survived")
		}
		previewControl := TruncateContent(candidate)
		if !strings.Contains(previewControl, "S3cr3tValueXYZ") {
			t.Fatal("planted credential was not in the preview control")
		}
		preview := RedactPreview(candidate)
		if strings.Contains(preview, "S3cr3tValueXYZ") {
			t.Fatal("planted credential survived preview")
		}
	})
}
