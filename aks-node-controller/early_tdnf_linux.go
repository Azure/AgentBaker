//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

const tdnfTrustBundle = "/etc/pki/tls/certs/ca-bundle.trust.crt"

func configureTdnfMountNamespace(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNS}
}

func mountTdnfProxyCA(bundle string) error {
	selfNS, err := os.Readlink("/proc/self/ns/mnt")
	if err != nil {
		return fmt.Errorf("read tdnf mount namespace: %w", err)
	}
	parentNS, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(os.Getppid()), "ns/mnt"))
	if err != nil {
		return fmt.Errorf("read parent mount namespace: %w", err)
	}
	if selfNS == parentNS {
		return fmt.Errorf("tdnf requires a separate mount namespace")
	}
	if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("make tdnf mount namespace private: %w", err)
	}
	if err := syscall.Mount(bundle, tdnfTrustBundle, "", syscall.MS_BIND, ""); err != nil {
		return fmt.Errorf("mount temporary tdnf CA bundle: %w", err)
	}
	return nil
}

func execTdnf(version string) error {
	path, err := exec.LookPath("tdnf")
	if err != nil {
		return fmt.Errorf("locate tdnf: %w", err)
	}
	args := []string{"tdnf", "install", "-y", "--refresh", "--allowerasing", "aks-node-controller-" + version}
	// Replace the helper so the parent can terminate tdnf on timeout.
	if err := syscall.Exec(path, args, os.Environ()); err != nil {
		return fmt.Errorf("execute tdnf: %w", err)
	}
	return nil
}
