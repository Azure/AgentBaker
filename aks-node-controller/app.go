package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Azure/agentbaker/aks-node-controller/config"
	"github.com/Azure/agentbaker/aks-node-controller/generalize"
	"github.com/Azure/agentbaker/aks-node-controller/helpers"
	"github.com/Azure/agentbaker/aks-node-controller/internal/egresscheck"
	"github.com/Azure/agentbaker/aks-node-controller/internal/localdns"
	"github.com/Azure/agentbaker/aks-node-controller/parser"
	"github.com/Azure/agentbaker/aks-node-controller/pkg/gpu"
	"github.com/Azure/agentbaker/aks-node-controller/pkg/nodeconfigutils"
	"github.com/fsnotify/fsnotify"
	"github.com/urfave/cli/v3"
)

func isExpectedDiffCSEVar(key string) bool {
	switch key {
	case "CLOUD_INIT_STATUS_SCRIPT",
		"HYPERKUBE_URL",
		"BLOCK_OUTBOUND_NETWORK",
		"REPO_DEPOT_ENDPOINT",
		"SKIP_WAAGENT_HOLD",
		"GPU_IMAGE_SHA",
		"SUBNET",
		"ROUTE_TABLE",
		"VM_TYPE",
		"PROXY_VARS":
		return true
	}
	return false
}

type App struct {
	// cmdRun is a function that runs the given command.
	// the goal of this field is to make it easier to test the app by mocking the command runner.
	cmdRun      func(cmd *exec.Cmd) error
	eventLogger *helpers.EventLogger

	// hotfixVersionPath overrides the default hotfix version file location for testing.
	// It is also the path check-hotfix writes the resolved pointer to.
	hotfixVersionPath string
	// aptSourcesDir overrides the default APT sources directory for testing.
	aptSourcesDir string
	// aptTrustedKeyringsDir overrides the default APT trusted keyrings directory for testing.
	aptTrustedKeyringsDir string
	// yumReposDir overrides the default RPM repositories directory for testing.
	yumReposDir string
	// osReleasePath overrides the default /etc/os-release path for testing.
	osReleasePath string
	// goArch overrides runtime.GOARCH for repository-path tests.
	goArch string
	// repositoryTempDir overrides where repository downloads and extraction are staged.
	repositoryTempDir string
	// vhdBinaryPath, hotfixBinaryPath, and pkgBinaryPath override ANC binary paths for testing.
	vhdBinaryPath    string
	hotfixBinaryPath string
	pkgBinaryPath    string
	// verifyRepositorySignature overrides gpgv-backed repository signature verification.
	verifyRepositorySignature func(ctx context.Context, signedPath, signaturePath string, keyrings []string) error
	// verifyRPMPackageSignature overrides rpmkeys-backed package signature verification.
	verifyRPMPackageSignature func(ctx context.Context, packagePath string) error
	// extractRepositoryPackage overrides package extraction for deterministic unit tests.
	extractRepositoryPackage func(ctx context.Context, format, packagePath, destination string) error
	// nodeCustomDataPath overrides the default nodecustomdata path for testing.
	nodeCustomDataPath string
	// nodeConfigPath overrides the default AKSNodeConfig path for testing. It is the
	// source for check-hotfix's LPS endpoint (apiserver FQDN + cluster CA) and the
	// cold-start fallback pointer.
	nodeConfigPath string
	// nbcCmdPath overrides the default nbc-cmd.sh path for testing. When the main
	// node config (nodeConfigPath) is absent, check-hotfix parses this existing command
	// file to obtain API_SERVER_NAME and KUBE_CA_CRT for the LPS connection.
	nbcCmdPath string
	// gpuComponentsFilePath overrides the default GPU components.json location for testing.
	gpuComponentsFilePath string
	// readyReportMarkerPath overrides the readiness handoff marker location for testing.
	readyReportMarkerPath string
	// goalStateReporter overrides native provisioning status reporting for testing.
	goalStateReporter func(context.Context, bool, string) error
	// checkHotfixFetcher overrides the real LPS hotfix-pointer GET for testing, letting
	// unit tests inject a canned pointer body or errors without real networking.
	checkHotfixFetcher func(ctx context.Context) ([]byte, error)
	// fetchAttestedToken overrides retrieval of the IMDS attested-data token used as the
	// Authorization header for the check-hotfix LPS fetch. When nil, the real IMDS endpoint
	// is queried.
	fetchAttestedToken func(ctx context.Context) (string, error)
	// fetchVMResourceID overrides retrieval of the VM's ARM resource ID from IMDS compute
	// metadata, sent to the LPS as a lookup hint. When nil, the real IMDS endpoint is queried.
	fetchVMResourceID func(ctx context.Context) (string, error)
	// applyEmbeddedHotfix overrides embedded script application for tests.
	applyEmbeddedHotfix func(string) error
	// grpcDialContext overrides how the gRPC LPS client dials, letting tests point the client at
	// an in-process (bufconn) server. When nil, the real TLS dial to the apiserver front is used.
	grpcDialContext func(ctx context.Context, target string) (net.Conn, error)
	// launchEgressCheck overrides egresscheck.LaunchDetached in runProvision tests.
	launchEgressCheck func(ctx context.Context, cfg egresscheck.Config, opts egresscheck.LaunchOptions) error
}

