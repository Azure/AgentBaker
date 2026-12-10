package scenario

import (
	"bytes"
	"compress/gzip"
	"context"
	crand "crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Azure/agentbaker/aks-node-controller/pkg/nodeconfigutils"
	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/agentbaker/e2e/logging"
	"github.com/Azure/agentbaker/pkg/agent"
	"github.com/Azure/agentbaker/pkg/agent/datamodel"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v8"
	"gopkg.in/yaml.v3"
)

const (
	loadBalancerBackendAddressPoolIDTemplate = "/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/loadBalancers/kubernetes/backendAddressPools/aksOutboundBackendPool"
	hotfixMarker                             = "#hotfix-marker"
)

type scriptHotfixFixtureNodeCustomData struct {
	WriteFiles []scriptHotfixFixtureWriteFile `yaml:"write_files"`
}

type scriptHotfixFixtureWriteFile struct {
	Path        string `yaml:"path"`
	Permissions string `yaml:"permissions"`
	Encoding    string `yaml:"encoding"`
	Owner       string `yaml:"owner"`
	Content     string `yaml:"content"`
}

func compileAndUploadAKSNodeController(ctx context.Context, arch string) (string, error) {
	binary, err := compileAKSNodeController(ctx, arch)
	if err != nil {
		return "", err
	}
	defer binary.Close()
	return uploadAKSNodeController(ctx, binary)
}

func compileAndUploadAKSNodeControllerWithVersion(ctx context.Context, arch, version string) (string, error) {
	binary, err := compileAKSNodeControllerWithVersion(ctx, arch, version)
	if err != nil {
		return "", err
	}
	defer binary.Close()
	return uploadAKSNodeController(ctx, binary)
}

func compileAndUploadAKSNodeControllerWithScriptHotfix(
	ctx context.Context,
	arch string,
	fixture ScriptHotfixFixture,
) (string, error) {
	buildDir, err := os.MkdirTemp("", "aks-node-controller-script-hotfix-*")
	if err != nil {
		return "", fmt.Errorf("create isolated ANC build directory: %w", err)
	}
	defer os.RemoveAll(buildDir)

	repoRoot, err := findRepoRoot()
	if err != nil {
		return "", err
	}
	sourceDir := filepath.Join(repoRoot, "aks-node-controller")
	if err := os.CopyFS(buildDir, os.DirFS(sourceDir)); err != nil {
		return "", fmt.Errorf("copy ANC module for isolated script-hotfix build: %w", err)
	}
	if err := writeScriptHotfixFixture(buildDir, fixture); err != nil {
		return "", err
	}

	binary, err := compileAKSNodeControllerInDir(ctx, arch, buildDir)
	if err != nil {
		return "", err
	}
	defer binary.Close()
	return uploadAKSNodeController(ctx, binary)
}

func uploadAKSNodeController(ctx context.Context, binary *os.File) (string, error) {
	uniqueSuffix := randomLowercaseString(6)
	blobPath := fmt.Sprintf("%s/aks-node-controller-%s", time.Now().UTC().Format("2006-01-02-15-04-05"), uniqueSuffix)
	logging.Logf(ctx, "uploading aks-node-controller binary to blob path %s", blobPath)
	url, err := config.Azure.UploadAndGetSignedLink(ctx, blobPath, binary)
	if err != nil {
		return "", fmt.Errorf("failed to upload aks-node-controller binary: %w", err)
	}
	return url, nil
}

func compileAKSNodeController(ctx context.Context, arch string) (*os.File, error) {
	return compileAKSNodeControllerWithVersion(ctx, arch, "")
}

func compileAKSNodeControllerWithVersion(ctx context.Context, arch, version string) (*os.File, error) {
	repoRoot, err := findRepoRoot()
	if err != nil {
		return nil, err
	}
	return compileAKSNodeControllerInDirWithVersion(ctx, arch, filepath.Join(repoRoot, "aks-node-controller"), version)
}

func compileAKSNodeControllerInDir(ctx context.Context, arch, buildDir string) (*os.File, error) {
	return compileAKSNodeControllerInDirWithVersion(ctx, arch, buildDir, "")
}

func compileAKSNodeControllerInDirWithVersion(ctx context.Context, arch, buildDir, version string) (*os.File, error) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		return nil, fmt.Errorf("failed to find go binary in PATH: %w", err)
	}
	// Each build gets its own output directory. Scenarios compile concurrently (see
	// --parallel, default 60) and the caches in cache.go are per-function, so a shared
	// output path lets an unversioned build and a version-stamped build overwrite each
	// other between `go build` and the upload's read - handing a scenario the wrong
	// binary. A unique directory removes the shared path entirely.
	outDir, err := os.MkdirTemp("", "aks-node-controller-out-*")
	if err != nil {
		return nil, fmt.Errorf("create aks-node-controller output directory: %w", err)
	}
	outPath := filepath.Join(outDir, "aks-node-controller-"+arch)
	args := []string{"build", "-o", outPath, "-v"}
	if version != "" {
		args = append(args, "-ldflags", "-X main.Version="+version)
	}
	cmd := exec.CommandContext(ctx, goBin, args...)
	cmd.Dir = buildDir
	cmd.Env = append(os.Environ(),
		"CGO_ENABLED=0",
		"GOOS=linux",
		"GOARCH="+arch,
	)
	logging.Logf(ctx, "compiling aks-node-controller: %q", cmd.String())
	log, err := cmd.CombinedOutput()
	if err != nil {
		os.RemoveAll(outDir)
		return nil, fmt.Errorf("failed to compile aks-node-controller: %s", string(log))
	}
	f, err := os.Open(outPath)
	// Do not remove outDir here: the returned file handle must remain usable after this
	// function returns, and deleting its containing directory while the file is still
	// open is not portable across platforms (notably Windows). Keep the directory for
	// the lifetime of the returned file and only clean it up on error paths here.
	if err != nil {
		os.RemoveAll(outDir)
		return nil, fmt.Errorf("failed to open compiled aks-node-controller binary: %w", err)
	}
	return f, nil
}

