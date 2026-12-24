package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Azure/agentbaker/aks-node-controller/config"
	"github.com/Azure/agentbaker/aks-node-controller/helpers"
	"github.com/Masterminds/semver/v3"
)

const (
	defaultHotfixVersionPath = "/opt/azure/containers/aks-node-controller-hotfix.json"
	maxInstallRetries        = 5
	retryBackoff             = 3 * time.Second
	commandTimeout           = 60 * time.Second
	defaultAptSourcesDir     = "/etc/apt/sources.list.d"
	// vhdBinaryPath is where packer installs the VHD-baked binary.
	vhdBinaryPath = "/opt/azure/containers/aks-node-controller"
	// hotfixBinaryPath is where the hotfix binary is placed alongside the VHD-baked binary.
	// The wrapper script checks for this path and prefers it over the VHD-baked binary.
	hotfixBinaryPath = "/opt/azure/containers/aks-node-controller-hotfix"
	// pkgBinaryPath is where apt/dnf package installs the binary.
	pkgBinaryPath = "/usr/bin/aks-node-controller"
)

// downloadHotfix installs the requested hotfix and stages it alongside the VHD-baked binary.
// The wrapper script decides which binary to execute after this command returns.
func (a *App) downloadHotfix(ctx context.Context) error {
	hotfixPath := a.hotfixVersionPath
	if hotfixPath == "" {
		hotfixPath = defaultHotfixVersionPath
	}
	cfg, err := readHotfixConfig(hotfixPath)
	if err != nil {
		// Fail-open: an unreadable or malformed hotfix config must never block
		// provisioning. Log and skip so the node boots on its VHD-baked binary.
		slog.Warn("failed to read hotfix config, skipping binary hotfix download",
			"path", hotfixPath, "error", err)
		if cfg.HotfixRules == nil {
			return nil
		}
	}
	// Applying node custom data is best-effort/fail-open: it must never block the
	// binary hotfix download below, or provisioning as a whole.
	if scriptErr := a.applyNodeCustomDataIfNeeded(cfg); scriptErr != nil {
		slog.Warn("failed to apply node custom data", "path", hotfixPath, "error", scriptErr)
	}
	if err != nil {
		return nil //nolint:nilerr // Invalid binary rules are logged above; provisioning must fail open after independent script application.
	}
	return a.downloadBinaryHotfixIfNeeded(ctx, cfg)
}

func (a *App) applyNodeCustomDataIfNeeded(cfg *hotfixConfig) error {
	hotfixVersion := strings.TrimSpace(cfg.ScriptsVersion)
	if hotfixVersion == "" {
		slog.Info("hotfix config does not request a scripts version for this base, skipping nodecustomdata apply", "current", Version)
		return nil
	}

	// Patch-only matching: only upgrade if same YYYYMM.DD base and hotfix has
	// a strictly higher PATCH. Parse errors (e.g. "dev" builds) result in skip.
	shouldUpgrade, err := shouldUpgradeToHotfix(Version, hotfixVersion)
	if err != nil {
		slog.Warn("failed to compare versions, skipping nodecustomdata apply",
			"current", Version, "hotfix", hotfixVersion, "error", err)
		return nil
	}
	if !shouldUpgrade {
		slog.Info("CSE scripts version not targeted by hotfix, skipping nodecustomdata apply",
			"current", Version, "hotfix", hotfixVersion)
		return nil
	}

	return applyNodeCustomData(a.getNodeCustomDataPath())
}