// provision.json values are emitted as strings by the shell jq invocation.
// We only care about ExitCode + Error + Output (snippet) for failure detection.
type ProvisionResult struct {
	ExitCode string `json:"ExitCode"`
	Error    string `json:"Error"`
	Output   string `json:"Output"`
}

func cmdRunner(cmd *exec.Cmd) error {
	return cmd.Run()
}
func cmdRunnerDryRun(cmd *exec.Cmd) error {
	slog.Info("dry-run", "cmd", cmd.String())
	return nil
}

type ProvisionFlags struct {
	ProvisionConfig string
	NBCCmd          string
}

type ProvisionStatusFiles struct {
	ProvisionJSONFile     string
	ProvisionCompleteFile string
}

func (a *App) Run(ctx context.Context, args []string) int {
	cmd := &cli.Command{
		Name:    "aks-node-controller",
		Usage:   "Parse contract and run csecmd",
		Version: Version,
		ExitErrHandler: func(context.Context, *cli.Command, error) {
			// Return errors to the caller so exit codes are derived consistently in one place.
		},
		Action: func(context.Context, *cli.Command) error {
			if len(args) > 1 {
				return fmt.Errorf("unknown command: %s", args[1])
			}
			return errors.New("missing command argument")
		},
		Commands: []*cli.Command{
			a.initCloudCommand(),
			{
				Name:  "provision",
				Usage: "Run node provisioning",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "provision-config", Usage: "path to the provision config file"},
					&cli.StringFlag{Name: "nbc-cmd", Usage: "path to the NBC command file"},
					&cli.BoolFlag{Name: "dry-run", Usage: "print the command that would be run without executing it"},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return a.runProvisionCommand(ctx, ProvisionFlags{
						ProvisionConfig: cmd.String("provision-config"),
						NBCCmd:          cmd.String("nbc-cmd"),
					}, cmd.Bool("dry-run"))
				},
			},
			{
				Name:  "provision-wait",
				Usage: "Wait for provisioning to complete",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					provisionStatusFiles := ProvisionStatusFiles{
						ProvisionJSONFile:     osCfg.ProvisionJSONFilePath,
						ProvisionCompleteFile: osCfg.ProvisionCompleteFilePath,
					}
					provisionOutput, err := a.runProvisionWaitCommand(ctx, provisionStatusFiles)
					_, _ = fmt.Fprintln(cmd.Root().Writer, provisionOutput)
					return err
				},
			},
			{
				Name:  "version",
				Usage: "Print the version",
				Action: func(_ context.Context, cmd *cli.Command) error {
					_, _ = fmt.Fprintln(cmd.Root().Writer, Version)
					return nil
				},
			},
			{
				Name:  "download-hotfix",
				Usage: "Download the requested hotfix binary",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if len(cmd.Args().Slice()) > 0 {
						return fmt.Errorf("unexpected download-hotfix arguments: %s", strings.Join(cmd.Args().Slice(), " "))
					}
					return a.runDownloadHotfixCommand(ctx)
				},
			},
			{
				Name:  "apply-embedded-hotfix",
				Usage: "Apply embedded hotfix scripts",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if len(cmd.Args().Slice()) > 0 {
						return fmt.Errorf("unexpected apply-embedded-hotfix arguments: %s", strings.Join(cmd.Args().Slice(), " "))
					}
					return a.runApplyHotfixCommand(ctx)
				},
			},
			{
				Name:  "check-hotfix",
				Usage: "Read the hotfix pointer from the live-patching-service and stage it (fail-open)",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if extra := cmd.Args().Slice(); len(extra) > 0 {
						// Fail-open: check-hotfix must always exit 0 so provisioning is never
						// blocked, so unexpected args are logged and ignored rather than turned
						// into a non-zero exit code via errToExitCode.
						slog.Warn("ignoring unexpected check-hotfix arguments", "args", strings.Join(extra, " "))
					}
					return a.runCheckHotfixCommand(ctx)
				},
			},
			a.localDNSCommand(),
			a.egressCheckCommand(),
			{
				Name:  generalizeCommand,
				Usage: "Prepare a Linux VM for image capture: remove build and per-node state, and deprovision WALinuxAgent",
				Flags: []cli.Flag{
					&cli.BoolFlag{
						Name:  "keep-agent",
						Usage: "remove only per-node state; keep WALinuxAgent running and its state intact, for capture through RunCommand",
					},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return runGeneralizeCommand(ctx, cmd.Args().Slice(), cmd.Bool("keep-agent"))
				},
			},
		},
	}

	err := cmd.Run(ctx, args)
	return errToExitCode(err)
}

func runGeneralizeCommand(ctx context.Context, args []string, keepAgent bool) error {
	var err error
	if len(args) > 0 {
		err = fmt.Errorf("unexpected generalize arguments: %s", strings.Join(args, " "))
	} else {
		err = (&generalize.Generalizer{KeepAgent: keepAgent}).Run(ctx)
	}
	if err != nil {
		slog.Error("aks-node-controller failed", "error", err)
	}
	return err
}

