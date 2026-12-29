package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestImageCacheUnitStatusAllowlistAndInvocationBinding(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "systemctl")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\nprintf '%s\\n' 'ExecMainStatus=0' 'Environment=secret' 'ControlGroup=/unit' "+
		"'Type=exec' 'RemainAfterExit=no' 'UMask=0077' 'Before=shutdown.target' 'After=basic.target' 'Requires=basic.target' "+
		"'Wants=' 'BindsTo=' 'PartOf='\n"), 0700))
	t.Setenv("PATH", dir)
	t.Setenv("INVOCATION_ID", "current")
	t.Setenv("SERVICE_RESULT", "success")
	t.Setenv("ANC_IMAGE_CACHE_MODE", "json")
	t.Setenv("ANC_IMAGE_CACHE_INPUT", "/trusted/config.json")
	app := &App{imageCacheStatusPath: filepath.Join(dir, "worker.json"), imageCacheUnitStatusPath: filepath.Join(dir, "unit.json")}
	for _, invocation := range []string{"stale", "current"} {
		require.NoError(t, app.writeImageCacheStatus(imageCacheStatus{
			BootID: imageCacheBootID(), InvocationID: invocation, Outcome: "failed",
		}))
		require.NoError(t, app.recordImageCacheUnit(t.Context(), "aks-image-prefetch.service"))
		data, err := os.ReadFile(app.imageCacheUnitStatusPath)
		require.NoError(t, err)
		require.NotContains(t, string(data), "secret")
		var result imageCacheUnitStatus
		require.NoError(t, json.Unmarshal(data, &result))
		require.Equal(t, "0", result.Properties["ExecMainStatus"])
		require.NotContains(t, result.Properties, "Environment")
		require.Equal(t, "exec", result.Properties["Type"])
		require.Equal(t, "no", result.Properties["RemainAfterExit"])
		require.Equal(t, "0077", result.Properties["UMask"])
		for _, name := range []string{"Before", "After", "Requires", "Wants", "BindsTo", "PartOf"} {
			require.Contains(t, result.Properties, name, "retain even empty dependency properties")
		}
		if invocation == "current" {
			require.Equal(t, "failed", result.WorkerOutcome, "fail-open exit zero is not worker success")
		} else {
			require.Equal(t, "missing", result.WorkerOutcome, "never attribute a previous invocation's result")
		}
	}
}