func (a *App) downloadBinaryHotfixIfNeeded(ctx context.Context, cfg *hotfixConfig) (resultErr error) {
	hotfixVersion, err := a.resolveBinaryHotfixVersion(ctx, cfg)
	if err != nil {
		slog.Warn("failed to select ANC hotfix, skipping download", "error", err)
		return nil
	}

	if hotfixVersion == "" {
		slog.Info("no eligible ANC hotfix target, skipping download", "current", Version)
		return nil
	}

	slog.Info("downloading ANC hotfix", "current", Version, "target", hotfixVersion)

	start := time.Now()
	route := "fastpath"
	ctx = context.WithValue(ctx, repositoryTargetKey{}, hotfixVersion)
	defer func() {
		event := repositoryEvent{Target: hotfixVersion, Route: route, Outcome: "success"}
		level := helpers.EventLevelInformational
		if resultErr != nil {
			event.Outcome = "failed"
			event.Error = resultErr.Error()
			level = helpers.EventLevelError
		}
		a.logRepositoryEvent("RepositoryDownloadOutcome", event, level, start, time.Now())
	}()

	if err := a.tryRepositoryDownload(ctx, hotfixVersion); err == nil {
		return nil
	} else if isIntegrityError(err) {
		// Fall back to the package manager rather than failing closed. apt/dnf do not reuse
		// anything this path downloaded -- the artifact is a temp file, already removed --
		// they re-fetch from the same signed repository and run their own GPG verification.
		// So a genuinely tampered repository is still rejected, just by them instead of us.
		//
		// What this does buy: several integrity checks here (package member types, path
		// containment) constrain how we extract the binary ourselves, and apt/dnf never take
		// that path. When those fire it is more likely our assumptions about the package
		// layout are too narrow than that the package is bad, and failing closed would let a
		// bug in this newer code block hotfix installs outright.
		//
		// Logged at error level: this is not a routine fallback and should stay visible.
		slog.Error("repository integrity check failed, falling back to package manager",
			"version", hotfixVersion, "error", err)
		a.logRepositoryEvent("RepositoryDownloadFallback", repositoryEvent{
			Target: hotfixVersion, Route: repositoryRoutePackageManager, Reason: "integrity", Error: err.Error(),
		}, helpers.EventLevelError, start, time.Now())
		a.removeStaleHotfix()
	} else {
		slog.Warn("safe repository download unavailable, falling back to package manager",
			"version", hotfixVersion, "error", err)
		a.logRepositoryEvent("RepositoryDownloadFallback", repositoryEvent{
			Target: hotfixVersion, Route: repositoryRoutePackageManager, Reason: "unavailable", Error: err.Error(),
		}, helpers.EventLevelInformational, start, time.Now())
	}
	route = repositoryRoutePackageManager

	if err := a.installFromPMC(ctx, hotfixVersion); err != nil {
		return fmt.Errorf("install hotfix version %s: %w", hotfixVersion, err)
	}

	if err := copyBinaryAlongside(a.pkgPath(), a.hotfixPath(), a.vhdPath()); err != nil {
		return fmt.Errorf("stage hotfix binary: %w", err)
	}

	slog.Info("downloaded ANC hotfix", "target", hotfixVersion, "path", a.hotfixPath())
	return nil
}

// resolveBinaryHotfixVersion keeps legacy patch-only selection separate from
// rules, which use the original binary's version even when invoked by a hotfix.
func (a *App) resolveBinaryHotfixVersion(ctx context.Context, cfg *hotfixConfig) (string, error) {
	if cfg.HotfixRules != nil {
		rules, err := cfg.rules()
		if err != nil {
			return "", err
		}
		if len(rules) == 0 {
			return "", nil
		}
		source, err := a.bakedANCVersion(ctx)
		if err != nil {
			return "", err
		}
		return selectHotfixRuleVersion(rules, source)
	}
	target := cfg.resolveVersion(Version)
	if target == "" {
		return "", nil
	}
	upgrade, err := shouldUpgradeToHotfix(Version, target)
	if err != nil || !upgrade {
		return "", err
	}
	return target, nil
}

func (a *App) bakedANCVersion(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	// #nosec G204 -- vhdPath is the fixed baked ANC path (overridden only by tests), not pointer or service input.
	cmd := exec.CommandContext(ctx, a.vhdPath(), "version")
	var output bytes.Buffer
	cmd.Stdout = &output
	if err := a.cmdRun(cmd); err != nil {
		return "", fmt.Errorf("read baked ANC version: %w", err)
	}
	return strings.TrimSpace(output.String()), nil
}

