package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Azure/agentbaker/aks-node-controller/config"
)

const cloudRefreshService = `[Unit]
Description=Refresh Azure Custom Cloud CA certificates
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
ExecStart=%s
`

const cloudRefreshTimer = `[Unit]
Description=Daily refresh of Azure Custom Cloud CA certificates

[Timer]
OnCalendar=19:00
Persistent=true
RandomizedDelaySec=300

[Install]
WantedBy=timers.target
`

// installRefreshSchedule takes a location from normalizeCloudLocation. Like init-aks-cloud.sh, it
// schedules an empty location, which the refresh resolves to RCV1P.
func (c *cloudInitializer) installRefreshSchedule(ctx context.Context, platform cloudPlatform, location string) error {
	binary := c.executable
	if binary == "" {
		var err error
		binary, err = os.Executable()
		if err != nil {
			return err
		}
	}
	if !filepath.IsAbs(binary) || strings.ContainsAny(binary, "\"\\%\r\n") {
		return errors.New("invalid executable path for Azure cloud certificate refresh")
	}
	// Schedule the running binary because it implements refresh-cloud-certificates. A normalized
	// location needs no quoting, and --location= keeps an empty value in cron and systemd.
	command := strconv.Quote(binary) + " refresh-cloud-certificates --location=" + location
	if platform.ID == config.OSReleaseIDFlatcar || platform.ID == config.OSReleaseIDAzureContainerLinux {
		return c.installSystemdRefresh(ctx, command)
	}
	return c.installCronRefresh(ctx, command)
}

func (c *cloudInitializer) installSystemdRefresh(ctx context.Context, command string) error {
	if err := c.writeFile("/etc/systemd/system/azure-ca-refresh.service", []byte(fmt.Sprintf(cloudRefreshService, command))); err != nil {
		return err
	}
	if err := c.writeFile("/etc/systemd/system/azure-ca-refresh.timer", []byte(cloudRefreshTimer)); err != nil {
		return err
	}
	if _, err := c.command(ctx, nil, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	_, err := c.command(ctx, nil, "systemctl", "enable", "--now", "azure-ca-refresh.timer")
	return err
}

func (c *cloudInitializer) installCronRefresh(ctx context.Context, command string) error {
	existing, err := c.command(ctx, nil, "crontab", "-l")
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return contextErr
		}
		var exitErr interface{ ExitCode() int }
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || !strings.Contains(err.Error(), "no crontab for") {
			slog.Warn("could not read existing crontab, skipping Azure cloud certificate refresh schedule update", "error", err)
			return nil
		}
		existing = nil
	}
	var lines []string
	for line := range strings.SplitSeq(string(existing), "\n") {
		if strings.TrimSpace(line) == "" ||
			strings.Contains(line, "init-aks-cloud.sh") && strings.Contains(line, "ca-refresh") ||
			isNativeRefreshCron(line) {
			continue
		}
		lines = append(lines, line)
	}
	// Cron starts jobs with PATH=/usr/bin:/bin, which omits update-ca-certificates in /usr/sbin.
	lines = append(lines, "0 19 * * * PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin "+command)
	_, err = c.command(ctx, []byte(strings.Join(lines, "\n")+"\n"), "crontab", "-")
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return contextErr
		}
		slog.Warn("could not install Azure cloud certificate refresh cron job, continuing cloud initialization", "error", err)
	}
	return nil
}

func isNativeRefreshCron(line string) bool {
	return strings.Contains(line, "refresh-cloud-certificates") && strings.Contains(line, "aks-node-controller")
}

// removeNativeRefreshCron removes ANC's refresh cron entry before the init-aks-cloud.sh fallback,
// which replaces only its own cron entry. On Flatcar and ACL, ANC installs systemd units instead,
// and the fallback overwrites them.
func (c *cloudInitializer) removeNativeRefreshCron(ctx context.Context) {
	existing, err := c.command(ctx, nil, "crontab", "-l")
	if err != nil {
		// For example, root has no crontab, so there is no native entry.
		return
	}
	var kept strings.Builder
	removed := false
	for line := range strings.Lines(string(existing)) {
		if isNativeRefreshCron(line) {
			removed = true
			continue
		}
		kept.WriteString(line)
	}
	if !removed {
		return
	}
	if _, err := c.command(ctx, []byte(kept.String()), "crontab", "-"); err != nil {
		slog.Warn("could not remove native Azure cloud certificate refresh cron job before shell fallback", "error", err)
		return
	}
	slog.Info("removed native Azure cloud certificate refresh cron job before shell fallback")
}
