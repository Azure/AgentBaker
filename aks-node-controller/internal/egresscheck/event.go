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

// guestAgentEvent matches the WALinuxAgent JSON contract (integer EventPid/EventTid, compact JSON Message).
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

type eventMessage struct {
	AzEnvironment string   `json:"AzEnvironment"`
	Checked       []string `json:"Checked"`
	Blocked       []string `json:"Blocked"`
	Skipped       bool     `json:"Skipped"`
	Incomplete    []string `json:"Incomplete"`
	SchemaVersion int      `json:"SchemaVersion"`
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func buildEvent(azEnvironment string, result probeResult, startTime, endTime time.Time) guestAgentEvent {
	checked, blocked := nonNil(result.checked), nonNil(result.blocked)
	//nolint:errchkjson // eventMessage holds only string, []string, bool, and int fields.
	msgBytes, _ := json.Marshal(eventMessage{
		AzEnvironment: azEnvironment, Checked: checked, Blocked: blocked,
		Skipped: len(checked) == 0, Incomplete: nonNil(result.incomplete), SchemaVersion: eventSchemaVersion,
	})
	level := helpers.EventLevelInformational
	if len(blocked) > 0 {
		level = helpers.EventLevelError
	}
	return guestAgentEvent{
		Timestamp: startTime.Format(eventTimestampFormat), OperationId: endTime.Format(eventTimestampFormat),
		TaskName: defaultTaskName, Version: eventVersion, EventLevel: string(level), Message: string(msgBytes),
	}
}

// writeEvent atomically writes event to <eventsDir>/<unixNano><pid>.json (mode 0644),
// staging strictly in filepath.Dir(absDir) so WALinuxAgent never scans a temp file.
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
	tmpPath, err := writeTempFile(stageDir, ".egress-check-*", data, 0o644)
	if err != nil {
		return "", err
	}
	finalPath := filepath.Join(absDir, fmt.Sprintf("%d%d.json", time.Now().UnixNano(), os.Getpid()))
	if err = os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("rename event file into place: %w", err)
	}
	return finalPath, nil
}

func writeTempFile(dir, pattern string, data []byte, perm os.FileMode) (string, error) {
	tmp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Chmod(perm)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("write temp file %s: %w", tmpPath, err)
	}
	return tmpPath, nil
}