func writeScriptHotfixFixture(buildDir string, fixture ScriptHotfixFixture) error {
	validPlatforms := map[string]bool{
		"ubuntu":  true,
		"mariner": true,
	}
	if !validPlatforms[fixture.Platform] {
		return fmt.Errorf("invalid script-hotfix fixture platform %q", fixture.Platform)
	}
	if len(fixture.Files) == 0 {
		return fmt.Errorf("script-hotfix fixture has no files")
	}

	generatedDir := filepath.Join(buildDir, "generated")
	rendered := scriptHotfixFixtureNodeCustomData{}
	destinations := make(map[string]bool, len(fixture.Files))
	for _, file := range fixture.Files {
		if !path.IsAbs(file.Destination) ||
			path.Clean(file.Destination) != file.Destination ||
			strings.Contains(file.Destination, `\`) {
			return fmt.Errorf("invalid script-hotfix fixture destination %q", file.Destination)
		}
		if destinations[file.Destination] {
			return fmt.Errorf("duplicate script-hotfix fixture destination %q", file.Destination)
		}
		destinations[file.Destination] = true
		mode, err := strconv.ParseUint(file.Mode, 8, 32)
		if err != nil || mode == 0 || mode > 0o777 {
			return fmt.Errorf("invalid script-hotfix fixture mode %q", file.Mode)
		}
		if len(file.Payload) == 0 {
			return fmt.Errorf("script-hotfix fixture payload for %q is empty", file.Destination)
		}
		rendered.WriteFiles = append(rendered.WriteFiles, scriptHotfixFixtureWriteFile{
			Path:        file.Destination,
			Permissions: file.Mode,
			Encoding:    "base64",
			Owner:       "root",
			Content:     base64.StdEncoding.EncodeToString(file.Payload),
		})
	}
	data, err := yaml.Marshal(rendered)
	if err != nil {
		return fmt.Errorf("marshal rendered script-hotfix fixture: %w", err)
	}
	outputPath := filepath.Join(
		generatedDir,
		"rendered_nodecustomdata_"+fixture.Platform+".yml",
	)
	if err := os.WriteFile(outputPath, data, 0o600); err != nil {
		return fmt.Errorf("write rendered script-hotfix fixture: %w", err)
	}
	return nil
}

// maxOutboundCSERetries bounds how many times node provisioning is retried when the
// CSE outbound connectivity preflight check fails (ERR_OUTBOUND_CONN_FAIL / exit 50).
// This is a known transient e2e-infrastructure flake; a genuine product regression
// fails on every attempt and still surfaces once the budget is exhausted.
const maxOutboundCSERetries = 2

// maxCreateRetries bounds retries of transient Azure create errors (see isRetryableVMCreationError).
const maxCreateRetries = 9

const vmLogCollectionTimeout = 4 * time.Minute

func ConfigureAndCreateVM(ctx context.Context, s *Scenario) (*ScenarioVM, error) {
	vm, err := createVMWithRetries(ctx, s)

	// Register teardown once, for the terminal VM. Retried VMs are deleted synchronously
	// inside createVMWithRetries.
	s.Cleanup(func(ctx context.Context) error {
		if vm != nil {
			defer cleanupBastionTunnel(vm.SSHClient)
		}
		logErr := runWithPanicRecovery(ctx, func(ctx context.Context) error {
			extractLogsFromVM(ctx, s, vm)
			return nil
		})
		if config.Config.KeepVM {
			logging.Logf(ctx, "vm %q will be retained for debugging purposes, please make sure to manually delete it later", s.Runtime.VMName)
			if keyErr := writeToFile(s.artifactName, "sshkey", string(config.VMSSHPrivateKey)); keyErr != nil {
				logging.Logf(ctx, "failed to write retained vm %s private ssh key to disk: %s", s.Runtime.VMName, keyErr)
			}
			return logErr
		}
		return errors.Join(logErr, deleteVM(ctx, s, false))
	})

	if skipErr := skipIfSKUNotAvailableErr(err, s.Config.SkipOnCapacityError); skipErr != nil {
		return vm, skipErr
	}

	return vm, err
}

// createVMWithRetries recreates the VM after two kinds of transient failure, each with its own budget:
//   - Azure create errors (isRetryableVMCreationError).
//   - The Linux CSE outbound connectivity preflight check (curl mcr.microsoft.com, optionally via
//     the e2e proxy), which intermittently fails all of its own retries and exits
//     ERR_OUTBOUND_CONN_FAIL (50) before kubelet starts.
//
// The failed VM is deleted before each retry: a failed or partially provisioned VM can't be reused.
func createVMWithRetries(ctx context.Context, s *Scenario) (*ScenarioVM, error) {
	defer logging.LogStepf(ctx, "creating VM %s", s.Runtime.VMName)()
	model, extensions, err := createVMModel(ctx, s)
	if err != nil {
		return &ScenarioVM{}, err
	}
	resourceGroupName := *s.Runtime.Cluster.Model.Properties.NodeResourceGroup

	createRetries, outboundRetries := 0, 0
	for {
		vm, err := createVM(ctx, s, resourceGroupName, model, extensions, DialSSHOverBastion)
		switch {
		case err == nil:
			return vm, nil
		case isRetryableVMCreationError(err) && !shouldSurfaceCapacityError(s, err) && createRetries < maxCreateRetries:
			createRetries++
		case isOutboundCSEFlake(s, vm) && outboundRetries < maxOutboundCSERetries:
			outboundRetries++
		default:
			return vm, err
		}
		logging.Logf(ctx, "recreating VM %s (create retries %d/%d, outbound CSE retries %d/%d) after: %v",
			s.Runtime.VMName, createRetries, maxCreateRetries, outboundRetries, maxOutboundCSERetries, err)
		cleanupBastionTunnel(vm.SSHClient)
		if deleteErr := deleteVM(ctx, s, true); deleteErr != nil {
			return vm, errors.Join(err, fmt.Errorf("delete VM before retry: %w", deleteErr))
		}
		select {
		case <-ctx.Done():
			return vm, err
		case <-time.After(5 * time.Second):
		}
	}
}

// isOutboundCSEFlake reads the CSE exit code from the instance view that createVM fetched after
// the failure. The ARM error does not reliably embed the CSE status JSON.
func isOutboundCSEFlake(s *Scenario, vm *ScenarioVM) bool {
	if s.IsWindows() || config.Config.KeepVM || vm == nil {
		return false
	}
	for _, status := range cseStatuses(vm.VM) {
		if cseStatus, err := parseLinuxCSEMessage(*status); err == nil && cseStatus.ExitCode != "" {
			return cseStatus.ExitCode == cseExitCodeOutboundConnFail
		}
	}
	return false
}

// cseStatuses returns the CSE extension statuses from a VM instance view. Other extensions
// (e.g. Compute.AKS.Linux.AKSNode) report unrelated status messages.
func cseStatuses(vm *armcompute.VirtualMachine) []*armcompute.InstanceViewStatus {
	if vm == nil || vm.Properties == nil || vm.Properties.InstanceView == nil {
		return nil
	}
	for _, extension := range vm.Properties.InstanceView.Extensions {
		if extension != nil && extension.Name != nil && *extension.Name == cseExtensionName {
			var statuses []*armcompute.InstanceViewStatus
			for _, status := range extension.Statuses {
				if status != nil {
					statuses = append(statuses, status)
				}
			}
			return statuses
		}
	}
	return nil
}

func getVMWithInstanceView(ctx context.Context, s *Scenario) (armcompute.VirtualMachine, error) {
	resp, err := config.Azure.VMs.Get(ctx, *s.Runtime.Cluster.Model.Properties.NodeResourceGroup, s.Runtime.VMName, &armcompute.VirtualMachinesClientGetOptions{
		Expand: to.Ptr(armcompute.InstanceViewTypesInstanceView),
	})
	return resp.VirtualMachine, err
}

// deleteVM deletes the scenario VM; its OS disk and NICs use DeleteOption=Delete.
// wait=true lets the caller reuse the VM name.
func deleteVM(ctx context.Context, s *Scenario, wait bool) error {
	if wait {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
	}
	poller, err := config.Azure.VMs.BeginDelete(ctx, *s.Runtime.Cluster.Model.Properties.NodeResourceGroup, s.Runtime.VMName, &armcompute.VirtualMachinesClientBeginDeleteOptions{
		ForceDeletion: to.Ptr(true),
	})
	if err != nil {
		var respErr *azcore.ResponseError
		if errors.As(err, &respErr) && respErr.StatusCode == http.StatusNotFound {
			return nil
		}
		return fmt.Errorf("begin deleting vm %q: %w", s.Runtime.VMName, err)
	}
	if !wait {
		return nil
	}
	if _, err := poller.PollUntilDone(ctx, config.PollUntilDoneOptions()); err != nil {
		return fmt.Errorf("wait for deleting vm %q: %w", s.Runtime.VMName, err)
	}
	return nil
}

// CustomDataWithNBCCmdHack is similar to baker.boothooktemplate, but it uses a hack to run new aks-node-controller binary.
// Original aks-node-controller isn't run because it fails systemd check validating aks-node-controller-config.json exists
// (check aks-node-controller.service for details).
// with a coreos.units block to define and start the service instead.
func CustomDataWithNBCCmdHack(customData, binaryURL string) (string, error) {
	decoded, err := base64.StdEncoding.DecodeString(customData)
	if err != nil {
		return "", fmt.Errorf("decode custom data: %w", err)
	}

	binaryDownloadCmd := fmt.Sprintf("curl -fSL --retry 10 --retry-delay 2 --retry-connrefused \"%s\" -o /opt/azure/containers/aks-node-controller-hotfix && chmod +x /opt/azure/containers/aks-node-controller-hotfix", binaryURL)
	rendered, err := mutateScriptlessCustomData(decoded, func(script string) (string, error) {
		if !strings.Contains(script, hotfixMarker) {
			return "", fmt.Errorf("hotfix marker %q not found in custom data", hotfixMarker)
		}
		return strings.ReplaceAll(script, hotfixMarker, binaryDownloadCmd), nil
	})
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(rendered), nil
}

// Mutate the script rather than the serialized YAML so multiline shell commands
// retain their indentation and cannot overwrite the datasource configuration.
func mutateScriptlessCustomData(decoded []byte, mutate func(string) (string, error)) ([]byte, error) {
	header, _, _ := strings.Cut(string(decoded), "\n")
	if header != "#cloud-config-archive" {
		script, err := mutate(string(decoded))
		return []byte(script), err
	}
	var document yaml.Node
	if err := yaml.Unmarshal(decoded, &document); err != nil {
		return nil, fmt.Errorf("parse scriptless cloud-config: %w", err)
	}
	if len(document.Content) != 1 {
		return nil, fmt.Errorf("scriptless custom data must contain one YAML document")
	}
	root := document.Content[0]
	var scriptNode *yaml.Node
	if root.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("scriptless cloud-config-archive must contain a sequence")
	}
	for _, part := range root.Content {
		if part.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("scriptless archive parts must be mappings")
		}
		var content *yaml.Node
		var contentType string
		for i := 0; i+1 < len(part.Content); i += 2 {
			switch part.Content[i].Value {
			case "type":
				contentType = part.Content[i+1].Value
			case "content":
				content = part.Content[i+1]
			}
		}
		if contentType != "text/cloud-boothook" {
			continue
		}
		if scriptNode != nil || content == nil || content.Kind != yaml.ScalarNode || content.Tag != "!!str" {
			return nil, fmt.Errorf("scriptless archive requires exactly one string boothook")
		}
		scriptNode = content
	}
	if scriptNode == nil {
		return nil, fmt.Errorf("scriptless custom data missing provisioning script")
	}
	script, err := mutate(scriptNode.Value)
	if err != nil {
		return nil, err
	}
	scriptNode.Value = script
	// The user-data header is emitted explicitly below.
	document.HeadComment = ""
	root.HeadComment = ""
	root.Content[0].HeadComment = ""
	rendered, err := yaml.Marshal(&document)
	if err != nil {
		return nil, fmt.Errorf("serialize scriptless cloud-config: %w", err)
	}
	return append([]byte(header+"\n"), rendered...), nil
}

// CustomDataWithANCHotfixFlowFixture seeds the hotfix pointer that download-hotfix reads,
// replaces the VHD-baked ANC with a PR-built binary stamped to the hotfix base version, and
// replaces the generated NBC command with a trivial successful command.
//
// Stamping the binary is what keeps the scenario honest: download-hotfix only upgrades when the
// running binary shares the pointer's YYYYMM.DD base and sits at a strictly lower patch, so an
// unstamped node would silently log "ANC version not targeted by hotfix" and still pass.
//
// Run check-hotfix before replacing the bootstrap inputs, then seed the download pointer
// independently of the LPS response. Leave the launcher feature flag unset to avoid a second check.
func CustomDataWithANCHotfixFlowFixture(customData, binaryURL string) (string, error) {
	decoded, err := base64.StdEncoding.DecodeString(customData)
	if err != nil {
		return "", fmt.Errorf("decode custom data: %w", err)
	}

	fixtureCmd := fmt.Sprintf(`curl -fSL --retry 10 --retry-delay 2 --retry-connrefused %[4]q -o %[5]s
chmod +x %[5]s
%[5]s check-hotfix

cat >%[1]s <<'EOF'
{"hotfixes":{%[2]q:%[3]q}}
EOF
chmod 0644 %[1]s

cat >%[6]s <<'EOF'
set -eu
echo "ok"
mkdir -p %[7]s
echo '{"ExitCode":"0","Error":"","Output":"%[9]s"}' >%[7]s/provision.json
touch %[8]s
echo "%[9]s"
EOF
chmod 0600 %[6]s`,
		ancHotfixPointerPath,
		hotfixBaseVersion(ancHotfixFlowBaseVersion),
		ancHotfixFlowTargetVersion,
		binaryURL,
		ancBakedBinaryPath,
		ancNBCCmdPath,
		filepath.Dir(provisionJSONPath),
		provisionCompletePath,
		ancNBCCmdMarker,
	)

	rendered, err := mutateScriptlessCustomData(decoded, func(script string) (string, error) {
		if !strings.Contains(script, hotfixMarker) {
			return "", fmt.Errorf("hotfix marker %q not found in custom data", hotfixMarker)
		}
		return strings.Replace(script, hotfixMarker, fixtureCmd, 1), nil
	})
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(rendered), nil
}

func createVMModel(ctx context.Context, s *Scenario) (armcompute.VirtualMachine, []*armcompute.VirtualMachineExtension, error) {
	if s == nil || s.Runtime == nil || s.Runtime.Cluster == nil || s.Runtime.Cluster.Model == nil ||
		s.Runtime.Cluster.Model.Name == nil || s.Runtime.Cluster.Model.Properties == nil ||
		s.Runtime.Cluster.Model.Properties.NodeResourceGroup == nil || s.Runtime.Cluster.KubeletIdentity == nil ||
		s.Runtime.Cluster.KubeletIdentity.ResourceID == nil || s.VHD == nil {
		return armcompute.VirtualMachine{}, nil, fmt.Errorf("scenario runtime is incomplete for VM model creation")
	}
	cluster := s.Runtime.Cluster
	var nodeBootstrapping *datamodel.NodeBootstrapping
	ab, err := agent.NewAgentBaker()
	if err != nil {
		return armcompute.VirtualMachine{}, nil, fmt.Errorf("create AgentBaker: %w", err)
	}
	var cse, customData, aksNodeConfig string

	if s.Runtime.AKSNodeConfig != nil {
		if s.Runtime.NBC != nil && s.Runtime.NBC.EnableScriptlessAKSNodeConfig {
			if err := nodeconfigutils.Validate(s.Runtime.AKSNodeConfig); err != nil {
				return armcompute.VirtualMachine{}, nil, fmt.Errorf("validate AKS node config: %w", err)
			}
		}
		aksNodeConfigBytes, err := nodeconfigutils.MarshalConfigurationV1(s.Runtime.AKSNodeConfig)
		if err != nil {
			return armcompute.VirtualMachine{}, nil, fmt.Errorf("marshal AKS node config: %w", err)
		}
		aksNodeConfig = string(aksNodeConfigBytes)
		if s.Runtime.NBC == nil {
			return armcompute.VirtualMachine{}, nil, fmt.Errorf("AKS node config is set without an NBC")
		}
		s.Runtime.NBC.AKSNodeConfigJSON = aksNodeConfig
	}

	if s.Runtime.NBC != nil {
		nodeBootstrapping, err = ab.GetNodeBootstrapping(ctx, s.Runtime.NBC)
		if err != nil {
			return armcompute.VirtualMachine{}, nil, fmt.Errorf("get node bootstrapping artifacts: %w", err)
		}
	}
	if nodeBootstrapping == nil {
		return armcompute.VirtualMachine{}, nil, fmt.Errorf("node bootstrapping artifacts are nil")
	}

	scriptlessProvisioningEnabled := usesScriptlessProvisioning(s)

	cse = nodeBootstrapping.CSE
	customData = nodeBootstrapping.CustomData
	if s.Config.ANCHotfixFlowFixture {
		if !enableScriptlessCompilation(s) {
			return armcompute.VirtualMachine{}, nil, fmt.Errorf(
				"ANC hotfix flow fixture requires scriptless ANC compilation",
			)
		}
		binaryURL, err := compileAndUploadAKSNodeControllerWithVersion(ctx, s.VHD.Arch, ancHotfixFlowBaseVersion)
		if err != nil {
			return armcompute.VirtualMachine{}, nil, fmt.Errorf("compile and upload version-stamped aks-node-controller binary: %w", err)
		}
		customData, err = CustomDataWithANCHotfixFlowFixture(customData, binaryURL)
		if err != nil {
			return armcompute.VirtualMachine{}, nil, fmt.Errorf("generate custom data with ANC hotfix flow fixture: %w", err)
		}
	} else if s.Config.ScriptHotfixFixture != nil {
		if !enableScriptlessCompilation(s) {
			return armcompute.VirtualMachine{}, nil, fmt.Errorf(
				"script-hotfix fixture requires scriptless ANC compilation",
			)
		}
		binaryURL, err := compileAndUploadAKSNodeControllerWithScriptHotfix(
			ctx,
			s.VHD.Arch,
			*s.Config.ScriptHotfixFixture,
		)
		if err != nil {
			return armcompute.VirtualMachine{}, nil, fmt.Errorf(
				"compile and upload ANC with script-hotfix fixture: %w",
				err,
			)
		}
		customData, err = CustomDataWithNBCCmdHack(customData, binaryURL)
		if err != nil {
			return armcompute.VirtualMachine{}, nil, fmt.Errorf(
				"generate custom data with script-hotfix ANC: %w",
				err,
			)
		}
	} else if enableScriptlessCompilation(s) {
		binaryURL, err := CachedCompileAndUploadAKSNodeController(ctx, s.VHD.Arch)
		if err != nil {
			return armcompute.VirtualMachine{}, nil, fmt.Errorf("compile and upload aks-node-controller binary: %w", err)
		}
		customData, err = CustomDataWithNBCCmdHack(customData, binaryURL)
		if err != nil {
			return armcompute.VirtualMachine{}, nil, fmt.Errorf("generate custom data with NBC cmd hack: %w", err)
		}
	}
	if len(s.Config.CustomDataWriteFiles) > 0 {
		customData, err = injectWriteFilesEntriesToCustomData(customData, s.Config.CustomDataWriteFiles)
		if err != nil {
			return armcompute.VirtualMachine{}, nil, fmt.Errorf("inject customData write_files entries: %w", err)
		}
	}
	if !config.Config.DisableScriptless && !scriptlessProvisioningEnabled && s.VHD.SupportsScriptless() {
		// Validate that the custom data doesn't contain any script content,
		// which indicates that the scriptless CSE is working as intended
		decodedCustomData, err := base64.StdEncoding.DecodeString(customData)
		if err != nil {
			return armcompute.VirtualMachine{}, nil, fmt.Errorf("decode custom data: %w", err)
		}
		reader, err := gzip.NewReader(bytes.NewReader(decodedCustomData))
		if err != nil {
			return armcompute.VirtualMachine{}, nil, fmt.Errorf("create custom data gzip reader: %w", err)
		}
		result, err := io.ReadAll(reader)
		closeErr := reader.Close()
		if err != nil {
			return armcompute.VirtualMachine{}, nil, fmt.Errorf("read gzip custom data: %w", err)
		}
		if closeErr != nil {
			return armcompute.VirtualMachine{}, nil, fmt.Errorf("close custom data gzip reader: %w", closeErr)
		}
		if !strings.Contains(string(result), "/opt/azure/containers/scriptless-cse-overrides.txt") {
			return armcompute.VirtualMachine{}, nil, fmt.Errorf("custom data contains other script content, but scriptless CSE CMD is enabled")
		}
	}

	if s.Runtime.NBC.IsCustomDataOnlyProvisioningEnabled() {
		cse = ""
	}

	// These two links are really for local development
	if config.Config.IsLocalBuild() {
		logging.Logf(ctx,
			"VM portal link: https://ms.portal.azure.com/#@microsoft.onmicrosoft.com/resource/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Compute/virtualMachines/%s/overview",
			config.Config.SubscriptionID,
			*cluster.Model.Properties.NodeResourceGroup,
			s.Runtime.VMName,
		)
		logging.Logf(ctx,
			"Managed cluster portal link: https://ms.portal.azure.com/#@microsoft.onmicrosoft.com/resource/subscriptions/%s/resourceGroups/%s/providers/Microsoft.ContainerService/managedClusters/%s/overview",
			config.Config.SubscriptionID,
			*cluster.Model.Properties.NodeResourceGroup,
			*cluster.Model.Name,
		)
	}

	model := getBaseVMModel(s, customData)

	// always assign the kubelet and e2e VM identities to the VM
	model.Identity = &armcompute.VirtualMachineIdentity{
		Type: to.Ptr(armcompute.ResourceIdentityTypeSystemAssignedUserAssigned),
		UserAssignedIdentities: map[string]*armcompute.UserAssignedIdentitiesValue{
			*s.Runtime.Cluster.KubeletIdentity.ResourceID:  {},
			config.Config.VMIdentityResourceID(s.Location): {},
		},
	}

	isAzureCNI, err := cluster.IsAzureCNI()
	if err != nil {
		return armcompute.VirtualMachine{}, nil, fmt.Errorf("checking if cluster is using Azure CNI: %w", err)
	}

	if isAzureCNI {
		err = addPodIPConfigsForAzureCNI(&model, s.Runtime.VMName, cluster)
		if err != nil {
			return armcompute.VirtualMachine{}, nil, err
		}
	}

	if err := s.PrepareVMModel(ctx, &model); err != nil {
		return armcompute.VirtualMachine{}, nil, err
	}

	useNVMe, err := useNVMeDiskPlacement(ctx, s, model)
	if err != nil {
		return armcompute.VirtualMachine{}, nil, err
	}
	if useNVMe {
		if model.Properties == nil || model.Properties.StorageProfile == nil ||
			model.Properties.StorageProfile.OSDisk == nil ||
			model.Properties.StorageProfile.OSDisk.DiffDiskSettings == nil {
			return armcompute.VirtualMachine{}, nil, fmt.Errorf("VM model is missing diff disk settings required for NVMe placement")
		}
		model.Properties.StorageProfile.OSDisk.DiffDiskSettings.Placement = to.Ptr(armcompute.DiffDiskPlacementNvmeDisk)
	}
	var extensions []*armcompute.VirtualMachineExtension
	if cse != "" {
		extensions = append(extensions, cseExtension(s, cse))
	}
	if s.Config.AKSNodeExtension {
		extensions = append(extensions, createVMExtensionLinuxAKSNode(ctx, s.Location))
	}
	return model, extensions, nil
}

// useNVMeDiskPlacement checks the VM size in the final model because VMConfigMutator
// can replace the default size (for example, an ARM64 scenario on an NVMe-only default SKU).
func useNVMeDiskPlacement(ctx context.Context, s *Scenario, model armcompute.VirtualMachine) (bool, error) {
	if s.Config.UseNVMe {
		return true, nil
	}
	if model.Properties == nil || model.Properties.HardwareProfile == nil || model.Properties.HardwareProfile.VMSize == nil {
		return false, fmt.Errorf("VM model is missing the VM size")
	}
	vmSize := string(*model.Properties.HardwareProfile.VMSize)
	sku, err := getVMSizeSKU(ctx, s.Location, vmSize)
	if err != nil {
		return false, fmt.Errorf("checking if VM size %q supports NVMe: %w", vmSize, err)
	}
	return config.SkuSupportsNVMe(sku), nil
}

func usesScriptlessNBCCSECmd(s *Scenario) bool {
	return usesScriptlessProvisioning(s) && !s.Runtime.NBC.EnableScriptlessAKSNodeConfig
}

func usesScriptlessProvisioning(s *Scenario) bool {
	if s == nil || s.Runtime == nil || s.Runtime.NBC == nil || s.VHD == nil {
		return false
	}
	nbc := s.Runtime.NBC
	return (nbc.EnableScriptlessAKSNodeConfig || nbc.EnableScriptlessNBCCSECmd) &&
		s.VHD.SupportsScriptless()
}

func enableScriptlessCompilation(s *Scenario) bool {
	if !usesScriptlessProvisioning(s) || config.Config.DisableScriptLessCompilation || s.Tags.NetworkIsolated || s.VHD.Flatcar {
		return false
	}
	// A scenario that ships CustomDataWriteFiles normally falls back to the
	// non-compiled path. The LPS scenarios need both: their write-files stage the
	// fetcher wrapper, and the compiled aks-node-controller is the binary under test.
	if s.Config.ForceScriptlessCompilation {
		return true
	}
	return len(s.Config.CustomDataWriteFiles) <= 0
}

func isRetryableVMCreationError(err error) bool {
	var respErr *azcore.ResponseError
	// only retry on Azure API errors with specific error codes
	if !errors.As(err, &respErr) {
		return false
	}
	// AllocationFailed on exotic SKUs (new GPUs) is often transient, so retry by default. It's not
	// a quota issue. SkipOnCapacityError scenarios opt out of the retry via shouldSurfaceCapacityError.
	if isAllocationFailure(err) {
		return true
	}
	// GalleryImageNotFound can happen transiently after image replication completes
	// due to Azure eventual consistency - the gallery API reports success but the
	// compute fabric in the target region hasn't fully propagated the image yet
	if respErr.StatusCode == 404 && respErr.ErrorCode == "GalleryImageNotFound" {
		return true
	}
	// Compute reports transient create failures as RetryableError.
	return respErr.ErrorCode == "RetryableError"
}

func createVM(
	ctx context.Context,
	s *Scenario,
	resourceGroupName string,
	model armcompute.VirtualMachine,
	extensions []*armcompute.VirtualMachineExtension,
	dialSSH func(context.Context, *Bastion, string, []byte) (*SSHClient, error),
) (*ScenarioVM, error) {
	vm := &ScenarioVM{}
	operation, err := config.Azure.VMs.BeginCreateOrUpdate(ctx, resourceGroupName, s.Runtime.VMName, model, nil)
	if err != nil {
		return vm, err
	}
	// Log SSH instructions before provisioning completes, so a hung VM can be debugged.
	logSSHInstructions(ctx, s, resourceGroupName)

	resp, provisionErr := operation.PollUntilDone(ctx, config.PollUntilDoneOptions())
	if provisionErr == nil {
		vm.VM = &resp.VirtualMachine
		logRCV1PAwareTags(ctx, s, vm.VM)
		provisionErr = createVMExtensions(ctx, s, resourceGroupName, extensions)
	}
	if provisionErr != nil {
		logging.Logf(ctx, "VM %s provisioning failed: %v", s.Runtime.VMName, provisionErr)
		// Connect to a running guest anyway, so log collection can explain the failure.
		if !vmRunningAfterFailure(ctx, s, vm) {
			return vm, provisionErr
		}
	}

	vm.PrivateIP, err = getVMPrivateIP(ctx, vm.VM)
	if err != nil {
		return vm, errors.Join(provisionErr, fmt.Errorf("failed to get VM private IP address: %w", err))
	}
	if !s.Config.SkipSSHConnectivityValidation {
		vm.SSHClient, err = dialSSH(ctx, s.Runtime.Cluster.Bastion, vm.PrivateIP, config.VMSSHPrivateKey)
		if err != nil {
			return vm, errors.Join(provisionErr, fmt.Errorf("failed to start bastion tunnel: %w", err))
		}
	}
	return vm, provisionErr
}

func logSSHInstructions(ctx context.Context, s *Scenario, resourceGroupName string) {
	if config.Config.KeepVM {
		logging.Logf(ctx, "VM will be preserved after the test finishes, PLEASE MANUALLY DELETE THE VM. Set KEEP_VM=false to delete it automatically after the test finishes\n")
	} else {
		logging.Logf(ctx, "VM will be automatically deleted after the test finishes, to preserve it for debugging purposes set KEEP_VM=true or pause the test with a breakpoint before the test finishes or failed\n")
	}
	vmID := fmt.Sprintf("/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Compute/virtualMachines/%s", config.Config.SubscriptionID, resourceGroupName, s.Runtime.VMName)
	logging.Log(ctx, "SSH Instructions: (may take a few minutes for the VM to be ready for SSH)\n========================\n"+
		fmt.Sprintf(`az network bastion ssh --target-resource-id "%s" --name "%s" --resource-group %s --auth-type ssh-key --username azureuser --ssh-key %s`, vmID, SharedBastionName, config.ResourceGroupName(*s.Runtime.Cluster.Model.Location), config.VMSSHPrivateKeyFileName)+"\n")
}

// createVMExtensions creates the extensions one at a time in order, because a VM PUT does not
// accept extensions and Azure rejects concurrent extension operations on one VM.
func createVMExtensions(ctx context.Context, s *Scenario, resourceGroupName string, extensions []*armcompute.VirtualMachineExtension) error {
	for _, extension := range extensions {
		operation, err := config.Azure.VMExtensions.BeginCreateOrUpdate(ctx, resourceGroupName, s.Runtime.VMName, *extension.Name, *extension, nil)
		if err == nil {
			_, err = operation.PollUntilDone(ctx, config.PollUntilDoneOptions())
		}
		if err != nil {
			return fmt.Errorf("create VM extension %q: %w", *extension.Name, err)
		}
	}
	return nil
}

func vmRunningAfterFailure(ctx context.Context, s *Scenario, vm *ScenarioVM) bool {
	current, err := getVMWithInstanceView(ctx, s)
	if err != nil {
		logging.Logf(ctx, "Skipping SSH diagnostics after provisioning failure: cannot read VM instance view: %v", err)
		return false
	}
	vm.VM = &current
	if current.Properties != nil && current.Properties.InstanceView != nil {
		for _, status := range current.Properties.InstanceView.Statuses {
			if status != nil && status.Code != nil && *status.Code == "PowerState/running" {
				return true
			}
		}
	}
	logging.Log(ctx, "Skipping SSH diagnostics after provisioning failure: VM is not confirmed running")
	return false
}

// rcv1pTagKey is the VM tag that opts a resource into hardened root-cert bootstrap.
const rcv1pTagKey = "platformsettings.host_environment.service.platform_optedin_for_rootcerts"

// logRCV1PAwareTags logs the VM tags, annotating the RCV1P opt-in tag with provenance
// (set by us vs. platform-injected).
func logRCV1PAwareTags(ctx context.Context, s *Scenario, vm *armcompute.VirtualMachine) {
	name, id := stringValue(vm.Name), stringValue(vm.ID)
	if vm.Tags == nil {
		logging.Logf(ctx, "VM %s (id: %s) has no tags after creation", name, id)
		return
	}
	logging.Logf(ctx, "VM %s (id: %s) tags after creation (%d):", name, id, len(vm.Tags))
	for k, v := range vm.Tags {
		val := "<nil>"
		if v != nil {
			val = *v
		}
		if k == rcv1pTagKey {
			// In the single-subscription model, if the scenario tags RCV1PCertMode we set the opt-in tag ourselves.
			if s.Tags.RCV1PCertMode {
				logging.Logf(ctx, "  tag: %s = %s [RCV1P opt-in tag — set by us]", k, val)
			} else {
				logging.Logf(ctx, "  tag: %s = %s [RCV1P opt-in tag — platform-injected]", k, val)
			}
		} else {
			logging.Logf(ctx, "  tag: %s = %s", k, val)
		}
	}
	if _, hasTag := vm.Tags[rcv1pTagKey]; !hasTag && s.Tags.RCV1PCertMode {
		logging.Logf(ctx, "  [RCV1P opt-in tag %q NOT present on VM — this is expected for negative tests]", rcv1pTagKey)
	}
}

// getVMPrivateIP returns the private IP of the primary IP configuration on the VM's primary NIC.
func getVMPrivateIP(ctx context.Context, vm *armcompute.VirtualMachine) (string, error) {
	if vm == nil || vm.Properties == nil || vm.Properties.NetworkProfile == nil {
		return "", fmt.Errorf("VM has no network profile")
	}
	var nicID string
	for _, nic := range vm.Properties.NetworkProfile.NetworkInterfaces {
		if nic == nil || nic.ID == nil {
			continue
		}
		if nicID == "" || (nic.Properties != nil && nic.Properties.Primary != nil && *nic.Properties.Primary) {
			nicID = *nic.ID
		}
	}
	if nicID == "" {
		return "", fmt.Errorf("no network interfaces found for VM")
	}
	resourceID, err := arm.ParseResourceID(nicID)
	if err != nil {
		return "", fmt.Errorf("parse network interface ID %q: %w", nicID, err)
	}
	nic, err := config.Azure.NetworkInterfaces.Get(ctx, resourceID.ResourceGroupName, resourceID.Name, nil)
	if err != nil {
		return "", fmt.Errorf("failed to get network interface: %w", err)
	}
	if nic.Properties != nil {
		for _, ipConfig := range nic.Properties.IPConfigurations {
			if ipConfig != nil && ipConfig.Properties != nil && ipConfig.Properties.Primary != nil && *ipConfig.Properties.Primary &&
				ipConfig.Properties.PrivateIPAddress != nil {
				return *ipConfig.Properties.PrivateIPAddress, nil
			}
		}
	}
	return "", fmt.Errorf("network interface %q has no primary private IP address", nicID)
}

// isAllocationFailure reports Azure's async no-capacity signal: an HTTP-200 operation result
// with error code AllocationFailed.
func isAllocationFailure(err error) bool {
	var respErr *azcore.ResponseError
	return errors.As(err, &respErr) && respErr.StatusCode == 200 && respErr.ErrorCode == "AllocationFailed"
}

// shouldSurfaceCapacityError reports whether an opted-in scenario should surface AllocationFailed
// immediately (no retry) so it can be classified as a skip rather than masked by a later SSH timeout.
func shouldSurfaceCapacityError(s *Scenario, err error) bool {
	return s.Config.SkipOnCapacityError && config.Config.SkipTestsWithSKUCapacityIssue && isAllocationFailure(err)
}

// skipIfSKUNotAvailableErr classifies capacity/availability errors into a skip when
// SKIP_TESTS_WITH_SKU_CAPACITY_ISSUE is set (the PR gate). scenarioSkipsOnCapacity additionally
// opts the scenario into skipping on AllocationFailed, scoped per scenario so mainstream SKUs
// still fail on a genuine capacity regression.
func skipIfSKUNotAvailableErr(err error, scenarioSkipsOnCapacity bool) error {
	if !config.Config.SkipTestsWithSKUCapacityIssue {
		return nil
	}
	// AllocationFailed is an HTTP-200 async result, not a 409, so it needs its own branch.
	if scenarioSkipsOnCapacity && isAllocationFailure(err) {
		return &skipError{message: fmt.Sprintf("scenario SKU has insufficient capacity in region: %v", err)}
	}
	var respErr *azcore.ResponseError
	if !errors.As(err, &respErr) || respErr.StatusCode != 409 {
		return nil
	}
	if respErr.ErrorCode == "SkuNotAvailable" {
		return &skipError{message: fmt.Sprintf("scenario SKU is not available: %v", err)}
	}
	if respErr.ErrorCode == "OperationNotAllowed" &&
		strings.Contains(respErr.Error(), "exceeding approved") &&
		strings.Contains(respErr.Error(), "quota") {
		return &skipError{message: fmt.Sprintf("scenario SKU quota is exceeded: %v", err)}
	}
	return nil
}

func extractLogsFromVM(ctx context.Context, s *Scenario, vm *ScenarioVM) {
	ctx, cancel := context.WithTimeout(ctx, vmLogCollectionTimeout)
	defer cancel()
	if s.IsWindows() {
		extractLogsFromVMWindows(ctx, s)
		return
	}
	// When provisioning fails before an SSH connection is established (e.g. the VM create
	// or allocation itself failed), there is no SSH client to collect in-VM logs with.
	// Skip SSH-based extraction in that case to avoid a burst of noisy "ssh client is nil"
	// errors that would otherwise obscure the real provisioning failure. Boot diagnostics are
	// still collected best-effort below, and VM deletion is handled by the caller.
	if vm == nil || vm.SSHClient == nil {
		if s.Config.SkipSSHConnectivityValidation {
			logging.Logf(ctx, "skipping SSH log extraction for VM %q: scenario skips SSH connectivity", s.Runtime.VMName)
		} else {
			logging.Logf(ctx, "skipping SSH log extraction for VM %q: no SSH connection; SSH logs unavailable", s.Runtime.VMName)
		}
	} else if err := extractLogsFromVMLinux(ctx, s, vm); err != nil {
		logging.Logf(ctx, "failed to extract logs from VM: %s", err)
	} else {
		logging.Logf(ctx, "extracted VM logs to %s", artifactDir(s.artifactName))
	}
	if err := extractBootDiagnostics(ctx, s); err != nil {
		logging.Logf(ctx, "failed to extract boot diagnostics from VM: %s", err)
	}
}

func extractBootDiagnostics(ctx context.Context, s *Scenario) error {
	bootDiagResp, err := config.Azure.VMs.RetrieveBootDiagnosticsData(ctx, *s.Runtime.Cluster.Model.Properties.NodeResourceGroup, s.Runtime.VMName, nil)
	if err != nil {
		return fmt.Errorf("failed to get boot diagnostics for VM %s: %w", s.Runtime.VMName, err)
	}
	if bootDiagResp.SerialConsoleLogBlobURI == nil || *bootDiagResp.SerialConsoleLogBlobURI == "" {
		return nil
	}

	httpClient := config.NewHttpClient()
	defer httpClient.CloseIdleConnections()
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("collect serial console log for VM %s: %w", s.Runtime.VMName, err)
		}
		contents, err := downloadSerialConsoleLog(ctx, httpClient, *bootDiagResp.SerialConsoleLogBlobURI)
		if err != nil {
			lastErr = err
			logging.Logf(ctx, "failed to download serial console log for VM %s: %v", s.Runtime.VMName, err)
			continue
		}
		if err := writeToFile(s.artifactName, "serial-console-vm.log", string(contents)); err != nil {
			lastErr = err
			logging.Logf(ctx, "failed to write serial console log for VM %s: %v", s.Runtime.VMName, err)
			continue
		}
		return nil
	}
	return fmt.Errorf("failed to collect serial console log for VM %s after 3 attempts: %w", s.Runtime.VMName, lastErr)
}

func downloadSerialConsoleLog(ctx context.Context, client *http.Client, blobURI string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, blobURI, nil)
	if err != nil {
		return nil, fmt.Errorf("create serial console log request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download serial console log: HTTP %s", resp.Status)
	}
	return io.ReadAll(resp.Body)
}

const cloudInitAnalyzeCommand = "printf '%s\\n' '=== cloud-init analyze show ==='; sudo cloud-init analyze show; " +
	"printf '\\n%s\\n' '=== cloud-init analyze dump ==='; sudo cloud-init analyze dump; " +
	"printf '\\n%s\\n' '=== cloud-init analyze blame ==='; sudo cloud-init analyze blame; " +
	"printf '\\n%s\\n' '=== cloud-init analyze boot ==='; sudo cloud-init analyze boot"

func extractLogsFromVMLinux(ctx context.Context, s *Scenario, vm *ScenarioVM) error {
	syslogHandle := "syslog"
	if s.VHD.OS == config.OSMariner || s.VHD.OS == config.OSAzureLinux {
		syslogHandle = "messages"
	}

	commandList := map[string]string{
		"cluster-provision.log":            "sudo cat /var/log/azure/cluster-provision.log",
		"kubelet.log":                      "sudo journalctl -u kubelet",
		"aks-log-collector.log":            "sudo journalctl -u aks-log-collector",
		"containerd.log":                   "sudo journalctl -u containerd",
		"cluster-provision-cse-output.log": "sudo cat /var/log/azure/cluster-provision-cse-output.log",
		"sysctl-out.log":                   "sudo sysctl -a",
		"waagent.log":                      "sudo cat /var/log/waagent.log",
		"aks-node-controller.log":          "sudo cat /var/log/azure/aks-node-controller.log",
		"aks-node-controller.output":       "sudo cat /var/log/azure/aks-node-controller.output",
		"aks-node-controller-config.json":  "sudo cat /opt/azure/containers/aks-node-controller-config.json", // Only available in Scriptless.
		"aks-early-boothook.log":           "sudo cat /var/log/azure/aks-early-boothook.log",
		"syslog":                           "sudo cat /var/log/" + syslogHandle,
		"journalctl":                       "sudo journalctl --boot=0 --no-pager",
		"azure.json":                       "sudo cat /etc/kubernetes/azure.json",
		"provision.json":                   "sudo cat /var/log/azure/aks/provision.json",
		"cloud-init.log":                   "sudo cat /var/log/cloud-init.log",
		"cloud-init-output.log":            "sudo cat /var/log/cloud-init-output.log",
		"cloud-init-analyze.log":           cloudInitAnalyzeCommand,
		"systemd-analyze.log":              "sudo systemd-analyze critical-chain cloud-init-local.service",
		"systemd-analyze-blame.log":        "sudo systemd-analyze blame",
	}
	if s.SecureTLSBootstrappingEnabled() {
		commandList["secure-tls-bootstrap.log"] = "sudo cat /var/log/azure/aks/secure-tls-bootstrap.log"
	}

	isAzureCNI, err := s.Runtime.Cluster.IsAzureCNI()
	if err == nil && isAzureCNI {
		commandList["azure-vnet.log"] = "sudo cat /var/log/azure-vnet.log"
		commandList["azure-vnet-ipam.log"] = "sudo cat /var/log/azure-vnet-ipam.log"
	}

	return collectCommandLogs(ctx, s.artifactName, commandList, func(ctx context.Context, command string) (*podExecResult, error) {
		return execScriptOnVm(ctx, s, vm, command)
	})
}

const uploadLogsPowershellScript = `
param(
    [string]$arg1,
    [string]$arg2,
    [string]$arg3
)

Invoke-WebRequest -UseBasicParsing https://aka.ms/downloadazcopy-v10-windows -OutFile azcopy.zip
Expand-Archive azcopy.zip
cd .\azcopy\*
$azCopyPath = (Resolve-Path .\azcopy.exe).Path
$env:AZCOPY_AUTO_LOGIN_TYPE="MSI"
$env:AZCOPY_MSI_RESOURCE_STRING=$arg3
$script:uploadFailures = @()
C:\k\debug\collect-windows-logs.ps1
$collectedLogs = (Get-ChildItem . -Filter "*_logs.zip" -File |
    Sort-Object LastWriteTime -Descending |
    Select-Object -First 1).FullName

# Collect network configuration information
ipconfig /all > network_config.txt
Get-NetIPConfiguration -Detailed >> network_config.txt
Get-NetAdapter | Format-Table -AutoSize >> network_config.txt
Get-DnsClientServerAddress >> network_config.txt
Get-NetRoute >> network_config.txt
Get-NetNat >> network_config.txt
Get-NetIPAddress >> network_config.txt
Get-NetNeighbor >> network_config.txt
Get-NetConnectionProfile >> network_config.txt
hnsdiag list networks >> network_config.txt
hnsdiag list endpoints >> network_config.txt

function Upload-Log {
    param(
        [string]$source,
        [string]$destination
    )

    if (-not (Test-Path -LiteralPath $source)) {
        Write-Warning "skipping missing log file: $source"
        return
    }

    & $azCopyPath copy $source $destination
    if ($LASTEXITCODE -ne 0) {
        $script:uploadFailures += "azcopy exited with code $LASTEXITCODE while uploading $source"
    }
}

Upload-Log "C:\azuredata\CustomDataSetupScript.log" "$arg1/cse.log"
Upload-Log "C:\AzureData\provision.complete" "$arg1/provision.complete"
Upload-Log "C:\k\kubelet.err.log" "$arg1/kubelet.err.log"
Upload-Log "C:\k\containerd.err.log" "$arg1/containerd.err.log"
Upload-Log "network_config.txt" "$arg1/network_config.txt"
if ($collectedLogs) {
    Upload-Log $collectedLogs "$arg1/collected-node-logs.zip"
}

if ($script:uploadFailures.Count -gt 0) {
    throw "failed to upload Windows diagnostics: $($script:uploadFailures -join '; ')"
}
`

// extractLogsFromVMWindows runs a script on windows VM to collect logs and upload them to a blob storage
// it then lists the blobs in the container and prints the content of each blob
func extractLogsFromVMWindows(ctx context.Context, s *Scenario) {
	if !s.failed {
		return
	}

	blobPrefix := s.Runtime.VMName
	blobUrl := config.Config.BlobStorageAccountURL() + "/" + config.Config.BlobContainer + "/" + blobPrefix

	client := config.Azure.VMRunCommands

	logging.Logf(ctx, "uploading windows logs to blob storage at %s, may take a few minutes", blobUrl)

	azurePortalURL := fmt.Sprintf(
		"https://portal.azure.com/?feature.customportal=false#@microsoft.onmicrosoft.com/resource/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Storage/storageAccounts/%s/containersList",
		config.Config.SubscriptionID,
		config.ResourceGroupName(s.Location),
		config.Config.BlobStorageAccount(),
	)

	logging.Logf(ctx, "##vso[task.logissue type=warning;]Storage account %s (%s) in Azure portal: %s", config.Config.BlobStorageAccount(), blobPrefix, azurePortalURL)

	runCommandTimeout := int32((20 * time.Minute).Seconds())

	pollerResp, err := client.BeginCreateOrUpdate(
		ctx,
		*s.Runtime.Cluster.Model.Properties.NodeResourceGroup,
		s.Runtime.VMName,
		"RunPowerShellScript",
		armcompute.VirtualMachineRunCommand{
			Location: to.Ptr(s.Location),
			Properties: &armcompute.VirtualMachineRunCommandProperties{
				TimeoutInSeconds: to.Ptr(runCommandTimeout), // 20 minutes should be enough
				Source: &armcompute.VirtualMachineRunCommandScriptSource{
					//CommandID: to.Ptr("RunPowerShellScript"),
					Script: to.Ptr(uploadLogsPowershellScript),
				},
				Parameters: []*armcompute.RunCommandInputParameter{
					{
						Name:  to.Ptr("arg1"),
						Value: to.Ptr(blobUrl),
					},
					{
						Name:  to.Ptr("arg2"),
						Value: to.Ptr(s.Runtime.VMName),
					},
					{
						Name:  to.Ptr("arg3"),
						Value: to.Ptr(config.Config.VMIdentityResourceID(s.Location)),
					},
				},
			},
		},
		nil,
	)
	if err != nil {
		logging.Logf(ctx, "failed to initiate run command on VM %s: %s", s.Runtime.VMName, err)
		return
	}

	// Poll the result until the operation is completed
	runCommandResp, err := pollerResp.PollUntilDone(ctx, config.PollUntilDoneOptions())
	if err != nil {
		logging.Logf(ctx, "failed to poll run command on VM %s: %s", s.Runtime.VMName, err)
	} else {
		respJSON, _ := json.MarshalIndent(runCommandResp, "", "  ")
		logging.Logf(ctx, "run command executed successfully:\n%s", respJSON)
	}

	logging.Logf(ctx, "downloading any logs uploaded to %s", blobUrl)
	downloadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()

	downloadBlob := func(blobSuffix string) {
		fileName := filepath.Join(artifactDir(s.artifactName), blobSuffix)
		err := os.MkdirAll(artifactDir(s.artifactName), 0755)
		if err != nil {
			logging.Logf(ctx, "failed to create directory %q: %s", artifactDir(s.artifactName), err)
			return
		}
		file, err := os.Create(fileName)
		if err != nil {
			logging.Logf(ctx, "failed to create file %q: %s", fileName, err)
			return
		}
		// NOTE, read after write is possible, list blobs is eventually consistent and may fail
		_, err = config.Azure.Blob.DownloadFile(downloadCtx, config.Config.BlobContainer, blobPrefix+"/"+blobSuffix, file, nil)
		if err != nil {
			logging.Logf(ctx, "failed to download collected logs: %s", err)
			err = os.Remove(file.Name())
			if err != nil {
				logging.Logf(ctx, "failed to remove file: %s", err)
			}
			return
		}
	}
	downloadBlob("cse.log")
	downloadBlob("provision.complete")
	downloadBlob("kubelet.err.log")
	downloadBlob("containerd.err.log")
	downloadBlob("network_config.txt")
	downloadBlob("collected-node-logs.zip")
	logging.Logf(ctx, "logs collected to %s", artifactDir(s.artifactName))
}

// Adds additional IP configs to the passed in VM model based on the chosen cluster's setting of "maxPodsPerNode",
// as we need be able to allow AKS to allocate an additional IP config for each pod running on the given node.
// Additional info: https://learn.microsoft.com/en-us/azure/aks/configure-azure-cni
func addPodIPConfigsForAzureCNI(vm *armcompute.VirtualMachine, vmName string, cluster *Cluster) error {
	maxPodsPerNode, err := cluster.MaxPodsPerNode()
	if err != nil {
		return fmt.Errorf("failed to read agentpool MaxPods value from chosen cluster model: %w", err)
	}

	nicConfig, err := getVMNICConfig(vm)
	if err != nil {
		return fmt.Errorf("unable to get vm nic: %w", err)
	}
	for i := 1; i <= maxPodsPerNode; i++ {
		nicConfig.Properties.IPConfigurations = append(nicConfig.Properties.IPConfigurations, &armcompute.VirtualMachineNetworkInterfaceIPConfiguration{
			Name: to.Ptr(fmt.Sprintf("%s%d", vmName, i)),
			Properties: &armcompute.VirtualMachineNetworkInterfaceIPConfigurationProperties{
				Subnet: &armcompute.SubResource{
					ID: to.Ptr(cluster.SubnetID),
				},
			},
		})
	}
	return nil
}

// addSecondaryNIC appends a secondary (non-primary) NIC to the VM model,
// using the same subnet as the primary NIC. This triggers configureSecondaryNICs
// during node provisioning.
func addSecondaryNIC(vm *armcompute.VirtualMachine) {
	addSecondaryNICWithIPConfigs(vm, "addSecondaryNIC", func(subnetID *string) []*armcompute.VirtualMachineNetworkInterfaceIPConfiguration {
		return []*armcompute.VirtualMachineNetworkInterfaceIPConfiguration{
			{
				Name: to.Ptr("secondary-nic-ipconfig"),
				Properties: &armcompute.VirtualMachineNetworkInterfaceIPConfigurationProperties{
					Primary:                 to.Ptr(true),
					PrivateIPAddressVersion: to.Ptr(armcompute.IPVersionsIPv4),
					Subnet:                  &armcompute.SubResource{ID: subnetID},
				},
			},
		}
	})
}

// enableAcceleratedNetworking explicitly enables Accelerated Networking on the
// primary NIC of the VM. This ensures MANA (Microsoft Azure Network Adapter)
// is active on the VM, which is required for V5+ VM series.
func enableAcceleratedNetworking(vm *armcompute.VirtualMachine) {
	primaryNIC, err := getVMNICConfig(vm)
	if err != nil {
		panic(fmt.Sprintf("enableAcceleratedNetworking: unable to get primary NIC config: %v", err))
	}
	if primaryNIC.Properties == nil {
		primaryNIC.Properties = &armcompute.VirtualMachineNetworkInterfaceConfigurationProperties{}
	}
	primaryNIC.Properties.EnableAcceleratedNetworking = to.Ptr(true)
}

// addDualStackSecondaryNIC appends a secondary (non-primary) NIC with both IPv4 and IPv6
// IP configurations to the VM model, using the same subnet as the primary NIC.
func addDualStackSecondaryNIC(vm *armcompute.VirtualMachine) {
	addSecondaryNICWithIPConfigs(vm, "addDualStackSecondaryNIC", func(subnetID *string) []*armcompute.VirtualMachineNetworkInterfaceIPConfiguration {
		return []*armcompute.VirtualMachineNetworkInterfaceIPConfiguration{
			{
				Name: to.Ptr("secondary-nic-ipconfig-v4"),
				Properties: &armcompute.VirtualMachineNetworkInterfaceIPConfigurationProperties{
					Primary:                 to.Ptr(true),
					PrivateIPAddressVersion: to.Ptr(armcompute.IPVersionsIPv4),
					Subnet:                  &armcompute.SubResource{ID: subnetID},
				},
			},
			{
				Name: to.Ptr("secondary-nic-ipconfig-v6"),
				Properties: &armcompute.VirtualMachineNetworkInterfaceIPConfigurationProperties{
					Primary:                 to.Ptr(false),
					PrivateIPAddressVersion: to.Ptr(armcompute.IPVersionsIPv6),
					Subnet:                  &armcompute.SubResource{ID: subnetID},
				},
			},
		}
	})
}

func addSecondaryNICWithIPConfigs(vm *armcompute.VirtualMachine, caller string, ipConfigs func(subnetID *string) []*armcompute.VirtualMachineNetworkInterfaceIPConfiguration) {
	primaryNIC, err := getVMNICConfig(vm)
	if err != nil {
		panic(fmt.Sprintf("%s: unable to get primary NIC config: %v", caller, err))
	}
	if len(primaryNIC.Properties.IPConfigurations) == 0 {
		panic(fmt.Sprintf("%s: primary NIC has no IP configurations", caller))
	}
	subnetID := primaryNIC.Properties.IPConfigurations[0].Properties.Subnet.ID
	if subnetID == nil || *subnetID == "" {
		panic(fmt.Sprintf("%s: primary NIC subnet ID is nil or empty", caller))
	}
	vm.Properties.NetworkProfile.NetworkInterfaceConfigurations = append(
		vm.Properties.NetworkProfile.NetworkInterfaceConfigurations,
		&armcompute.VirtualMachineNetworkInterfaceConfiguration{
			// VM NICs are resource-group-level resources, so the name must be unique per VM.
			Name: to.Ptr(*primaryNIC.Name + "-secondary"),
			Properties: &armcompute.VirtualMachineNetworkInterfaceConfigurationProperties{
				Primary:          to.Ptr(false),
				DeleteOption:     to.Ptr(armcompute.DeleteOptionsDelete),
				IPConfigurations: ipConfigs(subnetID),
			},
		},
	)
}

func generateVMNameLinux(artifactName string) string {
	name := fmt.Sprintf("%s-%s-%s", time.Now().Format(time.DateOnly), randomLowercaseString(4), artifactName)
	name = strings.ReplaceAll(name, "_", "")
	name = strings.ReplaceAll(name, "/", "")
	name = strings.ReplaceAll(name, "Test", "")
	name = strings.ToLower(name)
	if len(name) > 57 { // keeps NIC and IP configuration names derived from the VM name valid
		name = name[:57]
	}
	return strings.TrimRight(name, "-.")
}

func generateVMNameWindows() string {
	// Windows computer names are limited to 15 characters.
	return fmt.Sprintf("win%s", randomLowercaseString(4))
}

func generateVMName(s *Scenario) string {
	if s.IsWindows() {
		return generateVMNameWindows()
	}
	return generateVMNameLinux(s.artifactName)
}

func injectWriteFilesEntriesToCustomData(customData string, entries []CustomDataWriteFile) (string, error) {
	if len(entries) == 0 {
		return customData, nil
	}

	decoded, err := base64.StdEncoding.DecodeString(customData)
	if err != nil {
		return "", fmt.Errorf("failed to decode customData: %w", err)
	}

	if strings.HasPrefix(string(decoded), "#cloud-config-archive\n") {
		rendered, err := mutateScriptlessCustomData(decoded, func(script string) (string, error) {
			entryBlock, err := renderBoothookWriteFilesEntries(entries)
			if err != nil {
				return "", err
			}
			// Write fixtures before any provisioning processes are launched.
			const launch = "nohup /bin/bash /opt/azure/containers/provision_preload.sh"
			if !strings.Contains(script, launch) {
				return "", fmt.Errorf("scriptless archive boothook missing provision preload command")
			}
			return strings.Replace(script, launch, entryBlock+launch, 1), nil
		})
		if err != nil {
			return "", err
		}
		return base64.StdEncoding.EncodeToString(rendered), nil
	}
	if strings.Contains(string(decoded), "#cloud-boothook") {
		return injectWriteFilesEntriesToBoothookCustomData(decoded, entries)
	}
	if strings.Contains(string(decoded), "write_files:") {
		return injectWriteFilesEntriesToPlainCloudConfig(decoded, entries)
	}

	reader, err := gzip.NewReader(bytes.NewReader(decoded))
	if err != nil {
		return "", fmt.Errorf("failed to create gzip reader: %w", err)
	}
	defer reader.Close()
	yamlBytes, err := io.ReadAll(reader)
	if err != nil {
		return "", fmt.Errorf("failed to read gzip data: %w", err)
	}

	yamlStr, err := injectWriteFilesEntriesToCloudConfigYAML(string(yamlBytes), entries)
	if err != nil {
		return "", err
	}

	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	_, err = gw.Write([]byte(yamlStr))
	if err != nil {
		return "", fmt.Errorf("failed to gzip customData: %w", err)
	}
	if err := gw.Close(); err != nil {
		return "", fmt.Errorf("failed to close gzip writer: %w", err)
	}

	encoded := base64.StdEncoding.EncodeToString(buf.Bytes())
	return encoded, nil
}

func injectWriteFilesEntriesToPlainCloudConfig(decoded []byte, entries []CustomDataWriteFile) (string, error) {
	yamlStr, err := injectWriteFilesEntriesToCloudConfigYAML(string(decoded), entries)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString([]byte(yamlStr)), nil
}

func injectWriteFilesEntriesToCloudConfigYAML(yamlStr string, entries []CustomDataWriteFile) (string, error) {
	const writeFilesMarker = "write_files:"
	idx := strings.Index(yamlStr, writeFilesMarker)
	if idx == -1 {
		return "", fmt.Errorf("cloud-init customData missing %q section", writeFilesMarker)
	}

	entryBlock, err := renderCloudConfigWriteFilesEntries(entries)
	if err != nil {
		return "", err
	}

	insertPos := idx + len(writeFilesMarker)
	return yamlStr[:insertPos] + entryBlock + yamlStr[insertPos:], nil
}

func renderCloudConfigWriteFilesEntries(entries []CustomDataWriteFile) (string, error) {
	var entryBuilder strings.Builder
	for _, entry := range entries {
		if entry.Path == "" {
			return "", fmt.Errorf("cloud-init write_files entry path cannot be empty")
		}

		permissions := entry.Permissions
		if permissions == "" {
			permissions = "0644"
		}

		owner := entry.Owner
		if owner == "" {
			owner = "root"
		}

		indentedContent := indentYAMLBlock(entry.Content, "    ")
		entryBuilder.WriteString(fmt.Sprintf("\n- path: %s\n  permissions: %q\n  owner: %s\n  content: |\n%s\n", entry.Path, permissions, owner, indentedContent))
	}
	return entryBuilder.String(), nil
}

func injectWriteFilesEntriesToBoothookCustomData(decoded []byte, entries []CustomDataWriteFile) (string, error) {
	boothookStr := string(decoded)

	entryBlock, err := renderBoothookWriteFilesEntries(entries)
	if err != nil {
		return "", err
	}

	// Install fixtures outside the conditional so both startup paths see them.
	insertPos := boothookInsertionPoint(boothookStr)
	if insertPos == -1 {
		return "", fmt.Errorf("cloud-boothook customData missing aks-node-controller service start")
	}
	insertPos = strings.LastIndex(boothookStr[:insertPos], "\n") + 1

	boothookStr = boothookStr[:insertPos] + entryBlock + boothookStr[insertPos:]
	return base64.StdEncoding.EncodeToString([]byte(boothookStr)), nil
}

func boothookInsertionPoint(boothookStr string) int {
	launcherPos := strings.Index(boothookStr, "/opt/azure/containers/aks-node-controller-launcher.sh")
	if launcherPos == -1 {
		launcherPos = strings.Index(boothookStr, "systemctl start --no-block aks-node-controller.service")
	}
	if launcherPos == -1 {
		return -1
	}
	lineStart := strings.LastIndex(boothookStr[:launcherPos], "\n")
	if lineStart == -1 {
		return 0
	}
	return lineStart + 1
}

func renderBoothookWriteFilesEntries(entries []CustomDataWriteFile) (string, error) {
	var entryBuilder strings.Builder
	entryBuilder.WriteString("\n")
	for _, entry := range entries {
		if entry.Path == "" {
			return "", fmt.Errorf("cloud-init write_files entry path cannot be empty")
		}

		permissions := entry.Permissions
		if permissions == "" {
			permissions = "0644"
		}

		owner := entry.Owner
		if owner == "" {
			owner = "root"
		}

		quotedPath := shellSingleQuote(entry.Path)
		entryBuilder.WriteString(fmt.Sprintf("mkdir -p \"$(dirname %s)\"\n", quotedPath))
		entryBuilder.WriteString(fmt.Sprintf("cat <<'EOF' | base64 -d > %s\n", quotedPath))
		entryBuilder.WriteString(base64.StdEncoding.EncodeToString([]byte(entry.Content)))
		entryBuilder.WriteString("\nEOF\n")
		entryBuilder.WriteString(fmt.Sprintf("chmod %s %s\n", shellSingleQuote(permissions), quotedPath))
		entryBuilder.WriteString(fmt.Sprintf("chown %s %s\n\n", shellSingleQuote(owner), quotedPath))
	}
	return entryBuilder.String(), nil
}

func shellSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func indentYAMLBlock(content, indent string) string {
	if content == "" {
		return indent
	}
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		lines[i] = indent + line
	}
	return strings.Join(lines, "\n")
}

func getBaseVMModel(s *Scenario, customData string) armcompute.VirtualMachine {
	model := armcompute.VirtualMachine{
		Location: to.Ptr(s.Location),
		Tags:     map[string]*string{},
		Properties: &armcompute.VirtualMachineProperties{
			HardwareProfile: &armcompute.HardwareProfile{
				VMSize: to.Ptr(armcompute.VirtualMachineSizeTypes(scenarioVMSize(s))),
			},
			DiagnosticsProfile: &armcompute.DiagnosticsProfile{
				BootDiagnostics: &armcompute.BootDiagnostics{
					Enabled: to.Ptr(true),
				},
			},
			OSProfile: &armcompute.OSProfile{
				ComputerName:  to.Ptr(s.Runtime.VMName),
				AdminUsername: to.Ptr("azureuser"),
				CustomData:    &customData,
				LinuxConfiguration: &armcompute.LinuxConfiguration{
					SSH: &armcompute.SSHConfiguration{
						PublicKeys: []*armcompute.SSHPublicKey{
							{
								KeyData: to.Ptr(string(config.VMSSHPublicKey)),
								Path:    to.Ptr("/home/azureuser/.ssh/authorized_keys"),
							},
						},
					},
				},
			},
			StorageProfile: &armcompute.StorageProfile{
				OSDisk: &armcompute.OSDisk{
					CreateOption: to.Ptr(armcompute.DiskCreateOptionTypesFromImage),
					DeleteOption: to.Ptr(armcompute.DiskDeleteOptionTypesDelete),
					DiskSizeGB:   to.Ptr(int32(50)),
					OSType:       to.Ptr(armcompute.OperatingSystemTypesLinux),
					Caching:      to.Ptr(armcompute.CachingTypesReadOnly),
					DiffDiskSettings: &armcompute.DiffDiskSettings{
						Option:    to.Ptr(armcompute.DiffDiskOptionsLocal),
						Placement: to.Ptr(armcompute.DiffDiskPlacementResourceDisk),
					},
				},
			},
			NetworkProfile: &armcompute.NetworkProfile{
				// Required for NICs that the VM creates from NetworkInterfaceConfigurations.
				NetworkAPIVersion: to.Ptr(armcompute.NetworkAPIVersionTwoThousandTwenty1101),
				NetworkInterfaceConfigurations: []*armcompute.VirtualMachineNetworkInterfaceConfiguration{
					{
						Name: to.Ptr(s.Runtime.VMName),
						Properties: &armcompute.VirtualMachineNetworkInterfaceConfigurationProperties{
							Primary:            to.Ptr(true),
							DeleteOption:       to.Ptr(armcompute.DeleteOptionsDelete),
							EnableIPForwarding: to.Ptr(true),
							IPConfigurations: []*armcompute.VirtualMachineNetworkInterfaceIPConfiguration{
								{
									Name: to.Ptr(fmt.Sprintf("%s0", s.Runtime.VMName)),
									Properties: &armcompute.VirtualMachineNetworkInterfaceIPConfigurationProperties{
										Primary:                 to.Ptr(true),
										PrivateIPAddressVersion: to.Ptr(armcompute.IPVersionsIPv4),
										LoadBalancerBackendAddressPools: []*armcompute.SubResource{
											{
												ID: to.Ptr(
													fmt.Sprintf(
														loadBalancerBackendAddressPoolIDTemplate,
														config.Config.SubscriptionID,
														*s.Runtime.Cluster.Model.Properties.NodeResourceGroup,
													),
												),
											},
										},
										Subnet: &armcompute.SubResource{
											ID: to.Ptr(s.Runtime.Cluster.SubnetID),
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}

	if s.IsWindows() {
		model.Properties.StorageProfile.OSDisk.OSType = to.Ptr(armcompute.OperatingSystemTypesWindows)
		model.Properties.OSProfile.LinuxConfiguration = nil
		model.Properties.OSProfile.AdminPassword = to.Ptr(generateWindowsPassword())
	}
	return model
}

func cseExtension(s *Scenario, cseCmd string) *armcompute.VirtualMachineExtension {
	publisher, extensionType, version := "Microsoft.Azure.Extensions", "CustomScript", "2.1"
	if s.IsWindows() {
		publisher, extensionType, version = "Microsoft.Compute", "CustomScriptExtension", "1.10"
	}
	return &armcompute.VirtualMachineExtension{
		Name:     to.Ptr(cseExtensionName),
		Location: to.Ptr(s.Location),
		Properties: &armcompute.VirtualMachineExtensionProperties{
			Publisher:               to.Ptr(publisher),
			Type:                    to.Ptr(extensionType),
			TypeHandlerVersion:      to.Ptr(version),
			AutoUpgradeMinorVersion: to.Ptr(true),
			Settings:                map[string]interface{}{},
			ProtectedSettings: map[string]interface{}{
				"commandToExecute": cseCmd,
			},
		},
	}
}

func setVMSize(vm *armcompute.VirtualMachine, size string) {
	if vm.Properties == nil {
		vm.Properties = &armcompute.VirtualMachineProperties{}
	}
	vm.Properties.HardwareProfile = &armcompute.HardwareProfile{VMSize: to.Ptr(armcompute.VirtualMachineSizeTypes(size))}
}

func scenarioVMSize(s *Scenario) string {
	if s.Runtime != nil && s.Runtime.VMSize != "" {
		return s.Runtime.VMSize
	}
	return config.Config.VMSKU()
}

func generateWindowsPassword() string {
	if config.Config.WindowsAdminPassword != "" {
		return config.Config.WindowsAdminPassword
	}
	return randomStringWithDigitsAndSymbols(16)
}

func randomStringWithDigitsAndSymbols(length int) string {
	const charset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	const digits = "0123456789"
	const symbols = "!@#$%^&*()-_+="
	b := make([]byte, length)

	for i := range b {
		if i < (length - 2) { // Ensure at least 2 characters are symbols
			b[i] = charset[randomInt(len(charset))]
		} else if i == (length - 2) {
			b[i] = digits[randomInt(len(digits))]
		} else {
			b[i] = symbols[randomInt(len(symbols))]
		}
	}
	return string(b)
}

func randomInt(bound int) int {
	n, err := crand.Int(crand.Reader, big.NewInt(int64(bound)))
	if err != nil {
		panic(err) // Intentionally panic for simplicity; handle errors as needed
	}
	return int(n.Int64())
}

func getVMNICConfig(vm *armcompute.VirtualMachine) (*armcompute.VirtualMachineNetworkInterfaceConfiguration, error) {
	if vm != nil && vm.Properties != nil && vm.Properties.NetworkProfile != nil {
		networkProfile := vm.Properties.NetworkProfile
		if len(networkProfile.NetworkInterfaceConfigurations) > 0 {
			return networkProfile.NetworkInterfaceConfigurations[0], nil
		}
	}
	return nil, fmt.Errorf("unable to extract vm nic info, vm model or vm model properties were nil/empty:\n%+v", vm)
}
