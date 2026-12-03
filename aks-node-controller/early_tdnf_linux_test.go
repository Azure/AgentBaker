//go:build linux

package main

import (
	"os/exec"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEarlyTdnfUsesSeparateMountNamespace(t *testing.T) {
	cmd := exec.Command("tdnf")
	configureTdnfMountNamespace(cmd)
	require.NotNil(t, cmd.SysProcAttr)
	require.NotZero(t, cmd.SysProcAttr.Cloneflags&syscall.CLONE_NEWNS)
}

func TestEarlyTdnfRejectsSharedMountNamespace(t *testing.T) {
	err := mountTdnfProxyCA("/nonexistent")
	require.ErrorContains(t, err, "requires a separate mount namespace")
}