func (a *App) vhdPath() string {
	if a.vhdBinaryPath != "" {
		return a.vhdBinaryPath
	}
	return vhdBinaryPath
}

func (a *App) hotfixPath() string {
	if a.hotfixBinaryPath != "" {
		return a.hotfixBinaryPath
	}
	return hotfixBinaryPath
}

func (a *App) pkgPath() string {
	if a.pkgBinaryPath != "" {
		return a.pkgBinaryPath
	}
	return pkgBinaryPath
}

// removeStaleHotfix disarms a previously staged hotfix binary after an integrity failure,
// so the launcher falls back to the VHD-baked ANC instead of re-running the stale copy.
//
// Removal is the intent; clearing the executable bits is a second attempt for when unlink
// cannot succeed. Both fail on a read-only mount or an immutable file, and the launcher
// selects on `[ -x ]` alone, so a stale binary can survive. That is accepted: a failed
// download never writes a new hotfix pointer, and the staged binary is only ever written by
// copyBinaryAlongside from a package-manager-verified install -- so the exposure is running a
// stale-but-authentic ANC, not attacker-controlled code.
func (a *App) removeStaleHotfix() {
	path := a.hotfixPath()
	err := os.Remove(path)
	if err == nil || os.IsNotExist(err) {
		return
	}
	slog.Warn("failed to remove stale hotfix binary after repository integrity failure",
		"path", path, "error", err)

	if chmodErr := os.Chmod(path, 0o600); chmodErr != nil {
		slog.Error("stale hotfix binary remains executable after repository integrity failure",
			"path", path, "removeError", err, "chmodError", chmodErr)
		return
	}
	slog.Warn("cleared executable bits on stale hotfix binary that could not be removed",
		"path", path)
}

// hotfixConfig is the JSON structure shared with LPS and cloud-init.
type hotfixConfig struct {
	// RawMessage distinguishes an absent key (legacy fallback) from [] (no binary
	// hotfix) and valid JSON with an invalid schema, such as null or a wrong type
	// (report without legacy fallback). A []hotfixRule maps both absent and null to nil.
	HotfixRules json.RawMessage `json:"hotfix_rules,omitempty"`
	// Version is the legacy single-version pointer. It is still honored when Hotfixes
	// is empty, preserving backward compatibility with the original config shape.
	Version string `json:"version,omitempty"`

	// ScriptsVersion is override version for cse scripts
	ScriptsVersion string `json:"scripts_version,omitempty"`

	// Hotfixes maps an ANC version base ("YYYYMM.DD") to the hotfix version
	// ("YYYYMM.DD.PATCH") to apply to nodes whose baked ANC version shares that base.
	// A single config can thus pin hotfixes for multiple VHD bases at once; a base
	// whose key is absent gets no hotfix (default deny). When non-empty, this map
	// takes precedence over Version.
	Hotfixes map[string]string `json:"hotfixes,omitempty"`
}

// hotfixRule describes an entry in the authoritative hotfix_rules array.
type hotfixRule struct {
	SourceVersions   hotfixSourceVersions `json:"source_versions"`
	TargetANCVersion string               `json:"target_anc_version"`
}

type hotfixSourceVersions struct {
	Exact        string `json:"exact,omitempty"`
	MinInclusive string `json:"min_inclusive,omitempty"`
	MaxExclusive string `json:"max_exclusive,omitempty"`
}

// hotfixBaseFromVersion extracts the "YYYYMM.DD" base from an ANC version string of
// the form "YYYYMM.DD.PATCH". It splits on "." rather than parsing semver so the literal
// day segment - including any leading zero such as "01" - is preserved to match map keys
// exactly (semver parsing would drop the leading zero, e.g. "202604.01" -> minor 1).
// All three segments must be non-empty; a present-but-empty patch (e.g. "202604.01.")
// is rejected so an obviously malformed current version never selects a map entry.
func hotfixBaseFromVersion(version string) (string, error) {
	parts := strings.SplitN(strings.TrimSpace(version), ".", 3)
	if len(parts) < 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", fmt.Errorf("version %q is not in YYYYMM.DD.PATCH form", version)
	}
	return parts[0] + "." + parts[1], nil
}

