package generalize

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

var imageLogNames = []string{
	"secure",
	"messages",
	"auth.log",
	"syslog",
	"wtmp",
	"btmp",
	"lastlog",
}

// sanitizeLogs runs after deprovision and agent installation, which can both write authentication
// records. The remaining SSH/sudo session must not repopulate these logs before image capture.
func (g *Generalizer) sanitizeLogs(ctx context.Context, _ map[string]string) error {
	// Discover optional syslog units first: stopping a missing unit would fail on journal-only images.
	output, err := g.runCmd(ctx, "systemctl", "list-unit-files", "--no-legend", "--no-pager",
		"rsyslog.service", "syslog-ng.service", "syslog.socket")
	if err != nil {
		return err
	}
	var units []string
	for line := range strings.SplitSeq(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "rsyslog.service", "syslog-ng.service", "syslog.socket":
			units = append(units, fields[0])
		}
	}
	if len(units) > 0 {
		// /run masks prevent socket activation until capture, without disabling logging on clones.
		args := append([]string{"mask", "--runtime", "--now"}, units...)
		if _, err = g.runCmd(ctx, "systemctl", args...); err != nil {
			return err
		}
	}

	// Keep journald running, but move subsequent messages to /run before removing persistent journals.
	// Vacuum alone leaves the active journal behind.
	if _, err = g.runCmd(ctx, "journalctl", "--relinquish-var"); err != nil {
		return err
	}
	if err = g.clearPersistentJournal(); err != nil {
		return err
	}

	logDir := g.path("/var/log")
	entries, err := os.ReadDir(logDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read log directory %s: %w", logDir, err)
	}
	for _, name := range imageLogNames {
		for _, entry := range entries {
			if !strings.HasPrefix(entry.Name(), name) || !entry.Type().IsRegular() {
				continue
			}
			path := filepath.Join(logDir, entry.Name())
			if entry.Name() != name {
				if err = os.Remove(path); err != nil {
					return fmt.Errorf("remove rotated log %s: %w", path, err)
				}
				continue
			}
			if err = os.Truncate(path, 0); err != nil {
				return fmt.Errorf("truncate log %s: %w", path, err)
			}
			// PAM/sshd write login history directly, without syslog. A transient bind mount
			// discards session-close writes; the image retains the original empty file and mode.
			if _, err = g.runCmd(ctx, "mount", "--bind", "/dev/null", path); err != nil {
				return err
			}
		}
	}
	return nil
}

func (g *Generalizer) clearPersistentJournal() error {
	dir := g.path("/var/log/journal")
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat journal directory %s: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("journal path %s is not a directory", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read journal directory %s: %w", dir, err)
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("remove journal %s: %w", path, err)
		}
	}
	return nil
}
