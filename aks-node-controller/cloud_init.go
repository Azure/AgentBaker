package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Azure/agentbaker/aks-node-controller/parser"
	"github.com/Azure/agentbaker/aks-node-controller/pkg/nodeconfigutils"
)

const (
	initCloudScriptPath = "/opt/azure/containers/init-aks-cloud.sh"
	initCloudMarkerPath = "/run/aks/init-aks-cloud.done"
	// nativeCloudInitFeature in enabled_features.sh opts AKSNodeConfig nodes into the native initializer.
	nativeCloudInitFeature = "ENABLE_NATIVE_CLOUD_INIT"
	// Older NBC commands run the initializer unconditionally and cannot consume the handoff.
	nbcCloudInitGuard = `if [ -f "${INIT_AKS_CLOUD_FILEPATH}" ] && [ ! -f "/run/aks/init-aks-cloud.done" ]; then`
)

type cloudInitConfig struct {
	Location          string
	RepoDepotEndpoint string
	Timeout           time.Duration
}

func newCloudInitConfig(location, repoDepotEndpoint, cseTimeout string) (cloudInitConfig, error) {
	timeout, err := time.ParseDuration(cseTimeout + "s")
	if err != nil || timeout <= 0 {
		return cloudInitConfig{}, fmt.Errorf("invalid cloud initialization timeout %q", cseTimeout)
	}
	return cloudInitConfig{Location: location, RepoDepotEndpoint: repoDepotEndpoint, Timeout: timeout}, nil
}

// nativeCloudInitConfig reads the settings that the CSE command would use from AKSNodeConfig.
func nativeCloudInitConfig(path string) (cloudInitConfig, error) {
	if path == "" {
		return cloudInitConfig{}, errors.New("--provision-config or --nbc-cmd is required")
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return cloudInitConfig{}, fmt.Errorf("read provision config: %w", err)
	}
	config, err := nodeconfigutils.UnmarshalConfigurationV1(content)
	if err != nil {
		return cloudInitConfig{}, fmt.Errorf("decode provision config: %w", err)
	}
	location, endpoint := parser.CloudInitializationSettings(config)
	return newCloudInitConfig(location, endpoint, parser.GetCSETimeout(int(config.GetCseTimeout())))
}

func nbcCloudInitializationSettings(path string) (string, string, bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", "", false, fmt.Errorf("stat NBC command: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", "", false, fmt.Errorf("NBC command must be a regular file: %s", path)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return "", "", false, fmt.Errorf("read NBC command: %w", err)
	}
	if !strings.Contains(string(content), nbcCloudInitGuard) {
		return "", "", false, nil
	}
	settings := parseEnvVarsFromNBCCmdContent(string(content))
	location, hasLocation := settings["LOCATION"]
	endpoint, hasEndpoint := settings["REPO_DEPOT_ENDPOINT"]
	if !hasLocation || !hasEndpoint {
		return "", "", false, fmt.Errorf("NBC command is missing cloud initialization settings")
	}
	return location, endpoint, true, nil
}

// initializeCloud runs before hotfix acquisition so that custom clouds can reach RepoDepot.
// NBC provisioning runs the shell initializer. AKSNodeConfig provisioning runs it too unless
// enabled_features.sh sets ENABLE_NATIVE_CLOUD_INIT=true: the native initializer runs from the VHD
// before hotfix acquisition, so the feature lets it be turned off without a new VHD.
// The marker makes the provisioning CSE command skip init-aks-cloud.sh. Without it, for example
// after a failure, provisioning runs the VHD's init-aks-cloud.sh as it did before this handoff.
func (a *App) initializeCloud(ctx context.Context, flags ProvisionFlags, scriptPath, markerPath, featuresPath string) error {
	if flags.NBCCmd == "" {
		config, err := nativeCloudInitConfig(flags.ProvisionConfig)
		if err != nil {
			return err
		}
		if !nativeCloudInitEnabled(featuresPath) {
			slog.Info("native cloud initialization is not enabled; running init-aks-cloud.sh", "feature", nativeCloudInitFeature)
			return a.runCloudInitScript(ctx, scriptPath, markerPath, config.Location, config.RepoDepotEndpoint)
		}
		err = a.runNativeCloudInitialization(ctx, config)
		if err == nil && writeCloudInitMarker(markerPath) {
			return nil
		}
		if errors.Is(err, errUnsupportedCloudOS) {
			// Native initialization changed nothing, so run the script now and keep hotfix acquisition.
			slog.Info("native cloud initialization does not support this OS; running init-aks-cloud.sh", "error", err)
			return a.runCloudInitScript(ctx, scriptPath, markerPath, config.Location, config.RepoDepotEndpoint)
		}
		// Without the marker, provisioning runs init-aks-cloud.sh, which replaces only its own refresh
		// cron entry. Remove the native entry even if ctx is canceled, because the script still runs.
		cleanup := &cloudInitializer{run: a.cmdRun}
		cleanup.removeNativeRefreshCron(context.WithoutCancel(ctx))
		return err
	}

	location, endpoint, supported, err := nbcCloudInitializationSettings(flags.NBCCmd)
	if err != nil {
		return err
	}
	if !supported {
		slog.Info("NBC command does not support the cloud initialization handoff; retaining existing hotfix ordering")
		return nil
	}
	return a.runCloudInitScript(ctx, scriptPath, markerPath, location, endpoint)
}

