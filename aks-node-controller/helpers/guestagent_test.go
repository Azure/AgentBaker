package helpers

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEventLogger_Log(t *testing.T) {
	logger := NewEventLogger(t.TempDir())
	logger.LogEvent("Provision", "Starting", EventLevelError,
		time.Date(2099, 2, 3, 10, 30, 45, 0, time.UTC),
		time.Date(2099, 2, 3, 10, 35, 50, 0, time.UTC))
	logger.LogEvent("Provision", "Completed", EventLevelInformational, time.Now(), time.Now())

	events := logger.Events()
	require.Len(t, events, 2)

	assert.Equal(t, "AKS.AKSNodeController.Provision", events[0].TaskName)
	assert.Equal(t, "Error", events[0].EventLevel)
	assert.Contains(t, events[0].Message, "Starting")
	assert.Contains(t, events[0].Message, "durationMs=305000")
	assert.Equal(t, "2099-02-03 10:30:45.000", events[0].Timestamp)
	assert.Equal(t, "2099-02-03 10:35:50.000", events[0].OperationId)
	assert.Equal(t, "1.23", events[0].Version)
	assert.Equal(t, "0", events[0].EventPid)
	assert.Equal(t, "0", events[0].EventTid)
}

func TestEventLogger_WriteEvent(t *testing.T) {
	parent := t.TempDir()
	logger := NewEventLogger(filepath.Join(parent, "events"))
	now := time.Now()
	logger.LogEvent("Provision", "", EventLevelInformational, now, now)
	event := NewGuestAgentEvent("AKS.CSE.example", `{"ok":true}`, EventLevelInformational, now, now)
	written, err := logger.WriteEvent(event)
	require.NoError(t, err)
	assert.Regexp(t, `^[0-9]+\.json$`, filepath.Base(written))
	assert.Equal(t, logger.Dir, filepath.Dir(written))
	entries, err := os.ReadDir(parent)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no staging files should remain")
	if runtime.GOOS != "windows" {
		info, statErr := os.Stat(written)
		require.NoError(t, statErr)
		assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())
	}

	events := logger.Events()
	require.Len(t, events, 2)
	assert.Equal(t, "startTime="+events[0].Timestamp+" endTime="+events[0].OperationId+" durationMs=0", events[0].Message)
	assert.Equal(t, event, events[1])

	t.Chdir(logger.Dir)
	dotPath, err := NewEventLogger(".").WriteEvent(event)
	require.NoError(t, err)
	assert.True(t, filepath.IsAbs(dotPath))
	_, err = NewEventLogger("").WriteEvent(event)
	require.ErrorContains(t, err, "empty events directory")
	_, err = NewEventLogger(filepath.VolumeName(parent) + string(filepath.Separator)).WriteEvent(event)
	require.ErrorContains(t, err, "has no distinct parent directory")
}

func TestEventLogger_DoesNotStageInWatchedDirectory(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires Unix directory permissions")
	}
	parent := t.TempDir()
	logger := NewEventLogger(filepath.Join(parent, "events"))
	require.NoError(t, os.Mkdir(logger.Dir, 0o755))
	require.NoError(t, os.Chmod(parent, 0o555))
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	_, err := logger.WriteEvent(NewGuestAgentEvent("AKS.CSE.example", "{}", EventLevelInformational, time.Now(), time.Now()))
	require.Error(t, err)
	entries, err := os.ReadDir(logger.Dir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestEventLogger_Events_EmptyDirectory(t *testing.T) {
	logger := NewEventLogger(t.TempDir())
	events := logger.Events()
	assert.Empty(t, events)
}