func (a *App) initCloudCommand() *cli.Command {
	return &cli.Command{
		Name:  "init-cloud",
		Usage: "Initialize cloud settings before hotfix acquisition",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "provision-config", Usage: "path to the provision config file"},
			&cli.StringFlag{Name: "nbc-cmd", Usage: "path to the NBC command file"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			err := a.initializeCloud(ctx, ProvisionFlags{
				ProvisionConfig: cmd.String("provision-config"),
				NBCCmd:          cmd.String("nbc-cmd"),
			}, initCloudScriptPath, initCloudMarkerPath)
			if err != nil {
				slog.Error("early cloud initialization failed", "error", err)
			}
			return err
		},
	}
}

// localDNSCommand is the `localdns` command group: `fetch-config` pulls the LocalDNS config from LPS
// during bootstrap, `apply-config` applies the payload the knead reconciler already has in hand at
// runtime. The implementation lives in internal/localdns; the App supplies the LPS client and the
// provisioning file paths it shares with check-hotfix.
func (a *App) localDNSCommand() *cli.Command {
	return &cli.Command{
		Name:  "localdns",
		Usage: "LocalDNS live patching",
		Commands: []*cli.Command{
			{
				Name:  "fetch-config",
				Usage: "Read the LocalDNS config from the live-patching-service and update the Corefile (fail-open)",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "output", Usage: "path to write the LocalDNS Corefile"},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if extra := cmd.Args().Slice(); len(extra) > 0 {
						slog.Warn("ignoring unexpected localdns fetch-config arguments", "args", strings.Join(extra, " "))
					}
					return localdns.FetchConfig(ctx, localdns.FetchParams{
						Fetch: func(ctx context.Context) (string, error) {
							return a.getLPSComponentConfig(ctx, localdns.ComponentName)
						},
						NotPublished: isLPSUnavailable,
						Events:       a.eventLogger,
						OutputPath:   cmd.String("output"),
						Sources:      a.localDNSSources(),
						Stdout:       cmd.Root().Writer,
					})
				},
			},
			{
				Name:  "apply-config",
				Usage: "Apply a dispatched LocalDNS live-patching config slice to the Corefile",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "config-file", Usage: "path to the LocalDNS config JSON; reads stdin when omitted or '-'"},
					&cli.StringFlag{Name: "output", Usage: "path to write the LocalDNS Corefile"},
					&cli.StringFlag{Name: "agent-pool", Usage: "this node's agent pool; read from the node config files when omitted"},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if extra := cmd.Args().Slice(); len(extra) > 0 {
						return fmt.Errorf("unexpected localdns apply-config arguments: %s", strings.Join(extra, " "))
					}
					return localdns.ApplyConfig(ctx, localdns.ApplyParams{
						ConfigPath: cmd.String("config-file"),
						OutputPath: cmd.String("output"),
						AgentPool:  cmd.String("agent-pool"),
						Sources:    a.localDNSSources(),
						Stdout:     cmd.Root().Writer,
					})
				},
			},
		},
	}
}

// localDNSSources points the LocalDNS render at the provisioning files check-hotfix also reads.
func (a *App) localDNSSources() localdns.Sources {
	return localdns.Sources{
		NodeConfigPath: a.getNodeConfigPath(),
		NBCCmdVars:     a.nbcCmdVars,
	}
}

func (a *App) runProvisionCommand(ctx context.Context, flags ProvisionFlags, dryRun bool) error {
	slog.Info("aks-node-controller started", "task", "Provision")

	startTime := time.Now()
	a.eventLogger.LogEvent("Provision", "Starting", helpers.EventLevelInformational, startTime, startTime)
	provisionResult, err := a.runProvision(ctx, flags, dryRun)
	a.writeCompleteFileOnError(provisionResult, err)
	endTime := time.Now()
	if err != nil {
		message := fmt.Sprintf("aks-node-controller exited with error %s", err.Error())
		a.eventLogger.LogEvent("Provision", message, helpers.EventLevelError, startTime, endTime)
		slog.Error("aks-node-controller failed", "error", err)
	} else {
		a.eventLogger.LogEvent("Provision", "Completed", helpers.EventLevelInformational, startTime, endTime)
		slog.Info("aks-node-controller finished successfully.")
	}
	return err
}

func (a *App) runProvisionWaitCommand(ctx context.Context, provisionStatusFiles ProvisionStatusFiles) (string, error) {
	slog.Info("aks-node-controller started", "task", "ProvisionWait")

	startTime := time.Now()
	a.eventLogger.LogEvent("ProvisionWait", "Starting", helpers.EventLevelInformational, startTime, startTime)
	provisionOutput, err := a.ProvisionWait(ctx, provisionStatusFiles)
	endTime := time.Now()
	if err != nil {
		message := fmt.Sprintf("aks-node-controller exited with error %s", err.Error())
		a.eventLogger.LogEvent("ProvisionWait", message, helpers.EventLevelError, startTime, endTime)
		slog.Error("aks-node-controller failed", "error", err)
	} else {
		a.eventLogger.LogEvent("ProvisionWait", "Completed", helpers.EventLevelInformational, startTime, endTime)
		slog.Info("aks-node-controller finished successfully.")
	}
	slog.Info("provision-wait finished")
	return provisionOutput, err
}

