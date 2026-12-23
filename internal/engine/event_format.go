package engine

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/andrdru/reqpad/internal/curlimport"
)

func structureEvent(ev Event) {
	switch ev.Type() {
	case "request":
		structureRequest(ev)
	case "response":
		structureResponse(ev)
	}
}

func structureRequest(ev Event) {
	command, ok := ev["command"].(string)
	if !ok {
		return
	}

	req, err := curlimport.Parse(command)
	if err != nil {
		return
	}

	ev["method"] = req.Method
	ev["url"] = req.URL

	headers := make([]string, 0, len(req.Headers))
	for _, h := range req.Headers {
		headers = append(headers, h.Name+": "+h.Value)
	}

	ev["headers"] = headers

	if body := req.RawBody(); body != "" {
		ev["body"] = structuredJSON(body)
	}
}

func structureResponse(ev Event) {
	if body, ok := ev["body"].(string); ok {
		ev["body"] = structuredJSON(body)
	}

	if out, ok := ev["out"].(string); ok {
		ev["out"] = structuredJSON(out)
	}

	if headers, ok := ev["headers"].(string); ok {
		ev["headers"] = linesOfText(headers)
	}

	if stderr, ok := ev["stderr"].(string); ok {
		ev["stderr"] = linesOfText(stderr)
	}
}

func structuredJSON(raw string) any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !json.Valid([]byte(trimmed)) {
		return raw
	}

	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(trimmed)); err != nil {
		return raw
	}

	return json.RawMessage(compact.Bytes())
}

func linesOfText(raw string) []string {
	raw = strings.TrimRight(strings.ReplaceAll(raw, "\r\n", "\n"), "\r\n")
	if raw == "" {
		return []string{}
	}

	lines := strings.Split(raw, "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}

	return lines
}
