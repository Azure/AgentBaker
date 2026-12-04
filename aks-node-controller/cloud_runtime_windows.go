package main

import "os/exec"

// configureCloudCommandCancellation keeps exec's default cancellation on Windows, which kills
// only the command process. Azure cloud initialization runs Linux-only tools (package managers,
// CA trust updates, systemd, and cron), so it never runs these commands on Windows nodes.
func configureCloudCommandCancellation(*exec.Cmd) {}