func (a *App) runDownloadHotfixCommand(ctx context.Context) error {
	slog.Info("aks-node-controller hotfix download started")
	err := a.downloadHotfix(ctx)
	if err != nil {
		slog.Error("aks-node-controller hotfix download failed", "error", err)
		return err
	}
	slog.Info("aks-node-controller hotfix download finished")
	return nil
}

func (a *App) runApplyHotfixCommand(context.Context) error {
	slog.Info("aks-node-controller hotfix apply started")
	applyHotfix := a.applyEmbeddedHotfix
	if applyHotfix == nil {
		applyHotfix = func(osReleasePath string) error {
			return applyEmbeddedNodeCustomData(embeddedGeneratedNodeCustomData, osReleasePath, embeddedNodeCustomDataPath)
		}
	}
	if err := applyHotfix(a.osReleasePath); err != nil {
		slog.Error("aks-node-controller failed to apply embedded hotfix payload", "error", err)
		return err
	}

	slog.Info("aks-node-controller apply embedded hotfix payload finished")
	return nil
}

// loadGPUConfig reads and parses the GPU driver-version metadata baked into the VHD.
// Errors are returned explicitly rather than hidden behind a package-level side effect,
// so callers can decide how to handle a missing or malformed file.
func loadGPUConfig(path string) (*gpu.GPUConfiguration, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	gpuConfig, err := gpu.LoadConfig(data)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return gpuConfig, nil
}

func buildCmdFromProvisionConfig(ctx context.Context, path string, gpuComponentsFilePath string) (*exec.Cmd, error) {
	cmd, _, err := buildCmdAndEgressConfigFromProvisionConfig(ctx, path, gpuComponentsFilePath)
	return cmd, err
}

func buildCmdAndEgressConfigFromProvisionConfig(ctx context.Context, path string, gpuComponentsFilePath string) (*exec.Cmd, *egresscheck.Config, error) {
	inputJSON, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("open provision file %s: %w", path, err)
	}

	config, err := nodeconfigutils.UnmarshalConfigurationV1(inputJSON)
	if err != nil {
		return nil, nil, fmt.Errorf("decode provision config: %w", err)
	}
	// TODO: "v0" were a mistake. We are not going to have different logic maintaining both v0 and v1
	// Disallow "v0" after some time (allow some time to update consumers)
	if err = nodeconfigutils.Validate(config); err != nil {
		return nil, nil, fmt.Errorf("validate provision config: %w", err)
	}

	if config.GetVersion() == "v0" {
		slog.Error("v0 version is deprecated, please use v1 instead")
	}

	gpuConfig, err := loadGPUConfig(gpuComponentsFilePath)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load GPU config: %w", err)
	}

	cmd, err := parser.BuildCSECmd(ctx, config, gpuConfig)
	if err != nil {
		return nil, nil, err
	}
	egressCfg := configFromProvisionConfig(config)
	return cmd, &egressCfg, nil
}

func buildCmdFromNBCCmd(ctx context.Context, path string) (*exec.Cmd, error) {
	fileInfo, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("read NBC command file %s: %w", path, err)
	}
	if !fileInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("NBC command file %s must be a regular file", path)
	}

	scriptPath := filepath.Clean(path)
	slog.Info("Using NBC command for scriptless phase 2", "NBCCmdFile", scriptPath)

	// #nosec G204 -- scriptPath is validated as a file path and passed after "--" so bash treats it as a script, not an option or shell input.
	cmd := exec.CommandContext(ctx, "/bin/bash", "--", scriptPath)
	cmd.Env = os.Environ()
	return cmd, nil
}

func (a *App) getNodeCustomDataPath() string {
	if a.nodeCustomDataPath != "" {
		return a.nodeCustomDataPath
	}
	return defaultNodeCustomDataPath
}

func (a *App) getGPUComponentsFilePath() string {
	if a.gpuComponentsFilePath != "" {
		return a.gpuComponentsFilePath
	}
	return config.ComponentsFilePath
}

// compareEnvs compares the environment variables between the ProvisionConfig and NBCCmd command paths.
// It logs variables that are only in one environment or that have different values between the two.
// A summary of all differences is also emitted as a guest agent event for Kusto querying.
// This function is best-effort: any error is logged and returned from,
// so it never blocks provisioning.
func compareEnvs(ctx context.Context, flags ProvisionFlags, eventLogger *helpers.EventLogger, gpuComponentsFilePath string) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("compareEnvs panicked", "panic", r)
		}
	}()

	provisionConfigCmd, err := buildCmdFromProvisionConfig(ctx, flags.ProvisionConfig, gpuComponentsFilePath)
	if err != nil {
		slog.Error("compareEnvs: failed to build cmd from provision config", "error", err)
		return
	}

	// Extract CSE-specific env vars from provision config by filtering out unmodified OS env vars.
	pcEnv := extractCSEEnvVars(provisionConfigCmd.Env)

	// Parse env vars directly from the NBC command file content.
	nbcEnv, err := readNBCCmdEnvVars(flags.NBCCmd)
	if err != nil {
		slog.Error("compareEnvs: failed to read nbc-cmd file", "error", err)
		return
	}

	diffs := diffEnvMaps(pcEnv, nbcEnv)

	now := time.Now()
	if len(diffs) == 0 {
		slog.Info("env compare: no differences found between provision-config and nbc-cmd env vars")
		eventLogger.LogEvent("CompareEnvs", "env vars match between provision-config and nbc-cmd", helpers.EventLevelInformational, now, now)
	} else {
		message := fmt.Sprintf("env var differences (%d): %s", len(diffs), strings.Join(diffs, "; "))
		slog.Info(message)
		eventLogger.LogEvent("CompareEnvs", message, helpers.EventLevelInformational, now, now)
	}
}

