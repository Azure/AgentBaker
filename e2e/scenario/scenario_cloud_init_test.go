package scenario

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/Azure/agentbaker/aks-node-controller/helpers"
	aksnodeconfigv1 "github.com/Azure/agentbaker/aks-node-controller/pkg/gen/aksnodeconfig/v1"
	"github.com/Azure/agentbaker/aks-node-controller/pkg/nodeconfigutils"
	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/agentbaker/pkg/agent"
	"github.com/Azure/agentbaker/pkg/agent/datamodel"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v8"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestCloudInitializationScenariosSelectActualExecutionMode(t *testing.T) {
	for _, mode := range []struct {
		name          string
		native, optIn bool
	}{
		{"native opt-in", true, true},
		{"native opt-out", true, false},
		{"NBC precedence with config present", false, true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			s := newCloudInitializationScenario("test", config.VHDUbuntu2204Gen2Containerd, mode.native, mode.optIn)
			require.True(t, s.Tags.NativeCloudInit)
			require.True(t, s.Tags.RCV1PCertMode)
			require.True(t, s.CloudInitializationFixture)
			require.False(t, s.SkipDefaultValidation, "Node Ready and pod checks must remain enabled")
			require.Empty(t, s.CustomDataWriteFiles, "write_files would disable native provisioning")
			nbc := &datamodel.NodeBootstrappingConfiguration{
				ContainerService: &datamodel.ContainerService{Properties: &datamodel.Properties{}},
			}
			s.BootstrapConfigMutator(nil, nbc)
			require.Equal(t, mode.native, nbc.EnableScriptlessAKSNodeConfig)
			require.Equal(t, !mode.native, nbc.EnableScriptlessNBCCSECmd)
			require.False(t, nbc.EnableScriptlessCSECmd)
			require.True(t, nbc.ContainerService.IsAKSCustomCloud())
			require.Equal(t, cloudInitRepositoryEndpoint, nbc.ContainerService.Properties.CustomCloudEnv.RepoDepotEndpoint)
			cfg := &aksnodeconfigv1.Configuration{}
			s.AKSNodeConfigMutator(nil, cfg)
			require.Equal(t, helpers.AksCustomCloudName, cfg.CustomCloudConfig.CustomCloudEnvName)
			require.Equal(t, cloudInitRepositoryEndpoint, cfg.CustomCloudConfig.RepoDepotEndpoint)
			var environment datamodel.CustomCloudEnv
			require.NoError(t, json.Unmarshal([]byte(cfg.CustomCloudConfig.CustomEnvJsonContent), &environment))
			require.Equal(t, datamodel.AzureStackCloud, environment.Name)
			require.Equal(t, "https://management.azure.com/", environment.ResourceManagerEndpoint)
			require.Equal(t, "mcr.microsoft.com", environment.McrURL)
			vmss := &armcompute.VirtualMachineScaleSet{Tags: map[string]*string{}}
			if mode.optIn {
				require.NotNil(t, s.VMConfigMutator)
				s.VMConfigMutator(vmss)
				require.Equal(t, "true", *vmss.Tags[rcv1pOptInTag])
			} else {
				require.Nil(t, s.VMConfigMutator, "opt-out must not accidentally set the ARM opt-in tag")
			}
		})
	}
}

func TestCloudInitializationFixtureRendersRealBootstrap(t *testing.T) {
	for _, native := range []bool{true, false} {
		t.Run(map[bool]string{true: "native", false: "NBC"}[native], func(t *testing.T) {
			s := newCloudInitializationScenario("test", config.VHDUbuntu2204Gen2Containerd, native, true)
			nbc, err := baseTemplateLinux("westus3", "1.35.0", "amd64")
			require.NoError(t, err)
			nbc.SubscriptionID = "00000000-0000-0000-0000-000000000000"
			nbc.ResourceGroupName = "cloud-integration-test"
			s.BootstrapConfigMutator(nil, nbc)
			cfg, err := createAKSNodeConfig(nodeConfigTestCluster("1.35.0"), s.VHD,
				func(cluster *Cluster, cfg *aksnodeconfigv1.Configuration) error {
					s.AKSNodeConfigMutator(cluster, cfg)
					return nil
				})
			require.NoError(t, err)
			s.AKSNodeConfigMutator(nil, cfg)
			cfg.ApiServerConfig.ApiServerName = "api.example.test"
			if native {
				require.NoError(t, nodeconfigutils.Validate(cfg))
			}
			data, err := nodeconfigutils.MarshalConfigurationV1(cfg)
			require.NoError(t, err)
			nbc.AKSNodeConfigJSON = string(data)
			baker, err := agent.NewAgentBaker()
			require.NoError(t, err)
			bootstrap, err := baker.GetNodeBootstrapping(context.Background(), nbc)
			require.NoError(t, err)
			original, err := base64.StdEncoding.DecodeString(bootstrap.CustomData)
			require.NoError(t, err)
			require.Contains(t, string(original), ">/opt/azure/containers/aks-node-controller-config.json")
			require.Contains(t, string(original), ">"+nodeconfigutils.EnabledFeaturesFilePath,
				"the native initialization feature must reach the node")
			require.Equal(t, !native, strings.Contains(string(original), ">/opt/azure/containers/aks-node-controller-nbc-cmd.sh"))
			customData, err := customDataWithCloudInitializationFixture(bootstrap.CustomData, cloudInitializationArtifacts{
				ANC: "https://example.test/anc", Proxy: "https://example.test/proxy",
				SHA256: strings.Repeat("a", 64),
			})
			require.NoError(t, err)
			decoded, err := base64.StdEncoding.DecodeString(customData)
			require.NoError(t, err)
			require.LessOrEqual(t, len(decoded), 64*1024, "fixture must fit the Azure CustomData limit")
			command := exec.Command("bash", "-n")
			command.Stdin = strings.NewReader(string(decoded))
			output, err := command.CombinedOutput()
			require.NoError(t, err, string(output))
		})
	}
}

