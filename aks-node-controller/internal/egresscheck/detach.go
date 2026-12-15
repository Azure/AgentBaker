package egresscheck

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"time"
)

const inlineFallbackTimeout = 15 * time.Second

// LaunchOptions configures detached (systemd-run) or bounded inline execution of egress-check.
type LaunchOptions struct {
	ConfigDir, EventsDir string
	Inline               bool
	systemdRunPath       string
	imdsURL              string
}

// LaunchDetached launches egress-check via `systemd-run --no-block --collect --quiet` using
// a mode-0600 handoff file under opts.ConfigDir. When opts.Inline is true, or if systemd-run
// is unavailable or fails, it runs synchronously with a 15s cap instead.
func LaunchDetached(ctx context.Context, cfg Config, opts LaunchOptions) error {
	if reason := cfg.skipReason(); reason != "" {
		slog.Info("skipping egress-check launch", "reason", reason)
		return nil
	}
	// Snapshot parent proxy env once so systemd-run children and inline runs see identical config.
	proxy := effectiveProxyConfig(cfg)
	cfg.HTTPProxy, cfg.HTTPSProxy, cfg.NoProxy, cfg.ProxyResolved = proxy.HTTPProxy, proxy.HTTPSProxy, proxy.NoProxy, true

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
		data, err := json.Marshal(cfg)
		if err != nil {
			return fmt.Errorf("marshal egress-check config: %w", err)
		}
		tmpPath, err := writeTempFile(opts.ConfigDir, "egress-check-*.json", data, 0o600)
		if err != nil {
			return err
		}
		if err = startViaSystemdRun(ctx, systemdRun, exePath, []string{"egress-check", "--config-file", tmpPath, "--delete-config"}); err == nil {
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
	runConfig(inlineCtx, cfg, Options{EventsDir: opts.EventsDir, imdsURL: opts.imdsURL})
}

func startViaSystemdRun(ctx context.Context, systemdRun, exePath string, childArgs []string) error {
	unitName := fmt.Sprintf("aks-egress-check-%d", time.Now().UnixNano())
	args := append([]string{"--no-block", "--collect", "--quiet", "--unit=" + unitName, "--", exePath}, childArgs...)
	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := exec.CommandContext(runCtx, systemdRun, args...).Run(); err != nil {
		return fmt.Errorf("systemd-run %s: %w", unitName, err)
	}
	return nil
}