// extractCSEEnvVars filters a command's env slice to only CSE-specific variables
// by removing entries that match the current OS environment.
func extractCSEEnvVars(cmdEnv []string) map[string]string {
	osEnv := envSliceToMap(os.Environ())
	allEnv := envSliceToMap(cmdEnv)
	cseEnv := make(map[string]string, len(allEnv))
	for k, v := range allEnv {
		if osVal, inOS := osEnv[k]; !inOS || osVal != v {
			cseEnv[k] = v
		}
	}
	return cseEnv
}

// diffEnvMaps compares two environment variable maps and returns a sorted list of human-readable differences.
func diffEnvMaps(pcEnv, nbcEnv map[string]string) []string {
	allKeys := make(map[string]struct{}, len(pcEnv)+len(nbcEnv))
	for k := range pcEnv {
		allKeys[k] = struct{}{}
	}
	for k := range nbcEnv {
		allKeys[k] = struct{}{}
	}

	sortedKeys := make([]string, 0, len(allKeys))
	for k := range allKeys {
		sortedKeys = append(sortedKeys, k)
	}
	sort.Strings(sortedKeys)

	var diffs []string
	for _, key := range sortedKeys {
		pcVal, inPC := pcEnv[key]
		nbcVal, inNBC := nbcEnv[key]
		switch {
		case inPC && !inNBC:
			diffs = append(diffs, fmt.Sprintf("only-in-pc: %s", key))
		case !inPC && inNBC:
			if !isExpectedDiffCSEVar(key) {
				diffs = append(diffs, fmt.Sprintf("only-in-nbc: %s", key))
			}
		case !envValsEqualForKey(key, pcVal, nbcVal):
			if !isExpectedDiffCSEVar(key) {
				diffs = append(diffs, fmt.Sprintf("differs: %s", key))
			}
		}
	}
	return diffs
}

// envValsEqual compares two environment variable values, treating them as equal
// if they differ only in the presence of double quotes around substrings.
// This handles cases like PROXY_VARS where the legacy path strips inner quotes
// due to shell quoting collision while the scriptless path preserves them.
func envValsEqual(a, b string) bool {
	if a == b {
		return true
	}
	return stripDoubleQuotes(a) == stripDoubleQuotes(b)
}

// envValsEqualForKey performs key-specific comparison logic.
// For SYSCTL_CONTENT, it base64-decodes both values and compares the resulting
// key=value pairs as sets (ignoring order and whitespace differences).
func envValsEqualForKey(key, a, b string) bool {
	if key == "SYSCTL_CONTENT" {
		return sysctlContentEqual(a, b)
	}
	return envValsEqual(a, b)
}

// sysctlContentEqual base64-decodes both values and compares the sysctl key=value
// pairs as sets, ignoring line ordering and trailing whitespace.
func sysctlContentEqual(a, b string) bool {
	aDecoded, errA := base64.StdEncoding.DecodeString(a)
	bDecoded, errB := base64.StdEncoding.DecodeString(b)
	if errA != nil || errB != nil {
		// Fall back to literal comparison if decoding fails.
		return envValsEqual(a, b)
	}
	aSet := parseSysctlPairs(string(aDecoded))
	bSet := parseSysctlPairs(string(bDecoded))
	if len(aSet) != len(bSet) {
		return false
	}
	for k, v := range aSet {
		if bSet[k] != v {
			return false
		}
	}
	return true
}

// parseSysctlPairs parses newline-separated "key = value" or "key=value" entries
// into a map, trimming whitespace from both key and value.
func parseSysctlPairs(content string) map[string]string {
	result := make(map[string]string)
	for line := range strings.SplitSeq(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		result[strings.TrimSpace(parts[0])] = strings.TrimSpace(parts[1])
	}
	return result
}

func stripDoubleQuotes(s string) string {
	return strings.ReplaceAll(s, "\"", "")
}

// readNBCCmdEnvVars reads an NBC command file and extracts its environment variable assignments.
func readNBCCmdEnvVars(path string) (map[string]string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseEnvVarsFromNBCCmdContent(string(content)), nil
}

// parseEnvVarsFromNBCCmdContent extracts environment variable assignments from an NBC command string.
// The command is a bash one-liner with KEY=VALUE pairs (quoted or unquoted) interspersed with shell commands.
// Only variables with uppercase/underscore names are extracted.
func parseEnvVarsFromNBCCmdContent(content string) map[string]string {
	result := make(map[string]string)
	n := len(content)
	i := 0

	for i < n {
		// Skip whitespace and semicolons.
		for i < n && isDelimiter(content[i]) {
			i++
		}
		if i >= n {
			break
		}

		// Try to read an uppercase variable name.
		keyStart := i
		if !isEnvKeyStart(content[i]) {
			i = skipToken(content, i)
			continue
		}
		for i < n && isEnvKeyChar(content[i]) {
			i++
		}

		// Must be followed by '='.
		if i >= n || content[i] != '=' {
			i = skipToken(content, i)
			continue
		}

		key := content[keyStart:i]
		i++ // skip '='

		var value string
		value, i = parseEnvValue(content, i)
		result[key] = value
	}

	return result
}

