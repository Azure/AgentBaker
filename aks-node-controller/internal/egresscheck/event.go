package egresscheck

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Azure/agentbaker/aks-node-controller/helpers"
)

const (
	defaultTaskName      = "AKS.CSE.egressCheck"
	eventVersion         = "1.23"
	eventTimestampFormat = "2006-01-02 15:04:05.000"
	eventSchemaVersion   = 1
)

// guestAgentEvent matches the exact WALinuxAgent JSON contract emitted by cse_helpers.sh.
// EventPid and EventTid are JSON integers (0), not strings, and Message is compact JSON
// with no "| startTime=..." suffix.
type guestAgentEvent struct {
	Timestamp   string `json:"Timestamp"`
	OperationId string `json:"OperationId"`
	TaskName    string `json:"TaskName"`
	Version     string `json:"Version"`
	EventPid    int    `json:"EventPid"`
	EventTid    int    `json:"EventTid"`
	EventLevel  string `json:"EventLevel"`
	Message     string `json:"Message"`
}

// eventMessage is the compact JSON payload encoded inside guestAgentEvent.Message.
type eventMessage struct {
	AzEnvironment string   `json:"AzEnvironment"`
	Checked       []string `json:"Checked"`
	Blocked       []string `json:"Blocked"`
	Skipped       bool     `json:"Skipped"`
	Incomplete    []string `json:"Incomplete"`
	SchemaVersion int      `json:"SchemaVersion"`
}

// buildEvent constructs the exact WALinuxAgent event for a probe run.
func buildEvent(azEnvironment string, result probeResult, startTime, endTime time.Time) guestAgentEvent {
	checked := result.checked
	if checked == nil {
		checked = []string{}
	}
	blocked := result.blocked
	if blocked == nil {
		blocked = []string{}
	}
	incomplete := result.incomplete
	if incomplete == nil {
		incomplete = []string{}
	}

	msgPayload := eventMessage{
		AzEnvironment: azEnvironment,
		Checked:       checked,
		Blocked:       blocked,
		Skipped:       len(checked) == 0,
		Incomplete:    incomplete,
		SchemaVersion: eventSchemaVersion,
	}
	//nolint:errchkjson // eventMessage holds only string, []string, bool, and int fields, so json.Marshal cannot fail.
	msgBytes, _ := json.Marshal(msgPayload)

	level := helpers.EventLevelInformational
	if len(blocked) > 0 {
		level = helpers.EventLevelError
	}

	return guestAgentEvent{
		Timestamp:   startTime.Format(eventTimestampFormat),
		OperationId: endTime.Format(eventTimestampFormat),
		TaskName:    defaultTaskName,
		Version:     eventVersion,
		EventPid:    0,
		EventTid:    0,
		EventLevel:  string(level),
		Message:     string(msgBytes),
	}
}

// writeEvent atomically writes event to <eventsDir>/<unixNano><pid>.json (mode 0644).
// The temp file is staged only in filepath.Dir(absEventsDir) — outside
// eventsDir itself, matching cse_helpers.sh — so WALinuxAgent never observes a partial
// or non-digit file inside eventsDir.
func writeEvent(eventsDir string, event guestAgentEvent) (string, error) {
	absDir, err := filepath.Abs(eventsDir)
	if err != nil {
		return "", fmt.Errorf("resolve events directory %s: %w", eventsDir, err)
	}
	stageDir := filepath.Dir(absDir)
	if stageDir == absDir {
		return "", fmt.Errorf("events directory %s has no distinct parent directory", absDir)
	}
	if err = os.MkdirAll(absDir, 0o755); err != nil {
		return "", fmt.Errorf("create events directory %s: %w", absDir, err)
	}

	data, err := json.Marshal(event)
	if err != nil {
		return "", fmt.Errorf("marshal guest agent event: %w", err)
	}

	// Stage strictly in parent directory so WALinuxAgent's scanner never sees the temp file.
	tmp, err := os.CreateTemp(stageDir, ".egress-check-*")
	if err != nil {
		return "", fmt.Errorf("create temp event file in %s: %w", stageDir, err)
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err = tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("write temp event file: %w", err)
	}
	if err = tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("chmod temp event file: %w", err)
	}
	if err = tmp.Close(); err != nil {
		return "", fmt.Errorf("close temp event file: %w", err)
	}

	// Filename basename must stay digits-only for WALinuxAgent to collect it.
	filename := fmt.Sprintf("%d%d.json", time.Now().UnixNano(), os.Getpid())
	finalPath := filepath.Join(absDir, filename)
	if err = os.Rename(tmpPath, finalPath); err != nil {
		return "", fmt.Errorf("rename event file into place: %w", err)
	}
	cleanupTmp = false
	return finalPath, nil
}