func TestCloudInitializationStrictGateDoesNotSkipMissingPrerequisites(t *testing.T) {
	original := config.Config
	config.Config = config.DefaultConfiguration()
	t.Cleanup(func() { config.Config = original })
	config.Config.DisableScriptLessCompilation = true
	s := newCloudInitializationScenario("test", config.VHDUbuntu2204Gen2Containerd, true, true)
	require.Contains(t, s.SkipIf(context.Background()), "PR compilation")
	t.Setenv("REQUIRE_NATIVE_CLOUD_INTEGRATION", "true")
	require.Empty(t, s.SkipIf(context.Background()))
	require.ErrorContains(t, s.BootstrapConfigMutatorWithError(context.Background(), nil, nil), "PR compilation")
	config.Config.DisableScriptLessCompilation = false
	t.Setenv("RCV1P_TAGS_AUTO_INJECTED", "true")
	require.ErrorContains(t, cloudInitializationPrerequisites(context.Background(), false), "without auto-injected")
}

func TestCloudInitializationFixtureRequiresExactMarkerAndBinaryIdentity(t *testing.T) {
	artifacts := cloudInitializationArtifacts{
		ANC: "https://example.test/anc", Proxy: "https://example.test/proxy",
		SHA256: strings.Repeat("a", 64),
	}
	encode := func(value string) string { return base64.StdEncoding.EncodeToString([]byte(value)) }
	for _, data := range []string{"", "#hotfix-marker\n#hotfix-marker\n"} {
		_, err := customDataWithCloudInitializationFixture(encode(data), artifacts)
		require.ErrorContains(t, err, "exactly one hotfix marker")
	}
	bad := artifacts
	bad.SHA256 = "not-a-digest"
	_, err := customDataWithCloudInitializationFixture(encode(hotfixMarker), bad)
	require.ErrorContains(t, err, "SHA256")
	bad = artifacts
	bad.Proxy = "https://example.test/$(must-not-execute)"
	_, err = customDataWithCloudInitializationFixture(encode(hotfixMarker), bad)
	require.ErrorContains(t, err, "artifact URL")
	encoded, err := customDataWithCloudInitializationFixture(
		encode("#!/bin/bash\n"+hotfixMarker+"\necho real-provisioning-continues\n"), artifacts)
	require.NoError(t, err)
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	require.NoError(t, err)
	script := string(decoded)
	require.NotContains(t, script, hotfixMarker)
	require.NotContains(t, script, "@ANC_")
	require.Contains(t, script, "sha256sum --check -")
	require.Contains(t, script, "systemctl start anc-cloud-repository-fixture.service")
	require.Contains(t, script, "cloud initialization integration setup failed")
	require.Contains(t, script, "echo real-provisioning-continues")
	command := exec.Command("bash", "-n")
	command.Stdin = strings.NewReader(script)
	output, err := command.CombinedOutput()
	require.NoError(t, err, string(output))
}