// parseEnvValue parses the value portion of a KEY=VALUE assignment starting at position i.
// It handles concatenated quoted (single or double) and unquoted segments. Returns the parsed value and the new position.
func parseEnvValue(content string, i int) (string, int) {
	n := len(content)
	var value strings.Builder
	for i < n {
		switch {
		case content[i] == '"':
			// Double-quoted section: read until closing double quote.
			i++ // skip opening quote
			for i < n && content[i] != '"' {
				value.WriteByte(content[i])
				i++
			}
			if i < n {
				i++ // skip closing quote
			}
		case content[i] == '\'':
			// Single-quoted section: read until closing single quote.
			i++ // skip opening quote
			for i < n && content[i] != '\'' {
				value.WriteByte(content[i])
				i++
			}
			if i < n {
				i++ // skip closing quote
			}
		case isDelimiter(content[i]):
			return value.String(), i
		default:
			// Before consuming, check if this looks like a new KEY= (handles missing spaces between assignments).
			if looksLikeEnvAssignment(content, i) {
				return value.String(), i
			}
			value.WriteByte(content[i])
			i++
		}
	}
	return value.String(), i
}

func isDelimiter(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == ';'
}

func isEnvKeyStart(c byte) bool {
	return (c >= 'A' && c <= 'Z') || c == '_'
}

func isEnvKeyChar(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}

// skipToken advances past the current non-whitespace token, respecting quoted sections.
func skipToken(content string, i int) int {
	n := len(content)
	for i < n && content[i] != ' ' && content[i] != '\t' && content[i] != '\n' && content[i] != ';' {
		switch content[i] {
		case '"':
			i++
			for i < n && content[i] != '"' {
				i++
			}
			if i < n {
				i++
			}
		case '\'':
			i++
			for i < n && content[i] != '\'' {
				i++
			}
			if i < n {
				i++
			}
		default:
			i++
		}
	}
	return i
}

// looksLikeEnvAssignment checks if position i starts a KEY= pattern (at least 2-char uppercase key followed by '=').
func looksLikeEnvAssignment(content string, i int) bool {
	n := len(content)
	if i >= n || !isEnvKeyStart(content[i]) {
		return false
	}
	j := i + 1
	for j < n && isEnvKeyChar(content[j]) {
		j++
	}
	return j < n && content[j] == '=' && j-i >= 1
}

// envSliceToMap converts a slice of "KEY=VALUE" strings into a map.
// For duplicate keys the last value wins, matching exec.Cmd behavior.
func envSliceToMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, entry := range env {
		k, v, _ := strings.Cut(entry, "=")
		m[k] = v
	}
	return m
}

func (a *App) Provision(ctx context.Context, flags ProvisionFlags) (*ProvisionResult, error) {
	provisionResult, _, err := a.provision(ctx, flags)
	return provisionResult, err
}

func (a *App) buildProvisionCmd(ctx context.Context, flags ProvisionFlags) (*exec.Cmd, *egresscheck.Config, error) {
	// If NBC command is provided, we prioritize it over the aks node config for provisioning.
	switch {
	case flags.NBCCmd != "":
		cmd, err := buildCmdFromNBCCmd(ctx, flags.NBCCmd)
		if err != nil {
			return nil, nil, err
		}
		cseEnv, readErr := readNBCCmdEnvVars(flags.NBCCmd)
		if readErr != nil {
			slog.Warn("could not read nbc-cmd for egress-check config", "path", flags.NBCCmd, "error", readErr)
			return cmd, nil, nil
		}
		if len(cseEnv) == 0 {
			return cmd, nil, nil
		}
		cfg := configFromCSEEnv(cseEnv)
		return cmd, &cfg, nil
	case flags.ProvisionConfig != "":
		return buildCmdAndEgressConfigFromProvisionConfig(ctx, flags.ProvisionConfig, a.getGPUComponentsFilePath())
	default:
		return nil, nil, errors.New("--provision-config or --nbc-cmd is required")
	}
}