// resolveVersion picks the hotfix ANC version that applies to the given current ANC version.
// It returns nothing when rules are present; those require baked-version selection.
// When the base->version map is populated it takes precedence: the entry matching the
// current version's "YYYYMM.DD" base is returned, while an absent base (or an unparseable
// current version) yields "" so provisioning proceeds with no hotfix. When the map is
// empty it falls back to the legacy single Version field. The returned version is still
// subject to shouldUpgradeToHotfix's patch-only-strictly-higher gating in the caller.
func (cfg hotfixConfig) resolveVersion(current string) string {
	if cfg.HotfixRules != nil {
		return ""
	}
	if len(cfg.Hotfixes) > 0 {
		base, err := hotfixBaseFromVersion(current)
		if err != nil {
			slog.Warn("cannot derive hotfix base from current version, skipping hotfix",
				"current", current, "error", err)
			return ""
		}
		return strings.TrimSpace(cfg.Hotfixes[base])
	}
	return strings.TrimSpace(cfg.Version)
}

// readHotfixConfig reads and parses the JSON hotfix config from the given path.
// Returns a zero-value config if the file doesn't exist or is empty.
func readHotfixConfig(path string) (*hotfixConfig, error) {
	var cfg hotfixConfig
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &cfg, nil
		}
		return &cfg, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return &cfg, nil
	}
	cfg, err = parseHotfixConfig(data)
	if err != nil {
		return &cfg, fmt.Errorf("parsing hotfix config %s: %w", path, err)
	}
	return &cfg, nil
}

// platformInfo holds the OS family, platform identity, and architecture for the current host.
type platformInfo struct {
	OS        string // e.g. "linux", "windows"
	ID        string // e.g. "ubuntu", "azurelinux"
	VariantID string // e.g. "azurecontainerlinux", "osguard"
	VersionID string // e.g. "22.04", "3.0"
	Arch      string // e.g. "amd64", "arm64"
}

// parseLinuxPlatformInfo currently reads Linux /etc/os-release (or a.osReleasePath override
// for testing) and combines it with the build architecture to describe the platform.
func (a *App) parseLinuxPlatformInfo() (platformInfo, error) {
	osReleasePath := a.osReleasePath
	if osReleasePath == "" {
		osReleasePath = "/etc/os-release"
	}
	data, err := os.ReadFile(osReleasePath)
	if err != nil {
		return platformInfo{}, fmt.Errorf("reading %s: %w", osReleasePath, err)
	}
	arch := a.goArch
	if arch == "" {
		arch = runtime.GOARCH
	}
	info := platformInfo{OS: "linux", Arch: arch}
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if after, ok := strings.CutPrefix(line, "ID="); ok {
			info.ID = strings.ToLower(strings.Trim(after, `"`))
		}
		if after, ok := strings.CutPrefix(line, "VARIANT_ID="); ok {
			info.VariantID = strings.ToLower(strings.Trim(after, `"`))
		}
		if after, ok := strings.CutPrefix(line, "VERSION_ID="); ok {
			info.VersionID = strings.Trim(after, `"`)
		}
	}
	if info.ID == "" {
		return platformInfo{}, fmt.Errorf("ID not found in %s", osReleasePath)
	}
	return info, nil
}

// packageManager represents a supported system package manager.
type packageManager string

const (
	pkgMgrApt  packageManager = "apt-get"
	pkgMgrDnf  packageManager = "dnf"
	pkgMgrTdnf packageManager = "tdnf"
)

