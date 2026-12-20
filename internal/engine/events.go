package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const (
	// StatusSuccess is the run_done status of a successful run.
	StatusSuccess = "success"
	// StatusFailed is the run_done status of a failed run.
	StatusFailed = "failed"
	// StatusCanceled is the run_done status of a canceled run.
	StatusCanceled = "canceled"
)

// ErrInvalidScenario signals scenario validation or compilation errors.
var ErrInvalidScenario = errors.New("invalid scenario")

// ErrInvalidEvent signals a malformed event line produced by a script.
var ErrInvalidEvent = errors.New("invalid event")

// Event is a single run event serialized to JSONL for logs and SSE.
type Event map[string]any

// Type returns the event type.
func (e Event) Type() string {
	s, _ := e["type"].(string)

	return s
}

// Step returns the event step name.
func (e Event) Step() string {
	s, _ := e["step"].(string)

	return s
}

// Status returns the event status field.
func (e Event) Status() string {
	s, _ := e["status"].(string)

	return s
}

// ErrorText returns the event error/message field.
func (e Event) ErrorText() string {
	s, _ := e["error"].(string)

	return s
}

// JSON marshals the event to a single JSON line.
func (e Event) JSON() ([]byte, error) {
	data, err := json.Marshal(e)
	if err != nil {
		return nil, fmt.Errorf("engine.Event.JSON: %w", err)
	}

	return data, nil
}

func parseEvent(line []byte, now time.Time) (Event, error) {
	var ev Event
	if err := json.Unmarshal(line, &ev); err != nil {
		return nil, fmt.Errorf("engine.parseEvent: %w", err)
	}

	if ev == nil {
		return nil, fmt.Errorf("engine.parseEvent: %w", ErrInvalidEvent)
	}

	if _, ok := ev["time"]; !ok {
		ev["time"] = now.Format(time.RFC3339Nano)
	}

	return ev, nil
}

func newEvent(now time.Time, fields map[string]any) Event {
	ev := Event(fields)
	if _, ok := ev["time"]; !ok {
		ev["time"] = now.Format(time.RFC3339Nano)
	}

	return ev
}
