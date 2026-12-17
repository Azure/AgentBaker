package main

import "os/exec"

// configureCloudCommandCancellation is a no-op that keeps aks-node-controller building for
// Windows: cloud_runtime_unix.go kills the command's process group with Setpgid and
// syscall.Kill, which Windows does not have. Exec's default cancellation, which kills only the
// command process, is enough because Azure cloud initialization runs Linux-only tools (package
// managers, CA trust updates, systemd, and cron), so these commands never run on Windows nodes.
func configureCloudCommandCancellation(*exec.Cmd) {}