func TestCloudInitializationBootstrapObservesActualScriptAndFailsFast(t *testing.T) {
	root, err := findRepoRoot()
	require.NoError(t, err)
	actual, err := os.ReadFile(filepath.Join(root, "parts/linux/cloud-init/artifacts/init-aks-cloud.sh"))
	require.NoError(t, err)
	shebang, _, _ := strings.Cut(string(actual), "\n")
	dir := t.TempDir()
	containers, state, bin := filepath.Join(dir, "containers"), filepath.Join(dir, "state"), filepath.Join(dir, "bin")
	for _, directory := range []string{containers, bin, filepath.Join(dir, "units")} {
		require.NoError(t, os.Mkdir(directory, 0700))
	}
	for name, body := range map[string]string{
		"curl": `url= out=
while [ $# -gt 0 ]; do case "$1" in https://*) url="$1" ;; -o) out="$2"; shift ;; esac; shift; done
if [ -n "$out" ]; then printf '%s\n' "$url" > "$out"; fi`,
		"systemctl": "exit 0",
		"sha256sum": `cat > /dev/null; exit "$SHA256SUM_STATUS"`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0700))
	}
	vhdANC, hotfixANC := filepath.Join(containers, "aks-node-controller"), filepath.Join(containers, "aks-node-controller-hotfix")
	require.NoError(t, os.WriteFile(vhdANC, []byte("vhd\n"), 0755))
	legacy, calls := filepath.Join(containers, "init-aks-cloud.sh"), filepath.Join(dir, "calls")
	require.NoError(t, os.WriteFile(legacy, []byte(shebang+"\nprintf '%s %s\\n' \"$0\" \"$*\" >> "+calls+"\n"), 0750))
	encoded, err := customDataWithCloudInitializationFixture(base64.StdEncoding.EncodeToString(
		[]byte("#!/bin/bash\nset -euo pipefail\n"+hotfixMarker+"\necho provisioning-continues\n")),
		cloudInitializationArtifacts{
			ANC: "https://example.test/anc", Proxy: "https://example.test/proxy",
			SHA256: strings.Repeat("a", 64),
		})
	require.NoError(t, err)
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	require.NoError(t, err)
	script := strings.NewReplacer(cloudInitStateDir, state, "/opt/azure/containers", containers,
		"/etc/systemd/system", filepath.Join(dir, "units")).Replace(string(decoded))
	boot := func(digestStatus string) (string, error) {
		command := exec.Command("bash", "-c", script)
		command.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "SHA256SUM_STATUS="+digestStatus)
		output, err := command.CombinedOutput()
		return string(output), err
	}

	output, err := boot("1")
	require.Error(t, err, "a failed command must abort the boothook even when later commands succeed")
	require.Contains(t, output, "cloud initialization integration setup failed")
	require.NotContains(t, output, "provisioning-continues")
	vhd, err := os.ReadFile(vhdANC)
	require.NoError(t, err)
	require.Equal(t, "vhd\n", string(vhd), "an unverified ANC must not replace the VHD binary")
	require.NoFileExists(t, hotfixANC)
	for range 2 {
		output, err = boot("0")
		require.NoError(t, err, output)
		require.Contains(t, output, "provisioning-continues")
	}
	for _, anc := range []string{vhdANC, hotfixANC} {
		installed, err := os.ReadFile(anc)
		require.NoError(t, err)
		require.Equal(t, "https://example.test/anc\n", string(installed), "init-cloud and provisioning must both run the PR-built ANC")
		info, err := os.Stat(anc)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0755), info.Mode().Perm())
	}
	leftovers, err := filepath.Glob(filepath.Join(containers, "*.fixture"))
	require.NoError(t, err)
	require.Empty(t, leftovers)
	for _, args := range [][]string{nil, {"ca-refresh", "westus3"}} {
		output, err := exec.Command(legacy, args...).CombinedOutput()
		require.NoError(t, err, string(output))
	}
	ran, err := os.ReadFile(calls)
	require.NoError(t, err)
	require.Equal(t, legacy+" \n"+legacy+" ca-refresh westus3\n", string(ran),
		"the script keeps the path it records in its cron entry and runs once per call")
	info, err := os.Stat(legacy)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0750), info.Mode().Perm())
	log, err := os.ReadFile(filepath.Join(state, "legacy-init-called"))
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSuffix(string(log), "\n"), "\n")
	require.Len(t, lines, 2, "re-running the boothook must not insert a second observer")
	for i, expected := range []string{"", "ca-refresh westus3"} {
		args, ancestry, found := strings.Cut(lines[i], "|")
		require.True(t, found)
		require.Equal(t, expected, args)
		if runtime.GOOS == "linux" {
			self, err := os.Executable()
			require.NoError(t, err)
			require.Contains(t, ancestry, self, "validation identifies the calling ANC binary from the ancestry")
		}
	}

	require.NoError(t, os.WriteFile(legacy, []byte("#!/bin/sh\n"), 0750))
	output, err = boot("0")
	require.Error(t, err, "an unexpected initializer must fail the fixture rather than go unobserved")
	require.NotContains(t, output, "provisioning-continues")
}

