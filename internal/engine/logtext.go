package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

var literalLogFields = map[string]struct{}{
	"command": {},
	"body":    {},
	"out":     {},
	"headers": {},
	"stderr":  {},
}

var logFieldOrder = map[string][]string{
	"step_started":      {"step", "line"},
	"step_paused":       {"step"},
	"request":           {"step", "line", "method", "url", "headers", "command", "body"},
	"response":          {"step", "kind", "status", "exit", "headers", "body", "out", "stderr"},
	"var_set":           {"step", "name", "value", "line", "top"},
	"assert":            {"step", "name", "passed", "line"},
	"step_done":         {"step", "status", "error"},
	"run_done":          {"status", "error"},
	"persisted":         {"vars"},
	"vars_save_skipped": {"vars", "reason", "error"},
}

// FormatLogEvent renders an event as a YAML document for a run log.
func FormatLogEvent(ev Event) string {
	timeText, _ := ev["time"].(string)
	eventType := ev.Type()

	var sb strings.Builder

	sb.WriteString("---\n")
	fmt.Fprintf(&sb, "time: %q\n", timeText)
	fmt.Fprintf(&sb, "type: %s\n", yamlScalarString(eventType))

	for _, key := range orderedLogKeys(ev, eventType) {
		writeYAMLField(&sb, key, ev[key])
	}

	sb.WriteByte('\n')

	return sb.String()
}

func orderedLogKeys(ev Event, eventType string) []string {
	order := logFieldOrder[eventType]
	seen := make(map[string]struct{}, len(order))
	keys := make([]string, 0, len(ev))

	for _, key := range order {
		if _, ok := ev[key]; ok {
			keys = append(keys, key)
			seen[key] = struct{}{}
		}
	}

	extra := make([]string, 0, len(ev))

	for key := range ev {
		if key == "type" || key == "time" {
			continue
		}

		if _, ok := seen[key]; ok {
			continue
		}

		extra = append(extra, key)
	}

	sort.Strings(extra)

	return append(keys, extra...)
}

func writeYAMLField(sb *strings.Builder, key string, value any) {
	switch v := value.(type) {
	case nil:
		return
	case []string:
		if len(v) == 0 {
			return
		}

		writeYAMLSequence(sb, key, v)
	case json.RawMessage:
		writeLogText(sb, key, prettyJSON(v))
	case string:
		if v == "" {
			return
		}

		writeLogText(sb, key, v)
	case []any:
		if len(v) == 0 {
			return
		}

		items := make([]string, 0, len(v))
		for _, item := range v {
			items = append(items, fmt.Sprint(item))
		}

		writeYAMLSequence(sb, key, items)
	default:
		fmt.Fprintf(sb, "%s: %s\n", key, scalarString(v))
	}
}

func writeYAMLSequence(sb *strings.Builder, key string, values []string) {
	if _, literal := literalLogFields[key]; literal {
		writeLogText(sb, key, strings.Join(values, "\n"))

		return
	}

	fmt.Fprintf(sb, "%s:\n", key)

	for _, value := range values {
		fmt.Fprintf(sb, "  - %s\n", yamlScalarString(value))
	}
}

func writeLogText(sb *strings.Builder, key, value string) {
	if value == "" {
		return
	}

	if _, literal := literalLogFields[key]; literal {
		if !strings.HasSuffix(value, "\n") {
			value += "\n"
		}

		writeLiteralBlock(sb, key, value)

		return
	}

	if strings.ContainsAny(value, "\r\n") {
		writeLiteralBlock(sb, key, value)

		return
	}

	fmt.Fprintf(sb, "%s: %s\n", key, yamlScalarString(value))
}

func writeLiteralBlock(sb *strings.Builder, key, value string) {
	fmt.Fprintf(sb, "%s: |\n", key)

	body := strings.TrimSuffix(value, "\n")
	if body == "" {
		sb.WriteByte('\n')

		return
	}

	for _, line := range strings.Split(body, "\n") {
		if line == "" {
			sb.WriteByte('\n')

			continue
		}

		fmt.Fprintf(sb, "  %s\n", line)
	}
}

func yamlScalarString(value string) string {
	data, err := yaml.Marshal(value)
	if err != nil {
		return strconv.Quote(value)
	}

	encoded := strings.TrimSuffix(string(data), "\n")
	if strings.Contains(encoded, "\n") {
		return strconv.Quote(value)
	}

	return encoded
}

func scalarString(value any) string {
	switch v := value.(type) {
	case bool:
		return strconv.FormatBool(v)
	case json.Number:
		return v.String()
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	default:
		data, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprint(v)
		}

		return string(data)
	}
}

func prettyJSON(raw []byte) string {
	var out bytes.Buffer
	if err := json.Indent(&out, raw, "", "  "); err != nil {
		return string(raw)
	}

	return out.String()
}

// ParseLog reads events from a YAML run log.
func ParseLog(r io.Reader) ([]Event, error) {
	decoder := yaml.NewDecoder(r)
	events := make([]Event, 0)

	for {
		var raw map[string]any

		err := decoder.Decode(&raw)
		if errors.Is(err, io.EOF) {
			return events, nil
		}

		if err != nil {
			return events, fmt.Errorf("engine.ParseLog: %w", err)
		}

		if len(raw) == 0 {
			continue
		}

		ev, convertErr := logEventFromMap(raw)
		if convertErr != nil {
			return events, fmt.Errorf("engine.ParseLog: %w", convertErr)
		}

		events = append(events, ev)
	}
}

func logEventFromMap(raw map[string]any) (Event, error) {
	ev := make(Event, len(raw))

	for key, value := range raw {
		switch key {
		case "headers", "stderr":
			ev[key] = logLinesValue(value)
		case "vars":
			ev[key] = logStringsValue(value)
		case "command", "body", "out":
			if text, ok := value.(string); ok {
				ev[key] = strings.TrimSuffix(text, "\n")

				continue
			}

			ev[key] = value
		default:
			ev[key] = value
		}
	}

	if ev.Type() == "" {
		return nil, fmt.Errorf("%w: missing event type", ErrInvalidEvent)
	}

	return ev, nil
}

func logLinesValue(value any) []string {
	switch v := value.(type) {
	case string:
		if v == "" {
			return []string{}
		}

		return strings.Split(strings.TrimRight(v, "\n"), "\n")
	case []any:
		items := make([]string, 0, len(v))
		for _, item := range v {
			items = append(items, fmt.Sprint(item))
		}

		return items
	default:
		return []string{}
	}
}

func logStringsValue(value any) []string {
	switch v := value.(type) {
	case string:
		if v == "" {
			return []string{}
		}

		return []string{v}
	case []any:
		items := make([]string, 0, len(v))
		for _, item := range v {
			items = append(items, fmt.Sprint(item))
		}

		return items
	default:
		return []string{}
	}
}