func (a *App) provision(ctx context.Context, flags ProvisionFlags) (*ProvisionResult, *egresscheck.Config, error) {
	provisionResult := &ProvisionResult{}

	cmd, egressCfg, err := a.buildProvisionCmd(ctx, flags)
	if err != nil {
		provisionResult.ExitCode = strconv.Itoa(240)
		provisionResult.Error = err.Error()
		return provisionResult, nil, err
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = io.MultiWriter(os.Stdout, &stdoutBuf)
	cmd.Stderr = io.MultiWriter(os.Stderr, &stderrBuf)
	err = a.cmdRun(cmd)
	exitCode := -1
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}

	// If both flags are provided, compare environments.
	// This is best-effort and should not block provisioning.
	if flags.ProvisionConfig != "" && flags.NBCCmd != "" {
		slog.Info("ProvisionConfig and NBCCmd both provided, comparing envs")
		compareEnvs(ctx, flags, a.eventLogger, a.getGPUComponentsFilePath())
	}

	slog.Info("CSE finished", "exitCode", exitCode, "stdout", stdoutBuf.String(), "stderr", stderrBuf.String(), "error", err)
	provisionResult.ExitCode = strconv.Itoa(exitCode)
	provisionResult.Error = fmt.Sprintf("%v", err)
	provisionResult.Output = strings.Join([]string{stdoutBuf.String(), stderrBuf.String()}, "\n")
	return provisionResult, egressCfg, err
}

func removeProvisioningInputs(flags ProvisionFlags) error {
	var errs []error
	for _, path := range []string{flags.NBCCmd, flags.ProvisionConfig} {
		if path == "" {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove provisioning input %s: %w", path, err))
		}
	}
	return errors.Join(errs...)
}

// Persist cleanup failures atomically so status readers never see partial JSON.
func writeProvisioningFile(path string, content []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".aks-node-controller-input-*")
	if err != nil {
		return err
	}
	defer func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}()
	if _, err := file.Write(content); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func (a *App) reportProvisionStatus(ctx context.Context, result *ProvisionResult, provisionErr error) {
	markerPath := a.readyReportMarkerPath
	if markerPath == "" {
		markerPath = osCfg.ReadyReportMarkerPath
	}
	if markerPath == "" {
		return
	}
	if _, err := os.Stat(markerPath); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Error("failed to stat Ready reporting handoff marker", "path", markerPath, "error", err)
		}
		return
	}

	description := ""
	if provisionErr != nil {
		var err error
		description, err = provisionFailureDescription(result)
		if err != nil {
			slog.Error("failed to format CSE failure description", "error", err)
			description = fmt.Sprintf("ExitCode: %s, %s", result.ExitCode, result.Error)
		}
	}
	reporter := a.goalStateReporter
	if reporter == nil {
		reporter = reportGoalState
	}
	if err := reporter(ctx, provisionErr != nil, description); err != nil {
		slog.Error("failed to report provisioning status to Azure fabric", "error", err)
	}
}

// runProvision encapsulates execution for the "provision" subcommand after CLI parsing.
// It returns an error describing any failure; callers should pass that error to
// writeCompleteFileOnError so the sentinel file can be written on fail-fast paths.
//
// Deferred panic recovery must update the returned result and error.
func (a *App) runProvision(ctx context.Context, flags ProvisionFlags, dryRun bool) (provisionResult *ProvisionResult, provisionErr error) {
	provisionResult = &ProvisionResult{}

	defer func() {
		if r := recover(); r != nil {
			slog.Error("panic recovered in runProvision", "panic", r)
			provisionResult.ExitCode = strconv.Itoa(240)
			provisionResult.Error = fmt.Sprintf("panic during provisioning: %v", r)
			provisionErr = fmt.Errorf("panic during provisioning: %v", r)
			a.writeCompleteFileOnError(provisionResult, provisionErr)
		}
		if !dryRun {
			a.reportProvisionStatus(ctx, provisionResult, provisionErr)
		}
	}()

	if flags.ProvisionConfig == "" && flags.NBCCmd == "" {
		provisionResult.ExitCode = strconv.Itoa(240)
		provisionResult.Error = "--provision-config or --nbc-cmd is required"
		provisionErr = errors.New(provisionResult.Error)
		return provisionResult, provisionErr
	}

	if dryRun {
		a.cmdRun = cmdRunnerDryRun
	}
	_, statErr := os.Stat(osCfg.ProvisionCompleteFilePath)
	alreadyComplete := statErr == nil
	var egressCfg *egresscheck.Config
	provisionResult, egressCfg, provisionErr = a.provision(ctx, flags)
	if !dryRun && provisionResult.ExitCode != "240" {
		// Launch egress-check on both success and non-zero CSE exits (such as
		// ERR_OUTBOUND_CONN_FAIL=50), skipping pre-CSE validation failures (exit 240).
		// On non-zero CSE exits, run inline before returning so the VM cannot be deleted
		// after failure reporting before detached probes finish emitting telemetry.
		inline := provisionErr != nil || provisionResult.ExitCode != "0"
		a.triggerEgressCheckFailOpen(ctx, egressCfg, alreadyComplete, inline)
	}
	if dryRun || provisionErr != nil || provisionResult.ExitCode != "0" {
		return provisionResult, provisionErr
	}
	// Environment comparison is the last consumer of provisioning inputs.
	// PIS receives fresh inputs for nodePrep, so bake-time copies can also be removed.
	if err := removeProvisioningInputs(flags); err != nil {
		provisionErr = fmt.Errorf("clean up provisioning inputs: %w", err)
		provisionResult.ExitCode = "240"
		provisionResult.Error = provisionErr.Error()
		data, persistErr := json.Marshal(provisionResult)
		if persistErr == nil {
			persistErr = writeProvisioningFile(osCfg.ProvisionJSONFilePath, data)
		}
		if persistErr != nil {
			provisionErr = errors.Join(provisionErr, fmt.Errorf("write cleanup failure status: %w", persistErr))
		}
		return provisionResult, provisionErr
	}
	slog.Info("Removed provisioning input files")

	return provisionResult, provisionErr
}

