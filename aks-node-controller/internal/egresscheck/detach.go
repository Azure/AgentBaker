package egresscheck

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

const inlineFallbackTimeout = 15 * time.Second

// LaunchOptions configures parent-to-child or inline execution of egress-check.
type LaunchOptions struct {
	// ConfigDir is where the 0600 JSON handoff file is written (e.g. /run/aks).
	ConfigDir string
	// EventsDir is the telemetry output directory used when running inline
	// (either when Inline is true or when systemd-run is unavailable or fails).
	// Detached child processes launched via systemd-run resolve the default events
	// directory themselves without parent-to-child --events-dir forwarding.
	EventsDir string
	// Inline runs the bounded probe synchronously in the caller process without
	// writing a handoff file or calling systemd-run. Used on non-zero CSE exits so
	// failure telemetry is emitted before provisioning failure reporting allows VM teardown.
	Inline bool

	// systemdRunPath and imdsURL override host defaults in tests.
	systemdRunPath string
	imdsURL        string
}

// LaunchDetached launches egress-check detached via `systemd-run --no-block --collect --quiet`
// using a mode-0600 temp file under opts.ConfigDir. When opts.Inline is true, it skips
// the handoff file and systemd-run and runs the bounded probe synchronously in the caller
// process. If systemd-run is unavailable or fails, it removes the handoff file and falls
// back to the same bounded inline execution so KillMode=control-group service teardown
// cannot reap a background child before telemetry is written or credentials are cleaned up.
func LaunchDetached(ctx context.Context, cfg Config, opts LaunchOptions) error {
	if reason := cfg.skipReason(); reason != "" {
		slog.Info("skipping egress-check launch", "reason", reason)
		return nil
	}

	// Capture parent process proxy env into cfg so a systemd-run transient
	// service (which inherits systemd's manager env) and inline runs see the exact same proxy config.
	proxy := effectiveProxyConfig(cfg)
	cfg.HTTPProxy = proxy.HTTPProxy
	cfg.HTTPSProxy = proxy.HTTPSProxy
	cfg.NoProxy = proxy.NoProxy
	cfg.ProxyResolved = true

	if opts.Inline {
		runInlineBounded(ctx, cfg, opts)
		return nil
	}

	if err := os.MkdirAll(opts.ConfigDir, 0o755); err != nil {
		return fmt.Errorf("create egress-check config directory %s: %w", opts.ConfigDir, err)
	}

	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable path: %w", err)
	}

	systemdRun := opts.systemdRunPath
	if systemdRun == "" {
		systemdRun, _ = exec.LookPath("systemd-run")
	}

	if systemdRun != "" {
		tmpPath, err := writeConfigHandoff(opts.ConfigDir, cfg)
		if err != nil {
			return err
		}
		childArgs := []string{"egress-check", "--config-file", tmpPath, "--delete-config"}
		if err = startViaSystemdRun(ctx, systemdRun, exePath, childArgs); err == nil {
			return nil
		}
		_ = os.Remove(tmpPath)
		slog.Warn("egress-check systemd-run launch failed; running bounded inline fallback", "error", err)
	} else {
		slog.Warn("systemd-run not found; running bounded inline egress-check fallback")
	}

	runInlineBounded(ctx, cfg, opts)
	return nil
}

func runInlineBounded(ctx context.Context, cfg Config, opts LaunchOptions) {
	inlineCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), inlineFallbackTimeout)
	defer cancel()
	runConfig(inlineCtx, cfg, Options{
		EventsDir: opts.EventsDir,
		imdsURL:   opts.imdsURL,
	})
}

func writeConfigHandoff(dir string, cfg Config) (string, error) {
	data, err := json.Marshal(cfg)
	if err != nil {
		return "", fmt.Errorf("marshal egress-check config: %w", err)
	}
	tmp, err := os.CreateTemp(dir, "egress-check-*.json")
	if err != nil {
		return "", fmt.Errorf("create egress-check config temp file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err = tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("write egress-check config temp file: %w", err)
	}
	if err = tmp.Close(); err != nil {
		return "", fmt.Errorf("close egress-check config temp file: %w", err)
	}
	cleanup = false
	return filepath.Clean(tmpPath), nil
}

func startViaSystemdRun(ctx context.Context, systemdRun, exePath string, childArgs []string) error {
	unitName := fmt.Sprintf("aks-egress-check-%d", time.Now().UnixNano())
	args := []string{
		"--no-block",
		"--collect",
		"--quiet",
		"--unit=" + unitName,
		"--",
		exePath,
	}
	args = append(args, childArgs...)

	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(runCtx, systemdRun, args...)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("systemd-run %s: %w", unitName, err)
	}
	return nil
}