// detectPackageManager returns the package manager for the current OS.
func (a *App) detectPackageManager() (packageManager, error) {
	info, err := a.parseLinuxPlatformInfo()
	if err != nil {
		return "", err
	}
	if info.ID == config.OSReleaseIDAzureLinux && isImageBasedOSVariant(info.VariantID) {
		return "", fmt.Errorf(
			"PMC package-based ANC self-update is not supported on image-based OS %q variant %q",
			info.ID,
			info.VariantID,
		)
	}
	switch info.ID {
	case config.OSReleaseIDUbuntu:
		return pkgMgrApt, nil
	case config.OSReleaseIDAzureLinux:
		return preferredRpmManager(), nil
	default:
		return "", fmt.Errorf("unsupported OS: %s", info.ID)
	}
}

// preferredRpmManager returns dnf if available, falling back to tdnf (used by OS Guard).
func preferredRpmManager() packageManager {
	if _, err := exec.LookPath("dnf"); err == nil {
		return pkgMgrDnf
	}
	return pkgMgrTdnf
}

// installFromPMC installs the hotfix package from PMC using the system package manager.
func (a *App) installFromPMC(ctx context.Context, version string) error {
	pkgMgr, err := a.detectPackageManager()
	if err != nil {
		return err
	}

	switch pkgMgr {
	case pkgMgrApt:
		return a.installWithApt(ctx, version)
	case pkgMgrDnf, pkgMgrTdnf:
		return a.installWithRpm(ctx, string(pkgMgr), version)
	default:
		return fmt.Errorf("unsupported package manager: %s", pkgMgr)
	}
}

// installWithApt refreshes the PMC repo index and installs the package via apt-get.
func (a *App) installWithApt(ctx context.Context, version string) error {
	microsoftProdSourceListPath, err := a.microsoftProdSourceListPath()
	if err != nil {
		return err
	}

	// Ensure any interrupted dpkg state is reconciled before running apt operations.
	if err := a.retryCommand(ctx, "env", "DEBIAN_FRONTEND=noninteractive",
		"dpkg", "--configure", "-a", "--force-confdef", "--force-confold"); err != nil {
		return fmt.Errorf("dpkg --configure -a failed: %w", err)
	}

	// Refresh only the microsoft-prod repo to minimize time.
	if err := a.retryCommand(ctx, "env", "DEBIAN_FRONTEND=noninteractive",
		"apt-get", "update",
		"-o", "Dpkg::Options::=--force-confold",
		"-o", fmt.Sprintf("Dir::Etc::sourcelist=%s", microsoftProdSourceListPath),
		"-o", "Dir::Etc::sourceparts=-"); err != nil {
		return fmt.Errorf("apt-get update failed: %w", err)
	}
	// Install with --allow-downgrades in case the hotfix is older than the VHD-baked version.
	return a.retryCommand(ctx, "env", "DEBIAN_FRONTEND=noninteractive",
		"apt-get", "install", "-y", "--allow-downgrades",
		"-o", "Dpkg::Options::=--force-confold",
		fmt.Sprintf("aks-node-controller=%s*", version))
}

func (a *App) microsoftProdSourceListPath() (string, error) {
	sourcesDir := a.aptSourcesDir
	if sourcesDir == "" {
		sourcesDir = defaultAptSourcesDir
	}
	return resolveMicrosoftProdSourceListPath(sourcesDir)
}

func resolveMicrosoftProdSourceListPath(sourcesDir string) (string, error) {
	legacyListPath := filepath.Join(sourcesDir, "microsoft-prod.list")
	if _, err := os.Stat(legacyListPath); err == nil {
		return legacyListPath, nil
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("checking %s: %w", legacyListPath, err)
	}

	deb822SourcesPath := filepath.Join(sourcesDir, "microsoft-prod.sources")
	if _, err := os.Stat(deb822SourcesPath); err == nil {
		return deb822SourcesPath, nil
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("checking %s: %w", deb822SourcesPath, err)
	}

	return "", fmt.Errorf("neither %s nor %s exists", legacyListPath, deb822SourcesPath)
}