// writeCompleteFileOnError writes the provision.complete sentinel if err is non-nil,
// allowing provision-wait mode to unblock early on fail-fast validation errors.
func (a *App) writeCompleteFileOnError(provisionResult *ProvisionResult, err error) {
	if err == nil {
		return
	}
	if _, statErr := os.Stat(osCfg.ProvisionJSONFilePath); statErr != nil && errors.Is(statErr, os.ErrNotExist) {
		data, err := json.Marshal(provisionResult)
		if err != nil {
			slog.Error("failed to marshal provision result", "error", err)
		}
		baseDir := filepath.Dir(osCfg.ProvisionJSONFilePath)
		if writeErr := os.MkdirAll(baseDir, 0755); writeErr != nil {
			slog.Error("failed to create directory for provision.json file", "path", baseDir, "error", writeErr)
		}
		if writeErr := os.WriteFile(osCfg.ProvisionJSONFilePath, data, 0600); writeErr != nil {
			slog.Error("failed to write provision.json file", "path", osCfg.ProvisionJSONFilePath, "error", writeErr)
		}
	}
	if _, statErr := os.Stat(osCfg.ProvisionCompleteFilePath); statErr == nil {
		return // already exists
	} else if !errors.Is(statErr, os.ErrNotExist) { // unexpected error
		slog.Error("failed to stat provision.complete file", "path", osCfg.ProvisionCompleteFilePath, "error", statErr)
		return
	}
	if writeErr := os.WriteFile(osCfg.ProvisionCompleteFilePath, []byte{}, 0600); writeErr != nil {
		slog.Error("failed to write provision.complete file", "path", osCfg.ProvisionCompleteFilePath, "error", writeErr)
	}
}

func (a *App) ProvisionWait(ctx context.Context, filepaths ProvisionStatusFiles) (string, error) {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return "", fmt.Errorf("failed to create watcher: %w", err)
	}
	defer watcher.Close()
	// Watch the directory containing the provision complete file
	dir := filepath.Dir(filepaths.ProvisionCompleteFile)
	if err = os.MkdirAll(dir, 0755); err != nil { // create the directory if it doesn't exist
		return "", fmt.Errorf("failed to create directory %s: %w", dir, err)
	}
	if err = watcher.Add(dir); err != nil {
		return "", fmt.Errorf("failed to watch directory: %w", err)
	}

	if _, statErr := os.Stat(filepaths.ProvisionCompleteFile); statErr == nil {
		// Fast path: provision.complete already exists when we enter. Avoid watcher overhead.
		// We read and evaluate once and return immediately. Only this branch executes in this scenario.
		return readAndEvaluateProvision(filepaths.ProvisionJSONFile)
	}

	for {
		select {
		case event := <-watcher.Events:
			if event.Op&fsnotify.Create == fsnotify.Create && event.Name == filepaths.ProvisionCompleteFile {
				// Event path: provision.complete was created after we started watching. Read and evaluate now.
				// This is mutually exclusive with the fast path above; only one of these calls runs per invocation.
				return readAndEvaluateProvision(filepaths.ProvisionJSONFile)
			}

		case err := <-watcher.Errors:
			return "", fmt.Errorf("error watching file: %w", err)
		case <-ctx.Done():
			return "", fmt.Errorf("context deadline exceeded waiting for provision complete: %w", ctx.Err())
		}
	}
}

// evaluateProvisionStatus inspects the serialized CSEStatus (provision.json contents).
// If ExitCode is non-zero we return an error so that provision-wait exits with a failure code.
// We still surface the full JSON on stdout (handled by caller) for diagnostics.
func evaluateProvisionStatus(data []byte) error {
	var result ProvisionResult
	if err := json.Unmarshal(data, &result); err != nil {
		return fmt.Errorf("parse provision.json: %w", err)
	}
	if result.ExitCode == "" {
		return fmt.Errorf("missing ExitCode in provision.json")
	}
	code, err := strconv.Atoi(result.ExitCode)
	if err != nil {
		return fmt.Errorf("invalid ExitCode in provision.json: %s", result.ExitCode)
	}
	if code != 0 {
		outSnippet := result.Output
		return cli.Exit(
			fmt.Sprintf("provision failed: exitCode=%d error=%s output=%q", code, result.Error, outSnippet),
			code,
		)
	}
	return nil
}

// readAndEvaluateProvision reads provision.json content from the given path and evaluates its status.
// It returns the raw JSON string plus any error derived from its parsed ExitCode.
func readAndEvaluateProvision(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("failed to read provision.json: %w. One reason could be that AKSNodeConfig is not properly set", err)
	}
	return string(data), evaluateProvisionStatus(data)
}

var _ ExitCoder = &exec.ExitError{}

type ExitCoder interface {
	error
	ExitCode() int
}

func errToExitCode(err error) int {
	if err == nil {
		return 0
	}
	if exitErr, ok := errors.AsType[ExitCoder](err); ok {
		return exitErr.ExitCode()
	}
	return 1
}
