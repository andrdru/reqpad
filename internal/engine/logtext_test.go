package engine_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/andrdru/reqpad/internal/engine"
)

func TestLogYAMLFormatRoundTrip(t *testing.T) {
	t.Parallel()

	command := "curl -X POST https://example.com \\\n  -H \"Content-Type: application/json\" \\\n  -d '{\"a\": 1}'"
	ev := engine.Event{
		"time":    "2026-12-20T12:00:00Z",
		"type":    "request",
		"step":    "s",
		"line":    float64(3),
		"method":  "POST",
		"url":     "https://example.com",
		"headers": []string{"HTTP/2 200 ", "Content-Type: application/json"},
		"command": command,
		"body":    json.RawMessage(`{"a":1}`),
	}

	text := engine.FormatLogEvent(ev)

	if strings.Contains(text, `\"`) || strings.Contains(text, `\n`) {
		t.Fatalf("log must not contain escaped text:\n%s", text)
	}

	for _, want := range []string{
		"headers: |\n  HTTP/2 200 \n  Content-Type: application/json\n",
		"command: |\n",
		"  curl -X POST https://example.com \\\n",
		"  -d '{\"a\": 1}'",
		"body: |\n",
		"  \"a\": 1",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("log missing %q:\n%s", want, text)
		}
	}

	events, err := engine.ParseLog(strings.NewReader(text))
	if err != nil {
		t.Fatalf("ParseLog: %v\n%s", err, text)
	}

	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}

	parsed := events[0]
	if parsed["command"] != command || parsed["method"] != "POST" || parsed["url"] != "https://example.com" {
		t.Fatalf("parsed request = %+v", parsed)
	}

	headers, ok := parsed["headers"].([]string)
	if !ok || len(headers) != 2 || headers[0] != "HTTP/2 200 " || headers[1] != "Content-Type: application/json" {
		t.Fatalf("parsed headers = %#v", parsed["headers"])
	}

	if body, _ := parsed["body"].(string); !strings.Contains(body, `"a": 1`) {
		t.Fatalf("parsed body = %#v", parsed["body"])
	}
}