// installWithRpm installs the package via dnf or tdnf (repo index refreshed automatically).
func (a *App) installWithRpm(ctx context.Context, pkgMgr string, version string) error {
	return a.retryCommand(ctx, pkgMgr, "install", "-y", "--refresh", "--allowerasing",
		fmt.Sprintf("aks-node-controller-%s", version))
}

// retryCommand runs a command with retries, per-attempt timeout, and backoff.
// Each attempt is capped at commandTimeout to prevent hung package managers from
// blocking provisioning indefinitely (the parent ctx from main.go is context.Background).
func (a *App) retryCommand(ctx context.Context, name string, args ...string) error {
	var lastErr error
	for attempt := 1; attempt <= maxInstallRetries; attempt++ {
		attemptCtx, cancel := context.WithTimeout(ctx, commandTimeout)
		cmd := exec.CommandContext(attemptCtx, name, args...)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		lastErr = a.cmdRun(cmd)
		cancel()
		if lastErr == nil {
			return nil
		}
		slog.Warn("command failed, retrying",
			"command", name, "args", args,
			"attempt", attempt, "maxRetries", maxInstallRetries,
			"error", lastErr)
		if attempt < maxInstallRetries {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(retryBackoff):
			}
		}
	}
	return fmt.Errorf("command %s failed after %d attempts: %w", name, maxInstallRetries, lastErr)
}

// copyBinaryAlongside atomically copies src to dst (the hotfix path) without touching the
// original VHD-baked binary. It derives permissions from refPath (the VHD binary) so the
// hotfix is executable with the same mode. Writing to a temp file first then renaming ensures
// concurrent readers (e.g., provision-wait) never see a partial binary.
func copyBinaryAlongside(src, dst, refPath string) error {
	srcData, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("reading %s: %w", src, err)
	}
	info, err := os.Stat(refPath)
	if err != nil {
		return fmt.Errorf("stat %s: %w", refPath, err)
	}

	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".aks-node-controller-update-*")
	if err != nil {
		return fmt.Errorf("creating temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()

	if _, err := tmp.Write(srcData); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("writing temp file %s: %w", tmpPath, err)
	}
	if err := tmp.Chmod(info.Mode()); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("chmod temp file %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("closing temp file %s: %w", tmpPath, err)
	}

	if err := os.Rename(tmpPath, dst); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("renaming %s to %s: %w", tmpPath, dst, err)
	}
	slog.Info("installed hotfix binary alongside VHD binary", "src", src, "hotfixPath", dst)
	return nil
}

// shouldUpgradeToHotfix returns true when the current ANC version should be upgraded
// to the hotfix version. This is true only when both versions share the same YYYYMM.DD
// base and the hotfix has a strictly higher PATCH number (patch-only matching).
//
// ANC versions use the format YYYYMM.DD.PATCH which is valid semver (Major.Minor.Patch).
//
// This ensures the hotfix only targets the specific VHD it was built for:
//   - Older VHDs (different base) are skipped - remediated via VHD republish
//   - Newer VHDs (different base) are skipped - fix is already baked in
//   - Same version is skipped - already at hotfix
//   - Unparseable versions (e.g. "dev") return an error - caller should skip
func shouldUpgradeToHotfix(current, hotfix string) (bool, error) {
	cv, err := semver.NewVersion(strings.TrimSpace(current))
	if err != nil {
		return false, fmt.Errorf("parsing current version %q: %w", current, err)
	}
	hv, err := semver.NewVersion(strings.TrimSpace(hotfix))
	if err != nil {
		return false, fmt.Errorf("parsing hotfix version %q: %w", hotfix, err)
	}
	return cv.Major() == hv.Major() && cv.Minor() == hv.Minor() && hv.Patch() > cv.Patch(), nil
}

// isImageBasedOSVariant reports whether an os-release VARIANT_ID names an image-based Azure
// Linux flavour. These ship no package manager repositories, so neither the repository fast
// path nor a PMC install can serve them.
func isImageBasedOSVariant(variantID string) bool {
	return variantID == config.OSReleaseIDAzureContainerLinux || variantID == config.OSVariantIDOSGuard
}