func TestCloudInitializationHandoffValidation(t *testing.T) {
	base := t.TempDir()
	bin := filepath.Join(base, "bin")
	require.NoError(t, os.Mkdir(bin, 0700))
	for name, body := range map[string]string{
		"sudo":      `exec "$@"`,
		"sha256sum": `printf '%s  %s\n' "$(cat "$1")" "$1"`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0700))
	}
	initCall := func(caller string) string { return "| /usr/bin/bash " + caller + " /usr/bin/bash\n" }
	for i, tc := range []struct {
		name    string
		native  bool
		mutate  func(files map[string]string)
		wantErr bool
	}{
		{"native", true, nil, false},
		{"native shell call", true, func(f map[string]string) { f[cloudInitLegacyLog] = initCall(cloudInitANCPath) }, true},
		{"native versioned marker", true, func(f map[string]string) { f[cloudInitMarkerPath] = "aks-node-controller v1\n" }, true},
		{"native without marker", true, func(f map[string]string) { delete(f, cloudInitMarkerPath) }, true},
		{"native init-cloud failure", true, func(f map[string]string) {
			f[ancLauncherOutput] = "Early cloud initialization failed with exit code 1\n"
		}, true},
		{"stale hotfix", true, func(f map[string]string) { f[cloudInitHotfixPath] = "stale" }, true},
		{"NBC", false, nil, false},
		{"NBC without precedence log", false, func(f map[string]string) { delete(f, ancLogPath) }, true},
		{"NBC from provisioning", false, func(f map[string]string) { f[cloudInitLegacyLog] = initCall(cloudInitHotfixPath) }, true},
		{"NBC twice", false, func(f map[string]string) { f[cloudInitLegacyLog] += initCall(cloudInitHotfixPath) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(base, strconv.Itoa(i))
			sandbox := strings.NewReplacer("/opt/azure/containers", root+"/containers", cloudInitStateDir, root+"/state",
				"/run/aks", root+"/run", "/var/log/azure", root+"/log")
			files := map[string]string{
				cloudInitANCPath: "digest", cloudInitHotfixPath: "digest", cloudInitStateDir + "/anc.sha256": "digest",
				cloudInitLegacyPath: "#!/bin/bash\n# legacy-init-called\n", cloudInitMarkerPath: "",
				ancLauncherOutput: "Early cloud initialization command completed\n",
			}
			if !tc.native {
				files[cloudInitLegacyLog] = initCall(cloudInitANCPath) + "ca-refresh westus3| /usr/sbin/cron\n"
				files["/opt/azure/containers/aks-node-controller-nbc-cmd.sh"] = "nbc"
				files["/opt/azure/containers/aks-node-controller-config.json"] = "{}"
				files[ancLogPath] = "ProvisionConfig and NBCCmd both provided\n"
			}
			if tc.mutate != nil {
				tc.mutate(files)
			}
			for path, content := range files {
				path = sandbox.Replace(path)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
				require.NoError(t, os.WriteFile(path, []byte(sandbox.Replace(content)), 0600))
			}
			command := exec.Command("bash", "-c", sandbox.Replace(cloudInitializationHandoffScript(tc.native)))
			command.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
			output, err := command.CombinedOutput()
			if tc.wantErr {
				require.Error(t, err, string(output))
			} else {
				require.NoError(t, err, string(output))
			}
		})
	}
}

func TestCloudInitializationPipelineRequiresStrictManualGate(t *testing.T) {
	root, err := findRepoRoot()
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(root, ".pipelines/e2e-anc-cloud-init.yaml"))
	require.NoError(t, err)
	var pipeline struct {
		Trigger   string         `yaml:"trigger"`
		PR        string         `yaml:"pr"`
		Variables map[string]any `yaml:"variables"`
		Jobs      []struct {
			Template   string         `yaml:"template"`
			Parameters map[string]any `yaml:"parameters"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(data, &pipeline))
	require.Equal(t, "none", pipeline.Trigger)
	require.Equal(t, "none", pipeline.PR)
	require.Subset(t, pipeline.Variables, map[string]any{
		"TAGS_TO_RUN":                        "nativecloudinit=true",
		"REQUIRE_NATIVE_CLOUD_INTEGRATION":   "true",
		"SKIP_E2E_TESTS":                     false,
		"SKIP_TESTS_WITH_SKU_CAPACITY_ISSUE": false,
		"DISABLE_SCRIPTLESS":                 false,
		"DISABLE_SCRIPT_LESS_COMPILATION":    false,
	})
	require.Len(t, pipeline.Jobs, 1)
	require.Equal(t, "./templates/e2e-template.yaml", pipeline.Jobs[0].Template)
	require.Subset(t, pipeline.Jobs[0].Parameters, map[string]any{
		"IgnoreScenariosWithMissingVhd": false,
		"rcv1pTagsAutoInjected":         false,
		"failedTestsRetryCount":         0,
		"subscriptionId":                "${{ parameters.subscriptionId }}",
		"variableGroup":                 "${{ parameters.variableGroup }}",
	})
}
