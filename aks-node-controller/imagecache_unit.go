package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/urfave/cli/v3"
)

type imageCacheUnitStatus struct {
	SchemaVersion int               `json:"schemaVersion"`
	BootID        string            `json:"bootID"`
	InvocationID  string            `json:"invocationID"`
	RecordedAt    time.Time         `json:"recordedAt"`
	Unit          string            `json:"unit"`
	SelectedANC   string            `json:"selectedANC"`
	Source        string            `json:"source"`
	InputMode     string            `json:"inputMode"`
	InputPath     string            `json:"inputPath"`
	ServiceResult string            `json:"serviceResult"`
	ExitCode      string            `json:"exitCode"`
	ExitStatus    string            `json:"exitStatus"`
	Properties    map[string]string `json:"properties"`
	WorkerOutcome string            `json:"workerOutcome"`
	CaptureError  string            `json:"captureError,omitempty"`
}

func imageCacheBootID() string {
	data, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(data))
}

func (a *App) imageCacheUnitCommand() *cli.Command {
	return &cli.Command{
		Name: "image-cache-unit-status", Usage: "Retain allowlisted image-prefetch unit lifecycle evidence",
		Flags: []cli.Flag{&cli.StringFlag{Name: "unit", Value: "aks-image-prefetch.service"}},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			return a.recordImageCacheUnit(ctx, cmd.String("unit"))
		},
	}
}

func (a *App) recordImageCacheUnit(ctx context.Context, unit string) error {
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	result := imageCacheUnitStatus{
		SchemaVersion: 1, BootID: imageCacheBootID(), InvocationID: os.Getenv("INVOCATION_ID"),
		RecordedAt: time.Now().UTC(), Unit: unit, SelectedANC: binary, Source: "image-cache",
		InputMode: os.Getenv("ANC_IMAGE_CACHE_MODE"), InputPath: os.Getenv("ANC_IMAGE_CACHE_INPUT"),
		ServiceResult: os.Getenv("SERVICE_RESULT"), ExitCode: os.Getenv("EXIT_CODE"), ExitStatus: os.Getenv("EXIT_STATUS"),
		Properties: map[string]string{}, WorkerOutcome: "missing",
	}
	allowed := []string{
		"Id", "InvocationID", "MainPID", "ExecMainPID", "ExecMainCode", "ExecMainStatus",
		"ExecMainStartTimestampMonotonic", "ExecMainExitTimestampMonotonic",
		"ActiveEnterTimestampMonotonic", "InactiveEnterTimestampMonotonic",
		"RuntimeMaxUSec", "TimeoutStartUSec", "TimeoutStopUSec", "KillMode", "ControlGroup", "Result",
		"Type", "RemainAfterExit", "UMask", "Before", "After", "Requires", "Wants", "BindsTo", "PartOf",
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// #nosec G204 G702 -- Read-only systemctl show; the unit is a separate argument after --.
	data, err := exec.CommandContext(ctx, "systemctl", "show", "--no-pager", "--property="+strings.Join(allowed, ","), "--", unit).Output()
	if err != nil {
		result.CaptureError = fmt.Sprintf("reading systemd lifecycle: %v", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(line, "=")
		for _, name := range allowed {
			if ok && key == name {
				result.Properties[key] = value
				break
			}
		}
	}
	statusPath := a.imageCacheStatusPath
	if statusPath == "" {
		statusPath = defaultImageCacheStatus
	}
	workerData, readErr := os.ReadFile(statusPath)
	var worker imageCacheStatus
	if readErr == nil && json.Unmarshal(workerData, &worker) == nil &&
		worker.BootID == result.BootID && worker.InvocationID == result.InvocationID {
		result.WorkerOutcome = worker.Outcome
	}
	path := a.imageCacheUnitStatusPath
	if path == "" {
		path = "/opt/azure/containers/image-cache-unit-status.json"
	}
	return writeImageCacheJSON(path, result)
}
