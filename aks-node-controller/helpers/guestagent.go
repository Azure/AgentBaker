package helpers

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// EventLevel represents the severity level of a guest agent event.
type EventLevel string

const (
	eventTimestampFormat = "2006-01-02 15:04:05.000"

	// EventLevelInformational indicates a successful operation or informational message.
	EventLevelInformational EventLevel = "Informational"
	// EventLevelError indicates a failure or error condition.
	EventLevelError EventLevel = "Error"
)

// GuestAgentEvent represents an event to be logged for the Azure VM guest agent.
type GuestAgentEvent struct {
	Timestamp   string `json:"Timestamp"`
	OperationId string `json:"OperationId"`
	Version     string `json:"Version"`
	TaskName    string `json:"TaskName"`
	EventLevel  string `json:"EventLevel"`
	Message     string `json:"Message"`
	EventPid    string `json:"EventPid"`
	EventTid    string `json:"EventTid"`
}

// NewGuestAgentEvent preserves the full task name and message, including structured JSON.
func NewGuestAgentEvent(taskName, message string, level EventLevel, startTime, endTime time.Time) GuestAgentEvent {
	return GuestAgentEvent{
		Timestamp:   startTime.Format(eventTimestampFormat),
		OperationId: endTime.Format(eventTimestampFormat),
		Version:     "1.23",
		TaskName:    taskName,
		EventLevel:  string(level),
		Message:     message,
		EventPid:    "0",
		EventTid:    "0",
	}
}

// EventLogger writes guest agent events to a directory.
type EventLogger struct {
	Dir string
}

// NewEventLogger creates an EventLogger that writes to the specified directory.
func NewEventLogger(dir string) *EventLogger {
	return &EventLogger{Dir: dir}
}

// LogEvent adds the ANC task prefix and timing suffix to a text event.
func (l *EventLogger) LogEvent(taskName, message string, eventLevel EventLevel, startTime, endTime time.Time) {
	event := NewGuestAgentEvent("AKS.AKSNodeController."+taskName, message, eventLevel, startTime, endTime)
	if message != "" {
		event.Message += " | "
	}
	event.Message += fmt.Sprintf("startTime=%s endTime=%s durationMs=%d",
		event.Timestamp, event.OperationId, endTime.Sub(startTime).Milliseconds())

	if _, err := l.WriteEvent(event); err != nil {
		slog.Error("failed to write guest agent event file", "path", l.Dir, "error", err)
	}
}

// WriteEvent publishes an event without changing its task name or message.
func (l *EventLogger) WriteEvent(event GuestAgentEvent) (string, error) {
	if l.Dir == "" {
		return "", fmt.Errorf("empty events directory")
	}
	dir, err := filepath.Abs(l.Dir)
	if err != nil {
		return "", fmt.Errorf("resolve events directory: %w", err)
	}
	// Stage outside the watched directory so the guest agent never sees a partial event.
	parent := filepath.Dir(dir)
	if parent == dir {
		return "", fmt.Errorf("events directory %s has no distinct parent directory", dir)
	}
	if err = os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create events directory: %w", err)
	}
	data, err := json.Marshal(event)
	if err != nil {
		return "", fmt.Errorf("marshal guest agent event: %w", err)
	}
	tmp, err := os.CreateTemp(parent, ".guest-agent-event-*")
	if err != nil {
		return "", fmt.Errorf("stage guest agent event: %w", err)
	}
	if _, err = tmp.Write(data); err == nil {
		// Event log files must be readable by Azure monitoring services.
		err = tmp.Chmod(0o644)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return "", fmt.Errorf("write guest agent event: %w", err)
	}
	path := filepath.Join(dir, fmt.Sprintf("%d%d.json", time.Now().UnixNano(), os.Getpid()))
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return "", fmt.Errorf("publish guest agent event: %w", err)
	}
	return path, nil
}

// Events reads all guest agent event files from the directory.
// Events are returned in filename order (which corresponds to creation time since
// filenames are nanosecond timestamps). This method is primarily useful for testing.
func (l *EventLogger) Events() []GuestAgentEvent {
	files, err := os.ReadDir(l.Dir)
	if err != nil {
		slog.Error("failed to read events directory", "path", l.Dir, "error", err)
		return nil
	}

	var events []GuestAgentEvent
	for _, file := range files {
		if file.IsDir() || filepath.Ext(file.Name()) != ".json" {
			continue
		}

		data, err := os.ReadFile(filepath.Join(l.Dir, file.Name()))
		if err != nil {
			slog.Error("failed to read event file", "file", file.Name(), "error", err)
			return nil
		}

		var event GuestAgentEvent
		if err := json.Unmarshal(data, &event); err != nil {
			slog.Error("failed to unmarshal event file", "file", file.Name(), "error", err)
			return nil
		}

		events = append(events, event)
	}

	return events
}