// runCloudInitScript runs init-aks-cloud.sh and creates the marker after it succeeds.
func (a *App) runCloudInitScript(ctx context.Context, scriptPath, markerPath, location, endpoint string) error {
	// The path is fixed by the caller and the cloud settings are passed as environment values.
	cmd := exec.CommandContext(ctx, scriptPath) // #nosec G204
	cmd.Env = append(os.Environ(), "LOCATION="+location, "REPO_DEPOT_ENDPOINT="+endpoint)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := a.cmdRun(cmd); err != nil {
		return fmt.Errorf("initialize cloud: %w", err)
	}
	writeCloudInitMarker(markerPath)
	return nil
}

// nativeCloudInitEnabled reports whether the enabled-features file sets nativeCloudInitFeature to the
// literal "true". Like the launcher, it lets the last entry win. A missing or unreadable file leaves
// the feature disabled.
func nativeCloudInitEnabled(path string) bool {
	content, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("failed to read enabled features; treating them as disabled", "path", path, "error", err)
		}
		return false
	}
	enabled := false
	for line := range strings.SplitSeq(string(content), "\n") {
		if name, value, _ := strings.Cut(line, "="); name == nativeCloudInitFeature {
			enabled = value == "true"
		}
	}
	return enabled
}

func (a *App) runNativeCloudInitialization(ctx context.Context, config cloudInitConfig) error {
	if a.initializeNativeCloud != nil {
		return a.initializeNativeCloud(ctx, config)
	}
	initializer := newCloudInitializer(a)
	defer initializer.close()
	return initializer.initialize(ctx, config)
}

// writeCloudInitMarker reports whether it created the marker.
func writeCloudInitMarker(path string) bool {
	err := os.MkdirAll(filepath.Dir(path), 0755)
	if err == nil {
		err = os.WriteFile(path, nil, 0600)
	}
	if err != nil {
		slog.Warn("failed to create cloud initialization marker; provisioning will initialize again", "error", err)
	}
	return err == nil
}

func (c *cloudInitializer) initialize(ctx context.Context, config cloudInitConfig) error {
	initCtx, cancel := context.WithTimeout(ctx, config.Timeout)
	defer cancel()
	return c.withEvent("CloudInitialization", func() error {
		location, err := normalizeCloudLocation(config.Location)
		if err != nil {
			return err
		}
		platform, err := c.platform()
		if err != nil {
			return err
		}
		eligible, err := c.refresh(initCtx, platform, location)
		if err != nil {
			return err
		}
		// Like init-aks-cloud.sh, configure repositories before scheduling certificate refresh.
		repositoryErr := c.withEvent("CloudRepositoryInitialization", func() error {
			return c.initializeRepositories(initCtx, platform, config.RepoDepotEndpoint)
		})
		if errors.Is(repositoryErr, errCloudRepositoryCacheRefresh) {
			if contextErr := initCtx.Err(); contextErr != nil {
				return contextErr
			}
			// The shell reports cache-refresh failures without propagating them to CSE.
			slog.Warn("RepoDepot package cache refresh failed, continuing cloud initialization", "error", repositoryErr)
		} else if repositoryErr != nil {
			return repositoryErr
		}
		if !eligible {
			return nil
		}
		if err := c.installRefreshSchedule(initCtx, platform, location); err != nil {
			return fmt.Errorf("schedule Azure cloud certificate refresh: %w", err)
		}
		return nil
	})
}
