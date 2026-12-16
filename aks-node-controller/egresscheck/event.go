package egresscheck

import (
	"encoding/json"
	"time"

	"github.com/Azure/agentbaker/aks-node-controller/helpers"
)

const (
	defaultTaskName    = "AKS.CSE.egressCheck"
	eventSchemaVersion = 1
)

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

func buildEvent(azEnvironment string, result probeResult, startTime, endTime time.Time) helpers.GuestAgentEvent {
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
	return helpers.NewGuestAgentEvent(defaultTaskName, string(msgBytes), level, startTime, endTime)
}
