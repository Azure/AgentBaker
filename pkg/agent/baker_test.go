package agent

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Azure/agentbaker/parts"
	"github.com/Azure/agentbaker/pkg/agent/datamodel"
	"github.com/Azure/go-autorest/autorest/to"
	"github.com/barkimedes/go-deepcopy"
	base0_5 "github.com/coreos/butane/base/v0_5"
	flatcar1_1 "github.com/coreos/butane/config/flatcar/v1_1"
	. "github.com/onsi/ginkgo"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/require"
	"github.com/vincent-petithory/dataurl"
	"gopkg.in/yaml.v3"
)

// this regex looks for groups of the following forms, returning KEY and VALUE as submatches.
/* - KEY=VALUE
- KEY="VALUE"
- KEY=
- KEY="VALUE WITH WHITSPACE". */
const cseRegexString = `([^=\s]+)=(\"[^\"]*\"|[^\s]*)`

func TestScriptlessCSECommandMode(t *testing.T) {
	for _, tc := range []struct {
		name, inheritedMode, wantMode string
		scriptless, nbc               bool
	}{
		{name: "phase1 replaces inherited phase3", scriptless: true, inheritedMode: "phase3", wantMode: "cse_cmd"},
		{name: "NBC preserves ANC attribution", scriptless: true, nbc: true, inheritedMode: "nbc_cse_cmd", wantMode: "nbc_cse_cmd"},
		{name: "traditional command remains unmarked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := newNodeCustomDataRenderConfig(datamodel.AKSUbuntuContainerd2204Gen2)
			config.DisableCustomData = true
			config.EnableScriptlessCSECmd = tc.scriptless
			config.EnableScriptlessNBCCSECmd = tc.nbc
			kubernetesConfig := config.ContainerService.Properties.OrchestratorProfile.KubernetesConfig
			kubernetesConfig.CloudProviderBackoff = new(false)
			kubernetesConfig.CloudProviderRateLimit = new(false)
			kubernetesConfig.CloudProviderDisableOutboundSNAT = new(false)
			command := InitializeTemplateGenerator().getLinuxNodeCSECommand(config)
			launcher := `/usr/bin/nohup /bin/bash -c "/bin/bash /opt/azure/containers/provision_start.sh"`
			require.Contains(t, command, launcher)
			command = strings.Replace(command, launcher,
				`/bin/sh -c 'printf "%s" "$AKS_SCRIPTLESS_MODE"'`, 1)
			root := t.TempDir()
			command = strings.NewReplacer(
				"/opt/azure/containers", root,
				"/var/log/azure", root,
			).Replace(command)
			cmd := exec.CommandContext(t.Context(), "/bin/bash", "-c", command)
			cmd.Env = append(os.Environ(), "AKS_SCRIPTLESS_MODE="+tc.inheritedMode)
			output, err := cmd.CombinedOutput()
			require.NoError(t, err, string(output))
			require.Equal(t, tc.wantMode, string(output))
		})
	}
}

func TestScriptlessAKSNodeConfigSkipsNBCRendering(t *testing.T) {
	for _, phase1 := range []bool{false, true} {
		for _, phase2 := range []bool{false, true} {
			t.Run(fmt.Sprintf("phase1=%t/phase2=%t", phase1, phase2), func(t *testing.T) {
				// Deliberately omit the NBC fields required by getLinuxNodeCSECommand.
				input := " {\"version\":\"v1\"}\n"
				config := &datamodel.NodeBootstrappingConfiguration{
					EnableScriptlessAKSNodeConfig: true,
					EnableScriptlessCSECmd:        phase1,
					EnableScriptlessNBCCSECmd:     phase2,
					AKSNodeConfigJSON:             input,
				}
				files := InitializeTemplateGenerator().getScriptlessConfiguration(config)
				require.Len(t, files, 1)
				require.Equal(t, aksNodeConfigFilepath, files[0].path)
				compressed, err := base64.StdEncoding.DecodeString(files[0].content)
				require.NoError(t, err)
				decoded, err := getGzipDecodedValue(compressed)
				require.NoError(t, err)
				require.Equal(t, input, string(decoded))
				require.Equal(t, input, config.AKSNodeConfigJSON)
				require.True(t, supportsScriptlessProvisioning(config))
				config.PreProvisionOnly = true
				require.True(t, supportsScriptlessProvisioning(config))
			})
		}
	}
}

func TestScriptlessNBCCloudInitHandoff(t *testing.T) {
	config := newNodeCustomDataRenderConfig(datamodel.AKSUbuntuContainerd2204Gen2)
	config.EnableScriptlessNBCCSECmd = true
	config.ContainerService.Location = `usnat'$(echo injected)`
	config.ContainerService.Properties.CustomCloudEnv = &datamodel.CustomCloudEnv{
		Name: "akscustom", RepoDepotEndpoint: `https://repo/'$(echo injected)`,
	}
	files := InitializeTemplateGenerator().getScriptlessConfiguration(config)
	require.Len(t, files, 2)
	require.Equal(t, aksNbcCmdFilepath, files[0].path)
	compressed, err := base64.StdEncoding.DecodeString(files[0].content)
	require.NoError(t, err)
	content, err := getGzipDecodedValue(compressed)
	require.NoError(t, err)
	cmd := string(content)
	require.Contains(t, cmd, `if [ -f "${INIT_AKS_CLOUD_FILEPATH}" ] && [ ! -f "/run/aks/init-aks-cloud.done" ]; then`)
	require.Contains(t, cmd, `REPO_DEPOT_ENDPOINT=`+shellQuote(config.ContainerService.Properties.CustomCloudEnv.RepoDepotEndpoint)+
		` LOCATION=`+shellQuote(config.ContainerService.Location)+` "${INIT_AKS_CLOUD_FILEPATH}"`)
}

func TestScriptlessAKSNodeConfigPreservesJSONProvisioningPhase(t *testing.T) {
	generator := InitializeTemplateGenerator()
	for _, preProvisionOnly := range []bool{true, false} {
		for _, mixedFlags := range []bool{false, true} {
			for _, field := range []string{
				"",
				`,"pre_provision_only":false`,
				`,"pre_provision_only":true`,
				`,"preProvisionOnly":false`,
				`,"preProvisionOnly":true`,
			} {
				t.Run(fmt.Sprintf("nbcBake=%t/mixed=%t/field=%s", preProvisionOnly, mixedFlags, field), func(t *testing.T) {
					config := newNodeCustomDataRenderConfig(datamodel.AKSUbuntuContainerd2204Gen2)
					config.PreProvisionOnly = preProvisionOnly
					config.EnableScriptlessAKSNodeConfig = true
					config.EnableScriptlessProvisioningModeTelemetry = true
					config.EnableScriptlessNBCCSECmd = mixedFlags
					config.EnableScriptlessCSECmd = mixedFlags
					input := " \n" + `{"version":"v1","future":{"number":9007199254740993}` + field + "}\n"
					config.AKSNodeConfigJSON = input

					require.NoError(t, ValidateAndSetLinuxNodeBootstrappingConfigurationWithError(config))
					require.Equal(t, input, config.AKSNodeConfigJSON)
					payload, err := base64.StdEncoding.DecodeString(generator.getNodeBootstrappingPayload(config))
					require.NoError(t, err)
					annotated, err := withProvisioningMode(input, "phase3")
					require.NoError(t, err)
					require.Contains(t, annotated, `"future":{"number":9007199254740993}`)
					require.Contains(t, annotated, field)
					require.Contains(t, string(payload), getBase64EncodedGzippedCustomScriptFromStr(annotated))
					require.NotContains(t, string(payload), aksNbcCmdFilepath)
					require.Equal(t, "/opt/azure/containers/aks-node-controller provision-wait", generator.getNodeBootstrappingCmd(config))
				})
			}
		}
	}
}

func TestScriptlessProvisioningModeOverridesInput(t *testing.T) {
	for _, telemetry := range []bool{false, true} {
		for _, phase3 := range []bool{false, true} {
			for _, field := range []string{
				`"provisioning_mode":"phase3"`,
				`"provisioningMode":"phase3"`,
				`"provisioning_mode":"nbc","provisioningMode":"phase3"`,
			} {
				t.Run(fmt.Sprintf("telemetry=%t/phase3=%t/%s", telemetry, phase3, field), func(t *testing.T) {
					config := newNodeCustomDataRenderConfig(datamodel.AKSUbuntuContainerd2204Gen2)
					config.EnableScriptlessAKSNodeConfig = phase3
					config.EnableScriptlessProvisioningModeTelemetry = telemetry
					config.EnableScriptlessNBCCSECmd = !phase3
					config.AKSNodeConfigJSON = `{"version":"v1","future":{"number":9007199254740993},` + field + `}`
					files := InitializeTemplateGenerator().getScriptlessConfiguration(config)
					configFile := files[len(files)-1]
					require.Equal(t, aksNodeConfigFilepath, configFile.path)
					compressed, err := base64.StdEncoding.DecodeString(configFile.content)
					require.NoError(t, err)
					delivered, err := getGzipDecodedValue(compressed)
					require.NoError(t, err)
					var fields map[string]json.RawMessage
					require.NoError(t, json.Unmarshal(delivered, &fields))
					if telemetry && phase3 {
						require.Equal(t, `"phase3"`, string(fields["provisioning_mode"]))
					} else {
						require.NotContains(t, fields, "provisioning_mode")
					}
					require.NotContains(t, fields, "provisioningMode")
					require.Equal(t, `{"number":9007199254740993}`, string(fields["future"]))
				})
			}
		}
	}
}

func TestScriptlessProvisioningModePreservesLegacyConfig(t *testing.T) {
	for _, tc := range []struct {
		name              string
		phase3, telemetry bool
	}{
		{name: "NBC without opt-in"},
		{name: "NBC with opt-in", telemetry: true},
		{name: "phase3 without opt-in", phase3: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := newNodeCustomDataRenderConfig(datamodel.AKSUbuntuContainerd2204Gen2)
			config.EnableScriptlessAKSNodeConfig = tc.phase3
			config.EnableScriptlessNBCCSECmd = !tc.phase3
			config.EnableScriptlessProvisioningModeTelemetry = tc.telemetry
			input := " \n" + `{"version":"v1","vm_size":"Standard_D2s_v3","kubernetes_version":"1.34.0"}` + "\n"
			config.AKSNodeConfigJSON = input
			files := InitializeTemplateGenerator().getScriptlessConfiguration(config)
			compressed, err := base64.StdEncoding.DecodeString(files[len(files)-1].content)
			require.NoError(t, err)
			delivered, err := getGzipDecodedValue(compressed)
			require.NoError(t, err)
			require.Equal(t, input, string(delivered))
			require.Equal(t, input, config.AKSNodeConfigJSON)
		})
	}
	for _, input := range []string{`{}`, `{"provisioning_mode":"phase3"}`, `{"provisioningMode":"phase3"}`} {
		withoutMode, err := withProvisioningMode(input, "")
		require.NoError(t, err)
		require.JSONEq(t, `{}`, withoutMode)
	}
}

func TestScriptlessModeDoesNotRepairInvalidComparisonConfig(t *testing.T) {
	for _, input := range []string{`{"version":`, `{} {}`, `[]`, `null`} {
		t.Run(input, func(t *testing.T) {
			config := newNodeCustomDataRenderConfig(datamodel.AKSUbuntuContainerd2204Gen2)
			config.EnableScriptlessNBCCSECmd = true
			config.AKSNodeConfigJSON = input
			files := InitializeTemplateGenerator().getScriptlessConfiguration(config)
			compressed, err := base64.StdEncoding.DecodeString(files[1].content)
			require.NoError(t, err)
			delivered, err := getGzipDecodedValue(compressed)
			require.NoError(t, err)
			require.Equal(t, input, string(delivered))
		})
	}
	annotated, err := withProvisioningMode(`{"version":"v1","version":"v0"}`, "phase3")
	require.NoError(t, err)
	require.Contains(t, annotated, `"version":"v1","version":"v0"`)
}

func TestScriptlessDeliveryWritesConfigAndStartsController(t *testing.T) {
	for _, phase3 := range []bool{false, true} {
		t.Run(fmt.Sprintf("phase3=%t", phase3), func(t *testing.T) {
			config := newNodeCustomDataRenderConfig(datamodel.AKSUbuntuContainerd2204Gen2)
			config.EnableScriptlessAKSNodeConfig = phase3
			config.EnableScriptlessNBCCSECmd = !phase3
			config.EnableScriptlessProvisioningModeTelemetry = true
			config.AKSNodeConfigJSON = `{"version":"v1"}`
			dir := t.TempDir()
			configPath := filepath.Join(dir, filepath.Base(aksNodeConfigFilepath))
			launched := filepath.Join(dir, "launched")
			script := strings.ReplaceAll(InitializeTemplateGenerator().getScriptlessNBCCmd(config),
				"/opt/azure/containers", dir)
			script = "logger() { :; }\nsystemctl() { touch " + shellQuote(launched) + "; }\n" + script
			cmd := exec.CommandContext(t.Context(), "bash", "-c", script)
			output, err := cmd.CombinedOutput()
			require.NoError(t, err, string(output))
			require.FileExists(t, launched)
			data, err := os.ReadFile(configPath)
			require.NoError(t, err)
			wantConfig := `{"version":"v1"}`
			if phase3 {
				wantConfig = `{"version":"v1","provisioning_mode":"phase3"}`
			}
			require.JSONEq(t, wantConfig, string(data))
		})
	}
}

func TestRenderLinuxNodeCustomDataTemplateUsesBakerPlatformFunctions(t *testing.T) {
	template := []byte(`#cloud-config
write_files:
{{if IsACL}}
- path: /acl
{{else if IsAzlOSGuard}}
- path: /azlosguard
{{else if IsMariner}}
- path: /mariner
{{else if IsFlatcar}}
- path: /flatcar
{{else}}
- path: /ubuntu
{{end}}
`)
	tests := []struct {
		name     string
		distro   datamodel.Distro
		expected string
	}{
		{name: "Ubuntu", distro: datamodel.AKSUbuntuContainerd2204Gen2, expected: "/ubuntu"},
		{name: "Mariner", distro: datamodel.AKSAzureLinuxV3Gen2, expected: "/mariner"},
		{name: "ACL", distro: datamodel.AKSACLGen2TL, expected: "/acl"},
		{name: "OS Guard", distro: datamodel.AKSAzureLinuxV3OSGuardGen2FIPSTL, expected: "/azlosguard"},
		{name: "Flatcar", distro: datamodel.AKSFlatcarGen2, expected: "/flatcar"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			rendered, err := RenderLinuxNodeCustomDataTemplate(
				template,
				newNodeCustomDataRenderConfig(test.distro),
			)

			require.NoError(t, err)
			require.Contains(t, rendered, "- path: "+test.expected)
			require.NotContains(t, rendered, "{{")
		})
	}
}

func newNodeCustomDataRenderConfig(distro datamodel.Distro) *datamodel.NodeBootstrappingConfiguration {
	profile := &datamodel.AgentPoolProfile{
		Name:   "hotfix-render-test",
		OSType: datamodel.Linux,
		Distro: distro,
	}
	return &datamodel.NodeBootstrappingConfiguration{
		ContainerService: &datamodel.ContainerService{
			Location: "eastus",
			Properties: &datamodel.Properties{
				OrchestratorProfile: &datamodel.OrchestratorProfile{
					OrchestratorVersion: "1.29.0",
					OrchestratorType:    datamodel.Kubernetes,
					KubernetesConfig: &datamodel.KubernetesConfig{
						ContainerRuntimeConfig: map[string]string{},
					},
				},
				HostedMasterProfile: &datamodel.HostedMasterProfile{
					FQDN: "hotfix-render.invalid",
				},
				AgentPoolProfiles: []*datamodel.AgentPoolProfile{profile},
			},
		},
		AgentPoolProfile: profile,
		CloudSpecConfig:  datamodel.AzurePublicCloudSpecForTest,
		K8sComponents:    &datamodel.K8sComponents{},
		KubeletConfig:    map[string]string{},
	}
}

func TestLinuxNodeBootstrappingPayloadSizeBudget(t *testing.T) {
	for _, distro := range []datamodel.Distro{
		datamodel.AKSUbuntuContainerd2204Gen2,
		datamodel.AKSUbuntuContainerd2404Gen2,
		datamodel.AKSUbuntuMinimalContainerd2604Gen2,
		datamodel.AKSCBLMarinerV2Gen2,
		datamodel.AKSAzureLinuxV2Gen2,
		datamodel.AKSAzureLinuxV3Gen2,
	} {
		for _, cloud := range []struct {
			name   string
			custom bool
		}{
			{name: "public"},
			{name: "custom", custom: true},
		} {
			t.Run(fmt.Sprintf("%s/%s", distro, cloud.name), func(t *testing.T) {
				config := newNodeCustomDataRenderConfig(distro)
				// Exercise legacy NPS-style delivery with provisioning scripts in customData.
				config.EnableKubeletConfigFile = true
				config.EnableScriptlessCSECmd = false
				config.EnableScriptlessNBCCSECmd = false
				config.EnableScriptlessAKSNodeConfig = false
				config.PreProvisionOnly = false
				config.AgentPoolProfile.LocalDNSProfile = &datamodel.LocalDNSProfile{EnableLocalDNS: true}
				if cloud.custom {
					config.ContainerService.Properties.CustomCloudEnv = &datamodel.CustomCloudEnv{
						Name: "akscustom",
					}
				}

				payload := InitializeTemplateGenerator().getLinuxNodeBootstrappingPayload(config)
				compressed, err := base64.StdEncoding.Strict().DecodeString(payload)
				require.NoError(t, err)
				decoded, err := getGzipDecodedValue(compressed)
				require.NoError(t, err)
				require.True(t, strings.HasPrefix(string(decoded), "#cloud-config\n"))
				require.False(t, config.ScriptlessCSEProvisionMode)
				require.Contains(t, string(decoded), cseConfigLocalDNSScriptFilepath)

				// Ensure the custom-cloud measurement includes its required initializer.
				if cloud.custom {
					require.Contains(t, string(decoded), initAKSCloudFilepath)
				} else {
					require.NotContains(t, string(decoded), initAKSCloudFilepath)
				}

				// Check the final base64-encoded payload against Compute's customData limit.
				t.Logf("customData: %d encoded characters, %d characters remaining", len(payload), MaxCustomDataLength-len(payload))
				require.LessOrEqual(t, len(payload), MaxCustomDataLength, "legacy customData exceeds Compute's encoded size limit")
			})
		}
	}
}

func TestWindowsPreProvisionCustomDataOmitsTLSBootstrapToken(t *testing.T) {
	const bootstrapToken = "bake00.0123456789abcdef"

	newConfig := func(preProvisionOnly bool) *datamodel.NodeBootstrappingConfiguration {
		profile := &datamodel.AgentPoolProfile{
			Name:   "windowspool",
			OSType: datamodel.Windows,
			Distro: datamodel.AKSWindows2022Containerd,
		}
		return &datamodel.NodeBootstrappingConfiguration{
			ContainerService: &datamodel.ContainerService{
				Location: "eastus",
				Properties: &datamodel.Properties{
					OrchestratorProfile: &datamodel.OrchestratorProfile{
						OrchestratorVersion: "1.29.0",
						OrchestratorType:    datamodel.Kubernetes,
						KubernetesConfig: &datamodel.KubernetesConfig{
							ContainerRuntimeConfig: map[string]string{},
						},
					},
					HostedMasterProfile: &datamodel.HostedMasterProfile{
						FQDN: "test-cluster.hcp.eastus.azmk8s.io",
					},
					AgentPoolProfiles: []*datamodel.AgentPoolProfile{profile},
					WindowsProfile:    &datamodel.WindowsProfile{},
				},
			},
			AgentPoolProfile:               profile,
			CloudSpecConfig:                datamodel.AzurePublicCloudSpecForTest,
			K8sComponents:                  &datamodel.K8sComponents{},
			KubeletConfig:                  map[string]string{},
			KubeletClientTLSBootstrapToken: to.StringPtr(bootstrapToken),
			SecureTLSBootstrappingConfig:   &datamodel.SecureTLSBootstrappingConfig{},
			PreProvisionOnly:               preProvisionOnly,
		}
	}
	templateGenerator := InitializeTemplateGenerator()
	render := func(preProvisionOnly bool) string {
		t.Helper()
		config := newConfig(preProvisionOnly)
		payload := templateGenerator.getWindowsNodeBootstrappingPayload(config)
		decoded, err := base64.StdEncoding.DecodeString(payload)
		require.NoError(t, err)
		require.Equal(t, bootstrapToken, *config.KubeletClientTLSBootstrapToken)
		return string(decoded)
	}

	bakeCustomData := render(true)
	provisionCustomData := render(false)

	require.NotContains(t, bakeCustomData, bootstrapToken)
	require.Contains(t, bakeCustomData, `$global:TLSBootstrapToken=""`)
	require.Contains(t, bakeCustomData, "function NodePrep")
	require.Contains(t, bakeCustomData, "Write-BootstrapKubeConfig")
	require.Contains(t, bakeCustomData, "if (-not $PreProvisionOnly)")
	require.Contains(t, provisionCustomData, fmt.Sprintf(`$global:TLSBootstrapToken="%s"`, bootstrapToken))
}

func TestWindowsCustomDataUsesBundledSSHFunctions(t *testing.T) {
	for _, preProvisionOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("PreProvisionOnly=%t", preProvisionOnly), func(t *testing.T) {
			config := newNodeCustomDataRenderConfig(datamodel.AKSWindows2022Containerd)
			config.AgentPoolProfile.OSType = datamodel.Windows
			config.ContainerService.Properties.WindowsProfile = &datamodel.WindowsProfile{}
			config.PreProvisionOnly = preProvisionOnly
			payload := InitializeTemplateGenerator().getWindowsNodeBootstrappingPayload(config)
			require.LessOrEqual(t, len(payload), MaxCustomDataLength)
			decoded, err := base64.StdEncoding.DecodeString(payload)
			require.NoError(t, err)
			customData := string(decoded)
			require.Contains(t, customData, `Install-OpenSSH -Enabled $sshEnabled -SSHKeys $global:SSHKeys`)
			require.Contains(t, customData, `$installOpenSSH.Parameters.ContainsKey('Enabled')`)
			require.NotContains(t, customData, "Set-SSHAccess")
			loadHelpers := strings.Index(customData, ". Get-HelperScripts")
			loadSSH := strings.Index(customData, `'c:\AzureData\windows\sshfunc.ps1'`)
			require.GreaterOrEqual(t, loadHelpers, 0)
			require.GreaterOrEqual(t, loadSSH, 0)
			require.Less(t, loadSSH, loadHelpers)

			matches := regexp.MustCompile(`\$zippedFiles="([^"]+)"`).FindStringSubmatch(customData)
			require.Len(t, matches, 2)
			archive, err := base64.StdEncoding.DecodeString(matches[1])
			require.NoError(t, err)
			reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
			require.NoError(t, err)
			var names []string
			for _, file := range reader.File {
				names = append(names, file.Name)
			}
			require.ElementsMatch(t, []string{kubernetesWindowsCSEHelperPS1, kubernetesWindowsSendLogsPS1}, names)
		})
	}
}

func TestWindowsCustomDataPassesContainerdComponentPackageURLs(t *testing.T) {
	const (
		hcsshimURL        = "https://packages.aks.azure.com/dalec-packages/hcsshim/0.15.0/windows/amd64/hcsshim_0.15.0-1_amd64.zip"
		mobyContainerdURL = "https://packages.aks.azure.com/dalec-packages/moby-containerd/2.3.7/windows/amd64/moby-containerd_2.3.7-4_amd64.zip"
		crictlURL         = "https://packages.aks.azure.com/dalec-packages/kubernetes-cri-tools/1.37.0/windows/amd64/kubernetes-cri-tools_1.37.0-6_amd64.zip"
	)
	render := func(hcsshim, mobyContainerd, crictl string) string {
		t.Helper()
		config := newNodeCustomDataRenderConfig(datamodel.AKSWindows2025)
		config.AgentPoolProfile.OSType = datamodel.Windows
		config.ContainerService.Properties.WindowsProfile = &datamodel.WindowsProfile{}
		kubernetesConfig := config.ContainerService.Properties.OrchestratorProfile.KubernetesConfig
		kubernetesConfig.WindowsHcsshimURL = hcsshim
		kubernetesConfig.WindowsMobyContainerdURL = mobyContainerd
		kubernetesConfig.WindowsCrictlURL = crictl
		payload := InitializeTemplateGenerator().getWindowsNodeBootstrappingPayload(config)
		require.LessOrEqual(t, len(payload), MaxCustomDataLength)
		decoded, err := base64.StdEncoding.DecodeString(payload)
		require.NoError(t, err)
		return string(decoded)
	}

	customData := render(hcsshimURL, mobyContainerdURL, crictlURL)
	require.Contains(t, customData, fmt.Sprintf(`$global:WindowsHcsshimUrl="%s"`, hcsshimURL))
	require.Contains(t, customData, fmt.Sprintf(`$global:WindowsMobyContainerdUrl="%s"`, mobyContainerdURL))
	require.Contains(t, customData, fmt.Sprintf(`$global:WindowsCrictlUrl="%s"`, crictlURL))
	require.Contains(t, customData, "-HcsshimUrl $global:WindowsHcsshimUrl -MobyContainerdUrl $global:WindowsMobyContainerdUrl -CrictlUrl $global:WindowsCrictlUrl")

	legacyCustomData := render("", "", "")
	require.Contains(t, legacyCustomData, `$global:WindowsHcsshimUrl=""`)
	require.Contains(t, legacyCustomData, `$global:WindowsMobyContainerdUrl=""`)
	require.Contains(t, legacyCustomData, `$global:WindowsCrictlUrl=""`)
}

func TestWindowsCustomDataOmitsPostResetHealthGate(t *testing.T) {
	for _, preProvisionOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("PreProvisionOnly=%t", preProvisionOnly), func(t *testing.T) {
			config := newNodeCustomDataRenderConfig(datamodel.AKSWindows2022Containerd)
			config.AgentPoolProfile.OSType = datamodel.Windows
			config.ContainerService.Properties.WindowsProfile = &datamodel.WindowsProfile{}
			config.PreProvisionOnly = preProvisionOnly
			config.KubeletConfig = map[string]string{
				"--healthz-bind-address": "127.0.0.1",
				"--healthz-port":         "10248",
			}

			payload := InitializeTemplateGenerator().getWindowsNodeBootstrappingPayload(config)
			decoded, err := base64.StdEncoding.DecodeString(payload)
			require.NoError(t, err)
			customData := string(decoded)
			require.NotContains(t, customData, "KubeletHealthzEndpoint")
			require.Contains(t, customData, `"--healthz-bind-address=127.0.0.1"`)
			require.Contains(t, customData, `"--healthz-port=10248"`)
			require.Contains(t, customData, "Start-NodeResetScriptTask")

			matches := regexp.MustCompile(`\$zippedFiles="([^"]+)"`).FindStringSubmatch(customData)
			require.Len(t, matches, 2)
			archive, err := base64.StdEncoding.DecodeString(matches[1])
			require.NoError(t, err)
			reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
			require.NoError(t, err)
			helper, err := reader.Open(kubernetesWindowsCSEHelperPS1)
			require.NoError(t, err)
			defer helper.Close()
			helperContents, err := io.ReadAll(helper)
			require.NoError(t, err)
			currentHelper, err := parts.Templates.ReadFile(kubernetesWindowsCSEHelperPS1)
			require.NoError(t, err)
			require.Equal(t, currentHelper, helperContents)
			require.NotContains(t, string(helperContents), "KubeletHealthzEndpoint")
		})
	}
}

type decodedValue struct {
	value string
	mode  int64
}

var _ = Describe("Assert generated customData and cseCmd", func() {
	Describe("Tests of template methods", func() {
		var config *datamodel.NodeBootstrappingConfiguration
		BeforeEach(func() {
			config = &datamodel.NodeBootstrappingConfiguration{
				ContainerService: &datamodel.ContainerService{
					Properties: &datamodel.Properties{
						HostedMasterProfile: &datamodel.HostedMasterProfile{},
						OrchestratorProfile: &datamodel.OrchestratorProfile{
							KubernetesConfig: &datamodel.KubernetesConfig{
								ContainerRuntimeConfig: map[string]string{},
							},
						},
					},
				},
				AgentPoolProfile: &datamodel.AgentPoolProfile{},
			}
		})

		Describe(".HasDataDir()", func() {
			It("given there is no profile, it returns false", func() {
				Expect(HasDataDir(config)).To(BeFalse())
			})
			It("given there is a data dir, it returns true", func() {
				config.ContainerService.Properties.OrchestratorProfile.KubernetesConfig.ContainerRuntimeConfig["dataDir"] = "data dir"
				Expect(HasDataDir(config)).To(BeTrue())
			})
			It("given there is a temp disk, it returns true", func() {
				// test the actual string because this data is posted to agentbaker and we want to check a particular posted string
				// - rather than the value of our internal const is mariner.
				config.AgentPoolProfile.KubeletDiskType = "Temporary"
				Expect(HasDataDir(config)).To(BeTrue())
			})
		})

		Describe(".GetDataDir()", func() {
			It("given there is no profile, it returns an empty string", func() {
				Expect(GetDataDir(config)).To(BeEmpty())
			})
			It("given there is a data dir, it returns true", func() {
				config.ContainerService.Properties.OrchestratorProfile.KubernetesConfig.ContainerRuntimeConfig["dataDir"] = "data dir"
				Expect(GetDataDir(config)).To(Equal("data dir"))
			})
			It("given there is a temp disk, it returns true", func() {
				// test the actual string because this data is posted to agentbaker and we want to check a particular posted string
				// - rather than the value of our internal const is mariner.
				config.AgentPoolProfile.KubeletDiskType = "Temporary"
				Expect(GetDataDir(config)).To(Equal("/mnt/aks/containers"))
			})
		})

		Describe(".GetKubernetesEndpoint()", func() {
			It("given there is no profile, it returns an empty string", func() {
				Expect(GetKubernetesEndpoint(config.ContainerService)).To(BeEmpty())
			})
			It("given there is an ip address, it returns the ip address", func() {
				config.ContainerService.Properties.HostedMasterProfile.IPAddress = "127.0.0.1"
				Expect(GetKubernetesEndpoint(config.ContainerService)).To(Equal("127.0.0.1"))
			})
			It("given there is n fqdn, it returns the fqdn", func() {
				config.ContainerService.Properties.HostedMasterProfile.FQDN = "fqdn"
				Expect(GetKubernetesEndpoint(config.ContainerService)).To(Equal("fqdn"))
			})
			It("given there is an ip address and a fqdn, it returns the ip address", func() {
				config.ContainerService.Properties.HostedMasterProfile.IPAddress = "127.0.0.1"
				config.ContainerService.Properties.HostedMasterProfile.FQDN = "fqdn"
				Expect(GetKubernetesEndpoint(config.ContainerService)).To(Equal("127.0.0.1"))
			})
		})

		Describe(".getPortRangeEndValue()", func() {
			It("given a port range with 2 numbers, it returns an the second number", func() {
				Expect(getPortRangeEndValue("1 2")).To(Equal(2))
			})
			It("given a port range with 3 numbers, it returns an the second number", func() {
				Expect(getPortRangeEndValue("1 2 3")).To(Equal(2))
			})
		})

		Describe(".areCustomCATrustCertsPopulated()", func() {
			It("given an empty profile, it returns false", func() {
				Expect(areCustomCATrustCertsPopulated(*config)).To(BeFalse())
			})
			It("given no list of certs, it returns false", func() {
				config.CustomCATrustConfig = &datamodel.CustomCATrustConfig{}
				Expect(areCustomCATrustCertsPopulated(*config)).To(BeFalse())
			})
			It("given an empty list of certs, it returns false", func() {
				config.CustomCATrustConfig = &datamodel.CustomCATrustConfig{
					CustomCATrustCerts: []string{},
				}
				Expect(areCustomCATrustCertsPopulated(*config)).To(BeFalse())
			})
			It("given a single custom ca cert, it returns true", func() {
				config.CustomCATrustConfig = &datamodel.CustomCATrustConfig{
					CustomCATrustCerts: []string{"mock cert value"},
				}
				Expect(areCustomCATrustCertsPopulated(*config)).To(BeTrue())
			})
			It("given 4 custom ca certs, it returns true", func() {
				config.CustomCATrustConfig = &datamodel.CustomCATrustConfig{
					CustomCATrustCerts: []string{"cert1", "cert2", "cert3", "cert4"},
				}
				Expect(areCustomCATrustCertsPopulated(*config)).To(BeTrue())
			})
		})

		Describe(".supportsScriptlessProvisioning()", func() {
			It("given EnableScriptlessNBCCSECmd and PreProvisionOnly, it returns true", func() {
				config.EnableScriptlessNBCCSECmd = true
				config.PreProvisionOnly = true
				Expect(supportsScriptlessProvisioning(config)).To(BeTrue())
			})
			It("given PreProvisionOnly without EnableScriptlessNBCCSECmd, it returns false", func() {
				config.PreProvisionOnly = true
				Expect(supportsScriptlessProvisioning(config)).To(BeFalse())
			})
		})

		Describe(".isMariner()", func() {
			It("given an empty string, that is not mariner", func() {
				Expect(isMariner("")).To(BeFalse())
			})
			It("given datamodel.OSSKUCBLMariner, that is mariner", func() {
				// test the actual string because this data is posted to agentbaker and we want to check a particular posted string
				// is mariner - rather than the value of our internal const is mariner.
				Expect(isMariner("CBLMariner")).To(BeTrue())
			})
			It("given datamodel.OSSKUMariner, that is mariner", func() {
				// test the actual string because this data is posted to agentbaker and we want to check a particular posted string
				// is mariner - rather than the value of our internal const is mariner.
				Expect(isMariner("Mariner")).To(BeTrue())
			})
			It("given datamodel.OSSKUAzureLinux, that is mariner", func() {
				// test the actual string because this data is posted to agentbaker and we want to check a particular posted string
				// is mariner - rather than the value of our internal const is mariner.
				Expect(isMariner("AzureLinux")).To(BeTrue())
			})
			It("given ubuntu, that is not mariner", func() {
				Expect(isMariner("Ubuntu")).To(BeFalse())
			})
		})

	})
})

func getDecodedVarsFromCseCmd(data []byte) (map[string]string, error) {
	cseRegex := regexp.MustCompile(cseRegexString)
	cseVariableList := cseRegex.FindAllStringSubmatch(string(data), -1)
	vars := make(map[string]string)

	for _, cseVar := range cseVariableList {
		if len(cseVar) < 3 {
			return nil, fmt.Errorf("expected 3 results (match, key, value) from regex, found %d, result %q", len(cseVar), cseVar)
		}

		key := cseVar[1]
		val := getValueWithoutQuotes(cseVar[2])

		vars[key] = val
	}

	return vars, nil
}

func getValueWithoutQuotes(value string) string {
	if len(value) > 1 && value[0] == '"' && value[len(value)-1] == '"' {
		return value[1 : len(value)-1]
	}
	return value
}

type tarEntry struct {
	path string
	*decodedValue
}

func decodeTarFiles(data []byte) ([]tarEntry, error) {
	files := make([]tarEntry, 0)
	reader := tar.NewReader(bytes.NewReader(data))
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		contents, err := io.ReadAll(reader)
		if err != nil {
			return nil, err
		}
		path := "/" + strings.TrimPrefix(header.Name, "/")
		files = append(files, tarEntry{
			path: path,
			decodedValue: &decodedValue{
				value: string(contents),
				mode:  header.Mode,
			},
		})
	}
	return files, nil
}

var _ = Describe("Test normalizeResourceGroupNameForLabel", func() {
	It("should return the correct normalized resource group name", func() {
		Expect(normalizeResourceGroupNameForLabel("hello")).To(Equal("hello"))
		Expect(normalizeResourceGroupNameForLabel("hel(lo")).To(Equal("hel-lo"))
		Expect(normalizeResourceGroupNameForLabel("hel)lo")).To(Equal("hel-lo"))
		var s string
		for range 63 {
			s += "0"
		}
		Expect(normalizeResourceGroupNameForLabel(s)).To(Equal(s))
		Expect(normalizeResourceGroupNameForLabel(s + "1")).To(Equal(s))

		s = ""
		for range 62 {
			s += "0"
		}
		Expect(normalizeResourceGroupNameForLabel(s + "(")).To(Equal(s + "z"))
		Expect(normalizeResourceGroupNameForLabel(s + ")")).To(Equal(s + "z"))
		Expect(normalizeResourceGroupNameForLabel(s + "-")).To(Equal(s + "z"))
		Expect(normalizeResourceGroupNameForLabel(s + "_")).To(Equal(s + "z"))
		Expect(normalizeResourceGroupNameForLabel(s + ".")).To(Equal(s + "z"))
		Expect(normalizeResourceGroupNameForLabel("")).To(Equal(""))
		Expect(normalizeResourceGroupNameForLabel("z")).To(Equal("z"))

		// Add z, not replacing ending - with z, if name is short
		Expect(normalizeResourceGroupNameForLabel("-")).To(Equal("-z"))

		s = ""
		for range 61 {
			s += "0"
		}
		Expect(normalizeResourceGroupNameForLabel(s + "-")).To(Equal(s + "-z"))
	})
})

var _ = Describe("GetGPUDriverVersion", func() {
	It("should use 470 with nc v1", func() {
		Expect(GetGPUDriverVersion("standard_nc6")).To(Equal(datamodel.Nvidia470CudaDriverVersion))
	})
	It("should use cuda with nc v3", func() {
		Expect(GetGPUDriverVersion("standard_nc6_v3")).To(Equal(datamodel.NvidiaCudaLTSDriverVersion))
	})
	It("should use grid with nv v5", func() {
		Expect(GetGPUDriverVersion("standard_nv6ads_a10_v5")).To(Equal(datamodel.NvidiaGridDriverVersion))
		Expect(GetGPUDriverVersion("Standard_nv36adms_A10_V5")).To(Equal(datamodel.NvidiaGridDriverVersion))
	})
	It("should use grid v20 with rtx pro 6000 bse v6", func() {
		Expect(GetGPUDriverVersion("standard_nc144ds_xl_rtxpro6000bse_v6")).To(Equal(datamodel.NvidiaGridV20DriverVersion))
		Expect(GetGPUDriverVersion("Standard_NC288ds_xl_RTXPRO6000BSE_v6")).To(Equal(datamodel.NvidiaGridV20DriverVersion))
		// lds (lower-memory) variants share the same GPU/driver
		Expect(GetGPUDriverVersion("standard_nc144lds_xl_rtxpro6000bse_v6")).To(Equal(datamodel.NvidiaGridV20DriverVersion))
		Expect(GetGPUDriverVersion("Standard_NC288lds_xl_RTXPRO6000BSE_v6")).To(Equal(datamodel.NvidiaGridV20DriverVersion))
		// smaller GA fractional-GPU sizes also use grid-v20
		Expect(GetGPUDriverVersion("standard_nc36ds_xl_rtxpro6000bse_v6")).To(Equal(datamodel.NvidiaGridV20DriverVersion))
		Expect(GetGPUDriverVersion("standard_nc24lds_xl_rtxpro6000bse_v6")).To(Equal(datamodel.NvidiaGridV20DriverVersion))
	})
	// NV V1 SKUs were retired in September 2023, leaving this test just for safety
	It("should use cuda with nv v1", func() {
		Expect(GetGPUDriverVersion("standard_nv6")).To(Equal(datamodel.NvidiaCudaLTSDriverVersion))
	})
})

var _ = Describe("GetGPUDriverType", func() {

	It("should use cuda-lts with nc v3", func() {
		Expect(GetGPUDriverType("standard_nc6_v3")).To(Equal("cuda-lts"))
	})
	It("should use cuda-lts with GB", func() {
		Expect(GetGPUDriverType("Standard_ND128isr_NDR_GB200_v6")).To(Equal("cuda-lts"))
		Expect(GetGPUDriverType("Standard_ND128isr_GB300_v6")).To(Equal("cuda-lts"))
	})
	It("should keep cuda (legacy R470) with nc v1 (K80)", func() {
		Expect(GetGPUDriverType("standard_nc6")).To(Equal("cuda"))
	})
	It("should use grid with nv v5", func() {
		Expect(GetGPUDriverType("standard_nv6ads_a10_v5")).To(Equal("grid"))
		Expect(GetGPUDriverType("Standard_nv36adms_A10_V5")).To(Equal("grid"))
	})
	It("should use grid-v20 with rtx pro 6000 bse v6", func() {
		Expect(GetGPUDriverType("standard_nc144ds_xl_rtxpro6000bse_v6")).To(Equal("grid-v20"))
		Expect(GetGPUDriverType("Standard_NC288ds_xl_RTXPRO6000BSE_v6")).To(Equal("grid-v20"))
		// lds (lower-memory) variants share the same GPU/driver
		Expect(GetGPUDriverType("standard_nc144lds_xl_rtxpro6000bse_v6")).To(Equal("grid-v20"))
		Expect(GetGPUDriverType("Standard_NC288lds_xl_RTXPRO6000BSE_v6")).To(Equal("grid-v20"))
		// preview SKU names are retained as backward-compat aliases
		Expect(GetGPUDriverType("standard_nc128ds_xl_rtxpro6000bse_v6")).To(Equal("grid-v20"))
		Expect(GetGPUDriverType("standard_nc320lds_xl_rtxpro6000bse_v6")).To(Equal("grid-v20"))
	})
	// NV V1 SKUs were retired in September 2023, leaving this test just for safety
	It("should use cuda-lts with nv v1", func() {
		Expect(GetGPUDriverType("standard_nv6")).To(Equal("cuda-lts"))
	})
})

var _ = Describe("GetAKSGPUImageSHA", func() {
	It("should use newest AKSGPUGridVersionSuffix with nv v5", func() {
		Expect(GetAKSGPUImageSHA("standard_nv6ads_a10_v5")).To(Equal(datamodel.AKSGPUGridVersionSuffix))
	})
	It("should use newest AKSGPUGridV20VersionSuffix with rtx pro 6000 bse v6", func() {
		Expect(GetAKSGPUImageSHA("standard_nc144ds_xl_rtxpro6000bse_v6")).To(Equal(datamodel.AKSGPUGridV20VersionSuffix))
		Expect(GetAKSGPUImageSHA("standard_nc144lds_xl_rtxpro6000bse_v6")).To(Equal(datamodel.AKSGPUGridV20VersionSuffix))
		Expect(GetAKSGPUImageSHA("standard_nc288ds_xl_rtxpro6000bse_v6")).To(Equal(datamodel.AKSGPUGridV20VersionSuffix))
		Expect(GetAKSGPUImageSHA("standard_nc288lds_xl_rtxpro6000bse_v6")).To(Equal(datamodel.AKSGPUGridV20VersionSuffix))
	})
	It("should use newest AKSGPUCudaLTSVersionSuffix with non grid SKU", func() {
		Expect(GetAKSGPUImageSHA("standard_nc6_v3")).To(Equal(datamodel.AKSGPUCudaLTSVersionSuffix))
	})
})

var _ = Describe("GPUNeedsFabricManager", func() {
	It("should not use Fabric Manager with GB", func() {
		Expect(GPUNeedsFabricManager("Standard_ND128isr_NDR_GB200_v6")).To(BeFalse())
		Expect(GPUNeedsFabricManager("Standard_ND128isr_GB300_v6")).To(BeFalse())
	})
})

var _ = Describe("getLinuxNodeCSECommand", func() {
	var (
		templateGenerator *TemplateGenerator
		baseConfig        *datamodel.NodeBootstrappingConfiguration
	)

	BeforeEach(func() {
		templateGenerator = InitializeTemplateGenerator()
		agentPoolProfile := &datamodel.AgentPoolProfile{
			Name:   "nodepool1",
			OSType: datamodel.Linux,
			Distro: datamodel.AKSUbuntuContainerd2204Gen2,
		}
		baseConfig = &datamodel.NodeBootstrappingConfiguration{
			ContainerService: &datamodel.ContainerService{
				Location: "eastus",
				Properties: &datamodel.Properties{
					OrchestratorProfile: &datamodel.OrchestratorProfile{
						OrchestratorVersion: "1.29.0",
						KubernetesConfig: &datamodel.KubernetesConfig{
							ContainerRuntimeConfig: map[string]string{},
						},
					},
					HostedMasterProfile: &datamodel.HostedMasterProfile{
						FQDN: "test-cluster.hcp.eastus.azmk8s.io",
					},
					AgentPoolProfiles: []*datamodel.AgentPoolProfile{agentPoolProfile},
				},
			},
			AgentPoolProfile: agentPoolProfile,
			CloudSpecConfig:  datamodel.AzurePublicCloudSpecForTest,
			KubeletConfig:    map[string]string{},
		}
		baseConfig.K8sComponents = &datamodel.K8sComponents{}
		baseConfig.ContainerService.Properties.OrchestratorProfile.OrchestratorType = datamodel.Kubernetes
	})

	decodeCSEVars := func(cseCmd string) map[string]string {
		vars, err := getDecodedVarsFromCseCmd([]byte(cseCmd))
		Expect(err).NotTo(HaveOccurred())
		return vars
	}

	It("should generate a valid single-line CSE command", func() {
		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		// Verify it's a single line (no newlines)
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())
		// Verify it contains expected CSE components
		Expect(cseCmd).To(ContainSubstring("bash"))
	})

	It("quotes the cloud settings passed to the provisioning initializer", func() {
		baseConfig.ContainerService.Location = `usnat'$(echo injected)`
		baseConfig.ContainerService.Properties.CustomCloudEnv = &datamodel.CustomCloudEnv{
			Name: "akscustom", RepoDepotEndpoint: `https://repo/'$(echo injected)`,
		}
		baseConfig.EnableScriptlessNBCCSECmd = true
		cmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)
		Expect(cmd).To(ContainSubstring(`REPO_DEPOT_ENDPOINT=` + shellQuote(baseConfig.ContainerService.Properties.CustomCloudEnv.RepoDepotEndpoint) +
			` LOCATION=` + shellQuote(baseConfig.ContainerService.Location) + ` "${INIT_AKS_CLOUD_FILEPATH}"`))
		Expect(cmd).To(ContainSubstring(`LOCATION=` + shellQuote(baseConfig.ContainerService.Location)))
	})

	It("runs the NBC initializer unless early initialization succeeded", func() {
		dir, err := os.MkdirTemp("", "agentbaker-cloud-handoff")
		Expect(err).NotTo(HaveOccurred())
		defer os.RemoveAll(dir)
		initPath := filepath.Join(dir, "init.sh")
		Expect(os.WriteFile(initPath, []byte("#!/bin/sh\nprintf '%s\\n%s\\n' \"$LOCATION\" \"$REPO_DEPOT_ENDPOINT\" > \"$RESULT\"\nexit 7\n"), 0755)).To(Succeed())
		baseConfig.ContainerService.Location = `usnat'$(echo injected)`
		baseConfig.ContainerService.Properties.CustomCloudEnv = &datamodel.CustomCloudEnv{
			Name: "akscustom", RepoDepotEndpoint: `https://repo/'$(echo injected)`,
		}
		baseConfig.EnableScriptlessNBCCSECmd = true
		cmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)
		start := strings.Index(cmd, `if [ -f "${INIT_AKS_CLOUD_FILEPATH}" ] && [ ! -f "/run/aks/init-aks-cloud.done" ]; then`)
		Expect(start).To(BeNumerically(">=", 0))
		end := strings.Index(cmd[start:], "fi;")
		Expect(end).To(BeNumerically(">", 0))
		block := cmd[start : start+end+3]
		block = strings.ReplaceAll(block, "/var/log/azure/cluster-provision.log", filepath.Join(dir, "cloud.log"))
		marker := filepath.Join(dir, "init.done")
		block = strings.ReplaceAll(block, "/run/aks/init-aks-cloud.done", marker)
		result := filepath.Join(dir, "result")
		for _, handoff := range []bool{true, false} {
			if handoff {
				Expect(os.WriteFile(marker, nil, 0600)).To(Succeed())
			} else {
				Expect(os.Remove(marker)).To(Succeed())
			}
			testCmd := exec.Command("/bin/bash", "-c", block+` echo provisioned`)
			testCmd.Env = append(os.Environ(), "INIT_AKS_CLOUD_FILEPATH="+initPath,
				"RESULT="+result)
			output, err := testCmd.CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), string(output)+"\n"+block)
			Expect(string(output)).To(ContainSubstring("provisioned"))
			if handoff {
				Expect(result).NotTo(BeAnExistingFile())
			} else {
				data, err := os.ReadFile(result)
				Expect(err).NotTo(HaveOccurred())
				Expect(string(data)).To(Equal(baseConfig.ContainerService.Location + "\n" + baseConfig.ContainerService.Properties.CustomCloudEnv.RepoDepotEndpoint + "\n"))
			}
		}

		baseConfig.EnableScriptlessNBCCSECmd = false
		legacyCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)
		Expect(legacyCmd).To(ContainSubstring(`if [ -f "${INIT_AKS_CLOUD_FILEPATH}" ] && [ ! -f "" ]; then`))
		Expect(legacyCmd).NotTo(ContainSubstring("/run/aks/init-aks-cloud.done"))
	})

	It("should render Azure Linux 3 Kata as a VHD in the NBC command", func() {
		baseConfig.AgentPoolProfile.Distro = datamodel.AKSAzureLinuxV3Gen2Kata

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(decodeCSEVars(cseCmd)["IS_VHD"]).To(Equal("true"))
	})

	It("should safely preserve proxy values for older VHD scripts in scriptless mode", func() {
		tempDir, err := os.MkdirTemp("", "agentbaker-proxy-test")
		Expect(err).NotTo(HaveOccurred())
		defer os.RemoveAll(tempDir)

		httpMarker := filepath.Join(tempDir, "http-injected")
		httpsMarker := filepath.Join(tempDir, "https-injected")
		noProxyMarker := filepath.Join(tempDir, "no-proxy-injected")
		httpProxy := `http://user:p'ass"word/$(touch ` + httpMarker + ");`touch " + httpMarker + "`/*?[x]\\value"
		httpsProxy := `https://proxy.example/$(touch ` + httpsMarker + ")"
		noProxyValues := []string{"localhost", `$(touch ` + noProxyMarker + ")", ".svc"}
		baseConfig.HTTPProxyConfig = &datamodel.HTTPProxyConfig{
			HTTPProxy:  &httpProxy,
			HTTPSProxy: &httpsProxy,
			NoProxy:    &noProxyValues,
		}

		var encodedNBCCmd string
		for _, file := range templateGenerator.getScriptlessConfiguration(baseConfig) {
			if file.path == aksNbcCmdFilepath {
				encodedNBCCmd = file.content
				break
			}
		}
		Expect(encodedNBCCmd).NotTo(BeEmpty())
		compressedNBCCmd, err := base64.StdEncoding.DecodeString(encodedNBCCmd)
		Expect(err).NotTo(HaveOccurred())
		cseCmdBytes, err := getGzipDecodedValue(compressedNBCCmd)
		Expect(err).NotTo(HaveOccurred())
		cseCmd := string(cseCmdBytes)
		start := strings.Index(cseCmd, "HTTP_PROXY_URLS=")
		Expect(start).To(BeNumerically(">=", 0))
		end := strings.Index(cseCmd[start:], " ENABLE_SECURE_TLS_BOOTSTRAPPING=")
		Expect(end).To(BeNumerically(">", 0))
		proxyAssignments := cseCmd[start : start+end]
		command := proxyAssignments + ` /bin/bash -c 'eval $PROXY_VARS; printf "%s\n" "$HTTP_PROXY" "$http_proxy" "$HTTPS_PROXY" "$https_proxy" "$NO_PROXY" "$no_proxy"'`

		output, err := exec.Command("/bin/bash", "-c", command).CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
		Expect(strings.Split(strings.TrimSuffix(string(output), "\n"), "\n")).To(Equal([]string{
			httpProxy,
			httpProxy,
			httpsProxy,
			httpsProxy,
			strings.Join(noProxyValues, ","),
			strings.Join(noProxyValues, ","),
		}))
		Expect(httpMarker).NotTo(BeAnExistingFile())
		Expect(httpsMarker).NotTo(BeAnExistingFile())
		Expect(noProxyMarker).NotTo(BeAnExistingFile())
		Expect(getProxyVariables(baseConfig)).NotTo(ContainSubstring(tempDir))
	})

	It("should embed cloud-init status checks when custom data is enabled", func() {
		Expect(baseConfig.DisableCustomData).To(BeFalse())

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).To(ContainSubstring("CLOUD_INIT_STATUS_SCRIPT=\"/opt/azure/containers/cloud-init-status-check.sh\""))
		Expect(cseCmd).To(ContainSubstring("handleCloudInitStatus"))
		Expect(cseCmd).To(ContainSubstring("cloud-init status --wait"))
		Expect(cseCmd).To(ContainSubstring("cloudInitExitCode=$?"))
		Expect(cseCmd).To(ContainSubstring("REPO_DEPOT_ENDPOINT="))
		Expect(cseCmd).To(ContainSubstring("CSE_CONFIG_CHRONY_FILEPATH=\"/opt/azure/containers/provision_configs_chrony.sh\""))
	})

	It("should pass pre-provision mode to the main CSE", func() {
		baseConfig.PreProvisionOnly = true

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).To(ContainSubstring("PRE_PROVISION_ONLY=\"true\""))
		Expect(cseCmd).NotTo(ContainSubstring("PRE_PROVISION_ONLY=\"true\" REPO_DEPOT_ENDPOINT="))
	})

	It("should handle configuration with custom kubelet config", func() {
		baseConfig.KubeletConfig = map[string]string{
			"--max-pods":                "110",
			"--pod-max-pids":            "-1",
			"--image-gc-high-threshold": "85",
		}

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars, err := getDecodedVarsFromCseCmd([]byte(cseCmd))
		Expect(err).NotTo(HaveOccurred())
		Expect(vars).To(HaveKey("KUBELET_FLAGS"))
		Expect(vars["KUBELET_FLAGS"]).To(Equal("--image-gc-high-threshold=85 --max-pods=110 --pod-max-pids=-1"))
	})

	It("should handle different distros", func() {
		distros := []datamodel.Distro{
			datamodel.AKSUbuntuContainerd2204Gen2,
			datamodel.AKSCBLMarinerV2Gen2,
			datamodel.AKSAzureLinuxV2Gen2,
		}

		for _, distro := range distros {
			config, err := deepcopy.Anything(baseConfig)
			Expect(err).To(BeNil())
			typedConfig, ok := config.(*datamodel.NodeBootstrappingConfiguration)
			Expect(ok).To(BeTrue())
			typedConfig.AgentPoolProfile.Distro = distro

			cseCmd := templateGenerator.getLinuxNodeCSECommand(typedConfig)

			Expect(cseCmd).NotTo(BeEmpty())
			Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

			vars, decodeErr := getDecodedVarsFromCseCmd([]byte(cseCmd))
			Expect(decodeErr).NotTo(HaveOccurred())
			Expect(vars).To(HaveKeyWithValue("CSE_HELPERS_FILEPATH", "/opt/azure/containers/provision_source.sh"))
			Expect(vars).To(HaveKeyWithValue("CSE_DISTRO_HELPERS_FILEPATH", "/opt/azure/containers/provision_source_distro.sh"))
			Expect(vars).To(HaveKeyWithValue("CSE_DISTRO_INSTALL_FILEPATH", "/opt/azure/containers/provision_installs_distro.sh"))
		}
	})

	It("should handle GPU configuration", func() {
		baseConfig.EnableNvidia = true
		baseConfig.ConfigGPUDriverIfNeeded = true
		baseConfig.AgentPoolProfile.VMSize = "Standard_NC6s_v3"

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("GPU_NODE", "true"))
		Expect(vars).To(HaveKeyWithValue("CONFIG_GPU_DRIVER_IF_NEEDED", "true"))
		Expect(vars).To(HaveKeyWithValue("GPU_DRIVER_TYPE", "cuda-lts"))
	})

	It("should handle custom cloud environment", func() {
		baseConfig.ContainerService.Properties.CustomCloudEnv = &datamodel.CustomCloudEnv{
			Name:                    "akscustom",
			ResourceManagerEndpoint: "https://management.azure.fakecustomcloud/",
		}

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("IS_CUSTOM_CLOUD", "true"))
		Expect(vars).To(HaveKeyWithValue("TARGET_ENVIRONMENT", "akscustom"))
		Expect(strings.TrimSpace(vars["TARGET_CLOUD"])).To(Equal("AzureStackCloud"))
		Expect(vars["CUSTOM_ENV_JSON"]).NotTo(BeEmpty())
	})

	It("should omit TLS bootstrap token from classic Linux pre-provision CSE only", func() {
		const bootstrapToken = "07401b.f395accd246ae52d"

		render := func(preProvisionOnly bool) (string, map[string]string) {
			config, err := deepcopy.Anything(baseConfig)
			Expect(err).NotTo(HaveOccurred())
			typedConfig, ok := config.(*datamodel.NodeBootstrappingConfiguration)
			Expect(ok).To(BeTrue())
			typedConfig.KubeletClientTLSBootstrapToken = to.StringPtr(bootstrapToken)
			typedConfig.PreProvisionOnly = preProvisionOnly

			cseCmd := templateGenerator.getLinuxNodeCSECommand(typedConfig)

			Expect(cseCmd).NotTo(BeEmpty())
			Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())
			Expect(*typedConfig.KubeletClientTLSBootstrapToken).To(Equal(bootstrapToken))
			return cseCmd, decodeCSEVars(cseCmd)
		}

		// Direct ANC/AKSNodeConfig JSON serialization bypasses the template getter and
		// remains a separate Linux follow-up.
		bakeCSE, bakeVars := render(true)
		provisionCSE, provisionVars := render(false)
		Expect(bakeCSE).NotTo(ContainSubstring(bootstrapToken))
		Expect(bakeVars).To(HaveKeyWithValue("TLS_BOOTSTRAP_TOKEN", ""))
		Expect(provisionCSE).To(ContainSubstring(bootstrapToken))
		Expect(provisionVars).To(HaveKeyWithValue("TLS_BOOTSTRAP_TOKEN", bootstrapToken))
	})

	It("should handle secure TLS bootstrapping configuration", func() {
		baseConfig.SecureTLSBootstrappingConfig = &datamodel.SecureTLSBootstrappingConfig{
			Enabled:                   true,
			AADResource:               "custom-resource",
			UserAssignedIdentityID:    "user-assigned-identity-id",
			CustomClientDownloadURL:   "custom-client-download-url",
			ValidateKubeconfigTimeout: "custom-validate-kubeconfig-timeout",
			GetAccessTokenTimeout:     "custom-get-access-token-timeout",
			GetInstanceDataTimeout:    "custom-get-instance-data-timeout",
			GetNonceTimeout:           "custom-get-nonce-timeout",
			GetAttestedDataTimeout:    "custom-get-attested-data-timeout",
			GetCredentialTimeout:      "custom-get-credential-timeout",
		}

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("ENABLE_SECURE_TLS_BOOTSTRAPPING", "true"))
		Expect(vars).To(HaveKeyWithValue("SECURE_TLS_BOOTSTRAPPING_AAD_RESOURCE", "custom-resource"))
		Expect(vars).To(HaveKeyWithValue("SECURE_TLS_BOOTSTRAPPING_USER_ASSIGNED_IDENTITY_ID", "user-assigned-identity-id"))
		Expect(vars).To(HaveKeyWithValue("SECURE_TLS_BOOTSTRAPPING_VALIDATE_KUBECONFIG_TIMEOUT", "custom-validate-kubeconfig-timeout"))
		Expect(vars).To(HaveKeyWithValue("SECURE_TLS_BOOTSTRAPPING_GET_ACCESS_TOKEN_TIMEOUT", "custom-get-access-token-timeout"))
		Expect(vars).To(HaveKeyWithValue("SECURE_TLS_BOOTSTRAPPING_GET_INSTANCE_DATA_TIMEOUT", "custom-get-instance-data-timeout"))
		Expect(vars).To(HaveKeyWithValue("SECURE_TLS_BOOTSTRAPPING_GET_NONCE_TIMEOUT", "custom-get-nonce-timeout"))
		Expect(vars).To(HaveKeyWithValue("SECURE_TLS_BOOTSTRAPPING_GET_ATTESTED_DATA_TIMEOUT", "custom-get-attested-data-timeout"))
		Expect(vars).To(HaveKeyWithValue("SECURE_TLS_BOOTSTRAPPING_GET_CREDENTIAL_TIMEOUT", "custom-get-credential-timeout"))
		Expect(vars).To(HaveKeyWithValue("CUSTOM_SECURE_TLS_BOOTSTRAPPING_CLIENT_DOWNLOAD_URL", "custom-client-download-url"))
	})

	It("should handle kubelet serving certificate rotation", func() {
		baseConfig.KubeletConfig["--rotate-server-certificates"] = "true"

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("ENABLE_KUBELET_SERVING_CERTIFICATE_ROTATION", "true"))
		Expect(vars["KUBELET_FLAGS"]).To(ContainSubstring("--rotate-server-certificates=true"))
	})

	It("should handle outbound type blocked configuration", func() {
		baseConfig.OutboundType = datamodel.OutboundTypeBlock

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("BLOCK_OUTBOUND_NETWORK", "true"))
		Expect(vars["OUTBOUND_COMMAND"]).To(BeEmpty())
	})

	It("should probe mcr.microsoft.com in the outbound check for public cloud", func() {
		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		vars := decodeCSEVars(cseCmd)
		Expect(vars["OUTBOUND_COMMAND"]).To(Equal("curl -v --insecure --proxy-insecure https://mcr.microsoft.com/v2/"))
	})

	It("should probe mcr.azure.cn in the outbound check for Azure China", func() {
		cloudSpec := *baseConfig.CloudSpecConfig
		cloudSpec.CloudName = datamodel.AzureChinaCloud
		baseConfig.CloudSpecConfig = &cloudSpec

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		vars := decodeCSEVars(cseCmd)
		Expect(vars["OUTBOUND_COMMAND"]).To(Equal("curl -v --insecure --proxy-insecure https://mcr.azure.cn/v2/"))
	})

	It("should handle private egress configuration", func() {
		baseConfig.ContainerService.Properties.SecurityProfile = &datamodel.SecurityProfile{
			PrivateEgress: &datamodel.PrivateEgress{
				Enabled:      true,
				ProxyAddress: "https://test-proxy.com",
			},
		}

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("PRIVATE_EGRESS_PROXY_ADDRESS", "https://test-proxy.com"))
	})

	It("should handle IMDS restriction configuration", func() {
		baseConfig.EnableIMDSRestriction = true
		baseConfig.InsertIMDSRestrictionRuleToMangleTable = true

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("ENABLE_IMDS_RESTRICTION", "true"))
		Expect(vars).To(HaveKeyWithValue("INSERT_IMDS_RESTRICTION_RULE_TO_MANGLE_TABLE", "true"))
	})

	It("should handle artifact streaming configuration", func() {
		baseConfig.EnableArtifactStreaming = true

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("ARTIFACT_STREAMING_ENABLED", "true"))
	})

	It("should default ENABLE_KMPP to false", func() {
		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("ENABLE_KMPP", "false"))
	})

	It("should handle KMPP configuration", func() {
		baseConfig.EnableKMPP = true

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("ENABLE_KMPP", "true"))
	})

	It("should handle custom CA trust certificates", func() {
		baseConfig.CustomCATrustConfig = &datamodel.CustomCATrustConfig{
			CustomCATrustCerts: []string{"cert1", "cert2"},
		}

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("SHOULD_CONFIGURE_CUSTOM_CA_TRUST", "true"))
		Expect(vars).To(HaveKeyWithValue("CUSTOM_CA_TRUST_COUNT", "2"))
		Expect(vars).To(HaveKeyWithValue("CUSTOM_CA_CERT_0", "cert1"))
		Expect(vars).To(HaveKeyWithValue("CUSTOM_CA_CERT_1", "cert2"))
	})

	It("should handle custom Linux OS config", func() {
		netCoreSomaxconn := int32(16384)
		baseConfig.ContainerService.Properties.AgentPoolProfiles[0].CustomLinuxOSConfig = &datamodel.CustomLinuxOSConfig{
			Sysctls: &datamodel.SysctlConfig{
				NetCoreSomaxconn: &netCoreSomaxconn,
			},
			TransparentHugePageEnabled: "never",
		}

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("SHOULD_CONFIG_TRANSPARENT_HUGE_PAGE", "true"))
		Expect(vars).To(HaveKeyWithValue("THP_ENABLED", "never"))
		sysctlContentEncoded := vars["SYSCTL_CONTENT"]
		Expect(sysctlContentEncoded).NotTo(BeEmpty())
		decodedSysctl, decodeErr := base64.StdEncoding.DecodeString(sysctlContentEncoded)
		Expect(decodeErr).NotTo(HaveOccurred())
		Expect(string(decodedSysctl)).To(ContainSubstring("net.core.somaxconn"))
	})

	It("should handle SSH configuration", func() {
		baseConfig.SSHStatus = datamodel.SSHOff

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("DISABLE_SSH", "true"))
		Expect(vars).To(HaveKeyWithValue("DISABLE_PUBKEY_AUTH", "false"))
	})

	It("should set CUSTOM_DATA_ONLY_PROVISIONING", func() {
		baseConfig.CustomDataOnlyProvisioning = true

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("CUSTOM_DATA_ONLY_PROVISIONING", "true"))
	})

	It("should handle FIPS enabled configuration", func() {
		baseConfig.FIPSEnabled = true

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("NEEDS_CGROUPV2", "true"))
	})

	It("should set NEEDS_CGROUPV2 for CustomizedImage with AzureLinux OSSKU", func() {
		config, err := deepcopy.Anything(baseConfig)
		Expect(err).To(BeNil())
		typedConfig, ok := config.(*datamodel.NodeBootstrappingConfiguration)
		Expect(ok).To(BeTrue())
		typedConfig.AgentPoolProfile.Distro = datamodel.CustomizedImage
		typedConfig.OSSKU = datamodel.OSSKUAzureLinux

		cseCmd := templateGenerator.getLinuxNodeCSECommand(typedConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("NEEDS_CGROUPV2", "true"))
	})

	It("should set NEEDS_CGROUPV2 for CustomizedImage with Flatcar OSSKU", func() {
		config, err := deepcopy.Anything(baseConfig)
		Expect(err).To(BeNil())
		typedConfig, ok := config.(*datamodel.NodeBootstrappingConfiguration)
		Expect(ok).To(BeTrue())
		typedConfig.AgentPoolProfile.Distro = datamodel.CustomizedImage
		typedConfig.OSSKU = datamodel.OSSKUFlatcar

		cseCmd := templateGenerator.getLinuxNodeCSECommand(typedConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("NEEDS_CGROUPV2", "true"))
	})

	It("should set NEEDS_CGROUPV2 for CustomizedImageTrustedLaunch with AzureContainerLinux OSSKU", func() {
		config, err := deepcopy.Anything(baseConfig)
		Expect(err).To(BeNil())
		typedConfig, ok := config.(*datamodel.NodeBootstrappingConfiguration)
		Expect(ok).To(BeTrue())
		typedConfig.AgentPoolProfile.Distro = datamodel.CustomizedImageTrustedLaunch
		typedConfig.OSSKU = datamodel.OSSKUAzureContainerLinux

		cseCmd := templateGenerator.getLinuxNodeCSECommand(typedConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("NEEDS_CGROUPV2", "true"))
	})

	It("should panic when template processing fails", func() {
		// Create invalid config that will cause template processing to fail
		invalidConfig := &datamodel.NodeBootstrappingConfiguration{
			AgentPoolProfile: nil, // This should cause an error
		}

		Expect(func() {
			templateGenerator.getLinuxNodeCSECommand(invalidConfig)
		}).To(Panic())
	})

	It("should handle credential provider configuration", func() {
		if baseConfig.K8sComponents == nil {
			baseConfig.K8sComponents = &datamodel.K8sComponents{}
		}
		baseConfig.K8sComponents.LinuxCredentialProviderURL = "https://example.com/provider.tar.gz"
		baseConfig.KubeletConfig["--image-credential-provider-config"] = "/var/lib/kubelet/credential-provider-config.yaml"
		baseConfig.KubeletConfig["--image-credential-provider-bin-dir"] = "/var/lib/kubelet/credential-provider"

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("CREDENTIAL_PROVIDER_DOWNLOAD_URL", "https://example.com/provider.tar.gz"))
		Expect(vars["KUBELET_FLAGS"]).To(ContainSubstring("--image-credential-provider-config=/var/lib/kubelet/credential-provider-config.yaml"))
		Expect(vars["KUBELET_FLAGS"]).To(ContainSubstring("--image-credential-provider-bin-dir=/var/lib/kubelet/credential-provider"))
	})

	It("should handle multiple kubernetes versions", func() {
		versions := []string{"1.28.0", "1.29.0", "1.30.0"}

		for _, version := range versions {
			config, err := deepcopy.Anything(baseConfig)
			Expect(err).To(BeNil())
			typedConfig, ok := config.(*datamodel.NodeBootstrappingConfiguration)
			Expect(ok).To(BeTrue())
			typedConfig.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion = version

			cseCmd := templateGenerator.getLinuxNodeCSECommand(typedConfig)

			Expect(cseCmd).NotTo(BeEmpty())
			Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

			vars := decodeCSEVars(cseCmd)
			Expect(vars).To(HaveKeyWithValue("KUBERNETES_VERSION", version))
		}
	})

	It("should handle MIG GPU configuration", func() {
		baseConfig.GPUInstanceProfile = "MIG7g"
		baseConfig.MigStrategy = "Single"
		baseConfig.ConfigGPUDriverIfNeeded = true
		baseConfig.EnableNvidia = true
		baseConfig.AgentPoolProfile.VMSize = "Standard_ND96asr_v4"

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("GPU_NODE", "true"))
		Expect(vars).To(HaveKeyWithValue("CONFIG_GPU_DRIVER_IF_NEEDED", "true"))
		Expect(vars).To(HaveKeyWithValue("MIG_NODE", "true"))
		Expect(vars).To(HaveKeyWithValue("GPU_INSTANCE_PROFILE", "MIG7g"))
		Expect(vars).To(HaveKeyWithValue("NVIDIA_MIG_PROFILE_LAYOUT", ""))
		Expect(vars).To(HaveKeyWithValue("NVIDIA_MIG_STRATEGY", "Single"))
	})

	It("should enable partitioning for a MIG profile layout", func() {
		baseConfig.MIGProfileLayout = []string{"MIG3g", "MIG2g", "MIG1g", "MIG1g"}

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("NVIDIA_MIG_PROFILE_LAYOUT", "MIG3g,MIG2g,MIG1g,MIG1g"))
		Expect(vars).To(HaveKeyWithValue("MIG_NODE", "true"))
	})

	It("should handle disable unattended upgrades", func() {
		baseConfig.DisableUnattendedUpgrades = true

		cseCmd := templateGenerator.getLinuxNodeCSECommand(baseConfig)

		Expect(cseCmd).NotTo(BeEmpty())
		Expect(strings.Contains(cseCmd, "\n")).To(BeFalse())

		vars := decodeCSEVars(cseCmd)
		Expect(vars).To(HaveKeyWithValue("ENABLE_UNATTENDED_UPGRADES", "false"))
	})
})

var _ = Describe("getLinuxNodeBootstrappingPayload", func() {
	newConfig := func(preProvisionOnly bool) *datamodel.NodeBootstrappingConfiguration {
		agentPoolProfile := &datamodel.AgentPoolProfile{
			Name:   "nodepool1",
			OSType: datamodel.Linux,
			Distro: datamodel.AKSUbuntuContainerd2204Gen2,
		}

		return &datamodel.NodeBootstrappingConfiguration{
			ContainerService: &datamodel.ContainerService{
				Location: "eastus",
				Properties: &datamodel.Properties{
					OrchestratorProfile: &datamodel.OrchestratorProfile{
						OrchestratorVersion: "1.29.0",
						OrchestratorType:    datamodel.Kubernetes,
						KubernetesConfig: &datamodel.KubernetesConfig{
							ContainerRuntimeConfig: map[string]string{},
						},
					},
					HostedMasterProfile: &datamodel.HostedMasterProfile{
						FQDN: "test-cluster.hcp.eastus.azmk8s.io",
					},
					AgentPoolProfiles: []*datamodel.AgentPoolProfile{agentPoolProfile},
				},
			},
			AgentPoolProfile:          agentPoolProfile,
			CloudSpecConfig:           datamodel.AzurePublicCloudSpecForTest,
			K8sComponents:             &datamodel.K8sComponents{},
			KubeletConfig:             map[string]string{},
			EnableScriptlessNBCCSECmd: true,
			PreProvisionOnly:          preProvisionOnly,
		}
	}

	It("should deliver only AKSNodeConfig for Phase 3 through custom data or CSE", func() {
		for _, distro := range []datamodel.Distro{
			datamodel.AKSUbuntuContainerd2204Gen2,
			datamodel.AKSAzureLinuxV3Gen2,
			datamodel.AKSFlatcarGen2,
			datamodel.AKSACLGen2TL,
		} {
			for _, delivery := range []struct {
				cse       bool
				telemetry bool
			}{{}, {telemetry: true}, {cse: true}, {cse: true, telemetry: true}} {
				By(fmt.Sprintf("distro=%s CSE delivery=%t telemetry=%t", distro, delivery.cse, delivery.telemetry))
				config := newConfig(false)
				config.AgentPoolProfile.Distro = distro
				config.EnableScriptlessAKSNodeConfig = true
				config.EnableScriptlessProvisioningModeTelemetry = delivery.telemetry
				config.EnableScriptlessNBCCSECmd = false
				config.ScriptlessCSEProvisionMode = delivery.cse
				config.AKSNodeConfigJSON = `{
					"version":"v1",
					"kubernetes_version":"1.34.0",
					"cluster_config":{"location":"usnat"},
					"custom_cloud_config":{"custom_cloud_env_name":"akscustom","repo_depot_endpoint":"https://repo"}
				}`
				config.EnabledFeatures = map[string]string{"ENABLE_PROVISIONING_HOTFIX": "true"}
				generator := InitializeTemplateGenerator()

				payload, err := base64.StdEncoding.DecodeString(generator.getLinuxNodeBootstrappingPayload(config))
				Expect(err).NotTo(HaveOccurred())
				Expect(string(payload)).NotTo(ContainSubstring(aksNbcCmdFilepath))
				Expect(string(payload)).To(ContainSubstring(aksNodeCustomDataFilepath))
				Expect(string(payload)).To(ContainSubstring(enabledFeaturesFilepath))
				if config.IsFlatcar() || config.IsACL() {
					Expect(json.Valid(payload)).To(BeTrue())
				}

				cmd := generator.getNodeBootstrappingCmd(config)
				provisioningPayload := string(payload)
				if delivery.cse {
					Expect(string(payload)).NotTo(ContainSubstring(aksNodeConfigFilepath))
					prefix, suffix, ok := strings.Cut(cseScriptlessPhase2Template, "%s")
					Expect(ok).To(BeTrue())
					Expect(cmd).To(HavePrefix(prefix))
					Expect(cmd).To(HaveSuffix(suffix))
					blob := strings.TrimSuffix(strings.TrimPrefix(cmd, prefix), suffix)
					compressed, decodeErr := base64.StdEncoding.DecodeString(blob)
					Expect(decodeErr).NotTo(HaveOccurred())
					decoded, decompressErr := getGzipDecodedValue(compressed)
					Expect(decompressErr).NotTo(HaveOccurred())
					provisioningPayload = string(decoded)
				} else {
					Expect(cmd).To(Equal("/opt/azure/containers/aks-node-controller provision-wait"))
				}
				Expect(provisioningPayload).To(ContainSubstring(aksNodeConfigFilepath))
				Expect(provisioningPayload).NotTo(ContainSubstring("/opt/azure/containers/init-aks-cloud.env"))
				mode := ""
				if delivery.telemetry {
					mode = "phase3"
				}
				annotated, err := withProvisioningMode(config.AKSNodeConfigJSON, mode)
				Expect(err).NotTo(HaveOccurred())
				Expect(provisioningPayload).To(ContainSubstring(getBase64EncodedGzippedCustomScriptFromStr(annotated)))
				Expect(provisioningPayload).NotTo(ContainSubstring(aksNbcCmdFilepath))
				Expect(provisioningPayload).NotTo(ContainSubstring("--nbc-cmd"))
			}
		}
	})

	It("should keep Phase 3 config-only when its payload exceeds the custom data limit", func() {
		config := newConfig(false)
		config.EnableScriptlessAKSNodeConfig = true
		// Incompressible content ensures this actually crosses the encoded size limit.
		data := make([]byte, MaxCustomDataLength)
		_, err := rand.Read(data)
		Expect(err).NotTo(HaveOccurred())
		config.AKSNodeConfigJSON = fmt.Sprintf(`{"version":"v1","data":"%s"}`, base64.StdEncoding.EncodeToString(data))
		generator := InitializeTemplateGenerator()
		Expect(len(base64.StdEncoding.EncodeToString([]byte(generator.getScriptlessNBCCmd(config))))).To(BeNumerically(">=", MaxCustomDataLength))

		payload := generator.getLinuxNodeBootstrappingPayload(config)
		Expect(config.ScriptlessCSEProvisionMode).To(BeTrue())
		Expect(len(payload)).To(BeNumerically("<", MaxCustomDataLength))
		decodedPayload, err := base64.StdEncoding.DecodeString(payload)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(decodedPayload)).NotTo(ContainSubstring(aksNbcCmdFilepath))
		Expect(string(decodedPayload)).NotTo(ContainSubstring(aksNodeConfigFilepath))

		cmd := generator.getNodeBootstrappingCmd(config)
		prefix, suffix, ok := strings.Cut(cseScriptlessPhase2Template, "%s")
		Expect(ok).To(BeTrue())
		Expect(cmd).To(HavePrefix(prefix))
		Expect(cmd).To(HaveSuffix(suffix))
		blob := strings.TrimSuffix(strings.TrimPrefix(cmd, prefix), suffix)
		compressed, err := base64.StdEncoding.DecodeString(blob)
		Expect(err).NotTo(HaveOccurred())
		decoded, err := getGzipDecodedValue(compressed)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(decoded)).To(ContainSubstring(getBase64EncodedGzippedCustomScriptFromStr(config.AKSNodeConfigJSON)))
		Expect(string(decoded)).NotTo(ContainSubstring(aksNbcCmdFilepath))
		Expect(string(decoded)).NotTo(ContainSubstring("--nbc-cmd"))
	})

	It("should persist nodecustomdata in the scriptless NBC boothook", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newConfig(false)

		payload := templateGenerator.getScriptlessBoothook(config)
		decodedPayload, err := base64.StdEncoding.DecodeString(payload)
		Expect(err).NotTo(HaveOccurred())

		renderConfig := *config
		renderConfig.EnableScriptlessCSECmd = true
		nodeCustomData := templateGenerator.getLinuxNodeCustomData(&renderConfig)
		encodedNodeCustomData := getBase64EncodedGzippedCustomScriptFromStr(nodeCustomData)

		Expect(string(decodedPayload)).To(ContainSubstring(aksNodeCustomDataFilepath))
		Expect(string(decodedPayload)).To(ContainSubstring(encodedNodeCustomData))
		Expect(string(decodedPayload)).To(ContainSubstring("/opt/azure/containers/provision_preload.sh"))
	})

	It("should place the hotfix marker after file writes and before starting aks-node-controller", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newConfig(false)
		config.EnabledFeatures = map[string]string{"ENABLE_PROVISIONING_HOTFIX": "true"}

		payload := templateGenerator.getScriptlessBoothook(config)
		decodedPayload, err := base64.StdEncoding.DecodeString(payload)
		Expect(err).NotTo(HaveOccurred())

		rendered := string(decodedPayload)
		// LastIndex, not Index: each path appears twice per write (the redirect line and the
		// trailing chmod), so Index would point at the start of a write and leave the encoded
		// payload between the two occurrences outside the assertion.
		lastFileWrite := strings.LastIndex(rendered, aksNbcCmdFilepath)
		hotfixMarker := strings.Index(rendered, "#hotfix-marker")
		controllerStart := strings.Index(rendered, `logger -t aks-boothook "launching aks-node-controller`)

		Expect(lastFileWrite).To(BeNumerically(">=", 0))
		Expect(hotfixMarker).To(BeNumerically(">", lastFileWrite))
		Expect(controllerStart).To(BeNumerically(">", hotfixMarker))
	})

	It("should embed the encoded AKSNodeConfig in the scriptless NBC boothook when provided", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newConfig(false)
		config.AKSNodeConfigJSON = `{"foo":"bar"}`

		payload := templateGenerator.getScriptlessNBCCmd(config)

		encodedAKSNodeConfig := getBase64EncodedGzippedCustomScriptFromStr(config.AKSNodeConfigJSON)

		Expect(payload).To(ContainSubstring(aksNodeConfigFilepath))
		Expect(payload).To(ContainSubstring(encodedAKSNodeConfig))
	})

	It("should not embed an AKSNodeConfig file entry in the scriptless NBC boothook when not provided", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newConfig(false)
		config.AKSNodeConfigJSON = ""

		payload := templateGenerator.getScriptlessBoothook(config)
		decodedPayload, err := base64.StdEncoding.DecodeString(payload)
		Expect(err).NotTo(HaveOccurred())

		Expect(string(decodedPayload)).NotTo(ContainSubstring(">" + aksNodeConfigFilepath + "\n"))
	})

	It("should not embed a hotfix JSON file entry when the parts FS does not ship one", func() {
		if _, err := parts.Templates.ReadFile(hotfixJSONFile); err == nil {
			Skip("parts FS ships " + hotfixJSONFile + " on this branch; this case is covered by the 'should embed' test below")
		}

		templateGenerator := InitializeTemplateGenerator()
		config := newConfig(false)

		payload := templateGenerator.getScriptlessBoothook(config)
		decodedPayload, err := base64.StdEncoding.DecodeString(payload)
		Expect(err).NotTo(HaveOccurred())

		Expect(string(decodedPayload)).NotTo(ContainSubstring(aksHotfixJSONFilepath))
	})

	It("should embed a hotfix JSON file entry when the parts FS ships one", func() {
		b, err := parts.Templates.ReadFile(hotfixJSONFile)
		if err != nil {
			Skip("parts FS does not ship " + hotfixJSONFile + " on this branch")
		}

		templateGenerator := InitializeTemplateGenerator()
		config := newConfig(false)

		payload := templateGenerator.getScriptlessBoothook(config)
		decodedPayload, decodeErr := base64.StdEncoding.DecodeString(payload)
		Expect(decodeErr).NotTo(HaveOccurred())

		encodedHotfixJSON := getBase64EncodedGzippedCustomScriptFromStr(string(b))
		Expect(string(decodedPayload)).To(ContainSubstring(aksHotfixJSONFilepath))
		Expect(string(decodedPayload)).To(ContainSubstring(encodedHotfixJSON))
	})

	It("should embed the enabled_features file in the scriptless NBC boothook when EnabledFeatures is set", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newConfig(false)
		config.EnabledFeatures = map[string]string{"ENABLE_PROVISIONING_HOTFIX": "true"}

		payload := templateGenerator.getScriptlessBoothook(config)
		decodedPayload, err := base64.StdEncoding.DecodeString(payload)
		Expect(err).NotTo(HaveOccurred())

		encodedEnabledFeatures := getBase64EncodedGzippedCustomScriptFromStr("ENABLE_PROVISIONING_HOTFIX=true\n")
		Expect(string(decodedPayload)).To(ContainSubstring(enabledFeaturesFilepath))
		Expect(string(decodedPayload)).To(ContainSubstring(encodedEnabledFeatures))
	})

	It("should render multiple enabled features as sorted KEY=VALUE lines", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newConfig(false)
		config.EnabledFeatures = map[string]string{"ZED_FEATURE": "1", "ENABLE_PROVISIONING_HOTFIX": "true"}

		payload := templateGenerator.getScriptlessBoothook(config)
		decodedPayload, err := base64.StdEncoding.DecodeString(payload)
		Expect(err).NotTo(HaveOccurred())

		// Keys must be sorted so the rendered file (and thus custom data) is deterministic.
		encodedSorted := getBase64EncodedGzippedCustomScriptFromStr("ENABLE_PROVISIONING_HOTFIX=true\nZED_FEATURE=1\n")
		Expect(string(decodedPayload)).To(ContainSubstring(encodedSorted))
	})

	It("should not embed the enabled_features file in the scriptless NBC boothook when EnabledFeatures is empty", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newConfig(false)
		config.EnabledFeatures = map[string]string{}

		payload := templateGenerator.getScriptlessBoothook(config)
		decodedPayload, err := base64.StdEncoding.DecodeString(payload)
		Expect(err).NotTo(HaveOccurred())

		Expect(string(decodedPayload)).NotTo(ContainSubstring(enabledFeaturesFilepath))
	})

	It("should not embed the enabled_features file when EnabledFeatures has only invalid keys", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newConfig(false)
		// Keys the wrapper would reject (leading digit, dash, empty) must not produce a file,
		// preserving the byte-identical-when-no-usable-toggle guarantee.
		config.EnabledFeatures = map[string]string{"1BAD": "x", "has-dash": "y", "": "z"}

		payload := templateGenerator.getScriptlessBoothook(config)
		decodedPayload, err := base64.StdEncoding.DecodeString(payload)
		Expect(err).NotTo(HaveOccurred())

		Expect(string(decodedPayload)).NotTo(ContainSubstring(enabledFeaturesFilepath))
	})

	It("should drop enabled_features entries whose value contains a newline", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newConfig(false)
		// A newline in a value could inject a spurious KEY=VALUE line; such entries are dropped.
		// The lone tainted entry yields no file; a clean entry alongside it survives.
		config.EnabledFeatures = map[string]string{"INJECT": "true\nEVIL=1"}
		payload := templateGenerator.getScriptlessBoothook(config)
		decodedPayload, err := base64.StdEncoding.DecodeString(payload)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(decodedPayload)).NotTo(ContainSubstring(enabledFeaturesFilepath))

		config.EnabledFeatures = map[string]string{"INJECT": "x\nEVIL=1", "GOOD_KEY": "1"}
		payload = templateGenerator.getScriptlessBoothook(config)
		decodedPayload, err = base64.StdEncoding.DecodeString(payload)
		Expect(err).NotTo(HaveOccurred())
		encodedClean := getBase64EncodedGzippedCustomScriptFromStr("GOOD_KEY=1\n")
		Expect(string(decodedPayload)).To(ContainSubstring(encodedClean))
	})

	It("should render valid ignition JSON with the encoded files for scriptless ACL custom data", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newConfig(false)
		config.AKSNodeConfigJSON = `{"foo":"bar"}`

		// getScriptlessNBCCustomData's ignition branch is gated on IsFlatcar()/IsACL();
		// use an ACL distro so we exercise the ignition path without a flatcar fixture.
		config.AgentPoolProfile.Distro = datamodel.AKSACLGen2TL
		Expect(config.IsACL()).To(BeTrue())

		payload := templateGenerator.getScriptlessBoothook(config)
		decodedPayload, err := base64.StdEncoding.DecodeString(payload)
		Expect(err).NotTo(HaveOccurred())

		var ignition map[string]any
		Expect(json.Unmarshal(decodedPayload, &ignition)).To(Succeed())

		storage, ok := ignition["storage"].(map[string]any)
		Expect(ok).To(BeTrue())

		files, ok := storage["files"].([]any)
		Expect(ok).To(BeTrue())
		expectedCount := 3
		foundHotfix := false
		for _, f := range files {
			if file, ok := f.(map[string]any); ok {
				if path, ok := file["path"].(string); ok && path == aksHotfixJSONFilepath {
					foundHotfix = true
					break
				}
			}
		}
		if foundHotfix {
			expectedCount++
		}
		Expect(len(files)).To(Equal(expectedCount)) // NBC, custom data, config (and optional hotfix)
		Expect(string(decodedPayload)).NotTo(ContainSubstring("/opt/azure/containers/init-aks-cloud.env"))

		payload = templateGenerator.getScriptlessNBCCmd(config)

		encodedAKSNodeConfig := getBase64EncodedGzippedCustomScriptFromStr(config.AKSNodeConfigJSON)
		Expect(payload).To(ContainSubstring(aksNodeConfigFilepath))
		Expect(payload).To(ContainSubstring(encodedAKSNodeConfig))
	})

	It("should render initAKSCloud file in scriptless custom data for default cloud with Ubuntu", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newConfig(false)
		config.ContainerService.Properties.CustomCloudEnv = &datamodel.CustomCloudEnv{
			Name: "akscustom",
		}

		renderConfig := *config
		renderConfig.EnableScriptlessCSECmd = true
		nodeCustomData := templateGenerator.getLinuxNodeCustomData(&renderConfig)

		Expect(nodeCustomData).To(ContainSubstring(initAKSCloudFilepath))
		Expect(nodeCustomData).To(ContainSubstring("permissions: \"0744\""))
		Expect(nodeCustomData).To(ContainSubstring("encoding: gzip"))
	})

	It("should render initAKSCloud file in scriptless custom data for default cloud with AzureLinux", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newConfig(false)
		config.ContainerService.Properties.CustomCloudEnv = &datamodel.CustomCloudEnv{
			Name: "akscustom",
		}
		config.AgentPoolProfile.Distro = datamodel.AKSAzureLinuxV2

		renderConfig := *config
		renderConfig.EnableScriptlessCSECmd = true
		nodeCustomData := templateGenerator.getLinuxNodeCustomData(&renderConfig)

		Expect(nodeCustomData).To(ContainSubstring(initAKSCloudFilepath))
		Expect(nodeCustomData).To(ContainSubstring("permissions: \"0744\""))
		Expect(nodeCustomData).To(ContainSubstring("encoding: gzip"))
	})

	It("should render initAKSCloud file in scriptless custom data for USSecCloud with Ubuntu", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newConfig(false)
		config.ContainerService.Properties.CustomCloudEnv = &datamodel.CustomCloudEnv{
			Name: "akscustom",
		}
		config.ContainerService.Location = "usseceast"

		renderConfig := *config
		renderConfig.EnableScriptlessCSECmd = true
		nodeCustomData := templateGenerator.getLinuxNodeCustomData(&renderConfig)

		Expect(nodeCustomData).To(ContainSubstring(initAKSCloudFilepath))
		Expect(nodeCustomData).To(ContainSubstring("permissions: \"0744\""))
		Expect(nodeCustomData).To(ContainSubstring("encoding: gzip"))
	})

	It("should render initAKSCloud file in scriptless custom data for USSecCloud with AzureLinux", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newConfig(false)
		config.ContainerService.Properties.CustomCloudEnv = &datamodel.CustomCloudEnv{
			Name: "akscustom",
		}
		config.ContainerService.Location = "usseceast"
		config.AgentPoolProfile.Distro = datamodel.AKSAzureLinuxV2

		renderConfig := *config
		renderConfig.EnableScriptlessCSECmd = true
		nodeCustomData := templateGenerator.getLinuxNodeCustomData(&renderConfig)

		Expect(nodeCustomData).To(ContainSubstring(initAKSCloudFilepath))
		Expect(nodeCustomData).To(ContainSubstring("permissions: \"0744\""))
		Expect(nodeCustomData).To(ContainSubstring("encoding: gzip"))
	})

	It("should drop only the scriptless initAKSCloud copy when the VHD has the script", func() {
		released, err := parts.Templates.ReadFile(kubernetesNodeCustomDataYaml)
		Expect(err).NotTo(HaveOccurred())
		template := string(released)
		// An init-aks-cloud.sh hotfix adds the traditional entry, which ignores VHDHasInitAKSCloudScript, to the
		// scriptless section (hotfix/hotfix_generate.py). Hotfix branches already have it, so compare counts.
		blockStart := strings.Index(template, "{{if IsAKSCustomCloud}}\n- path: {{GetInitAKSCloudFilepath}}")
		Expect(blockStart).To(BeNumerically(">=", 0))
		block := template[blockStart:]
		block = block[:strings.Index(block, "{{end}}\n")+len("{{end}}\n")]
		scriptlessStart := strings.Index(template, "{{if EnableScriptlessCSECmd}}\n")
		Expect(scriptlessStart).To(BeNumerically(">=", 0))
		scriptlessStart += len("{{if EnableScriptlessCSECmd}}\n")
		hotfixed := template[:scriptlessStart] + block + template[scriptlessStart:]

		initAKSCloudEntries := func(tmpl string, scriptless, vhdHasScript bool) []string {
			config := newConfig(false)
			config.ContainerService.Properties.CustomCloudEnv = &datamodel.CustomCloudEnv{
				Name: "akscustom",
			}
			config.EnableScriptlessCSECmd = scriptless
			config.VHDHasInitAKSCloudScript = vhdHasScript
			rendered, err := RenderLinuxNodeCustomDataTemplate([]byte(tmpl), config)
			Expect(err).NotTo(HaveOccurred())
			var payload struct {
				WriteFiles []struct {
					Path    string `yaml:"path"`
					Content string `yaml:"content"`
				} `yaml:"write_files"`
			}
			Expect(yaml.Unmarshal([]byte(rendered), &payload)).To(Succeed())
			var contents []string
			for _, file := range payload.WriteFiles {
				if file.Path == initAKSCloudFilepath {
					contents = append(contents, file.Content)
				}
			}
			return contents
		}

		for _, variant := range []string{template, hotfixed} {
			withCopy := initAKSCloudEntries(variant, true, false)
			withoutCopy := initAKSCloudEntries(variant, true, true)
			Expect(withCopy).NotTo(BeEmpty())
			Expect(withoutCopy).To(HaveLen(len(withCopy) - 1))
			for _, content := range append(withCopy, withoutCopy...) {
				Expect(content).NotTo(BeEmpty())
				Expect(content).To(Equal(withCopy[0]))
			}

			// Legacy CustomData is unchanged.
			legacy := initAKSCloudEntries(variant, false, false)
			Expect(legacy).To(HaveLen(1))
			Expect(initAKSCloudEntries(variant, false, true)).To(Equal(legacy))
		}
		Expect(initAKSCloudEntries(hotfixed, true, true)).NotTo(BeEmpty())
	})

	It("should use scriptless custom data when pre-provisioning is enabled", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newConfig(true)

		payload := templateGenerator.getLinuxNodeBootstrappingPayload(config)
		decodedPayload, err := base64.StdEncoding.DecodeString(payload)
		Expect(err).NotTo(HaveOccurred())

		Expect(string(decodedPayload)).To(ContainSubstring(aksNodeCustomDataFilepath))
	})

	It("should fall back to regular custom data when scriptless provisioning is unsupported", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newConfig(true)
		config.EnableScriptlessNBCCSECmd = false

		payload := templateGenerator.getLinuxNodeBootstrappingPayload(config)
		decodedPayload, err := base64.StdEncoding.DecodeString(payload)
		Expect(err).NotTo(HaveOccurred())

		decompressedPayload, err := getGzipDecodedValue(decodedPayload)
		Expect(err).NotTo(HaveOccurred())

		expectedCustomData := templateGenerator.getLinuxNodeCustomData(config)

		Expect(string(decompressedPayload)).To(Equal(expectedCustomData))
		var cloudConfig cloudInit
		Expect(yaml.Unmarshal(decompressedPayload, &cloudConfig)).To(Succeed())
		for _, file := range cloudConfig.WriteFiles {
			Expect(file.Path).NotTo(Equal(aksNodeCustomDataFilepath))
			Expect(file.Path).NotTo(Equal(aksNbcCmdFilepath))
		}
	})
})

var _ = Describe("getNodeBootstrappingCmd", func() {
	It("should use the provision-wait CSE command when pre-provisioning is enabled", func() {
		templateGenerator := InitializeTemplateGenerator()
		agentPoolProfile := &datamodel.AgentPoolProfile{
			Name:   "nodepool1",
			OSType: datamodel.Linux,
			Distro: datamodel.AKSUbuntuContainerd2204Gen2,
		}
		config := &datamodel.NodeBootstrappingConfiguration{
			ContainerService: &datamodel.ContainerService{
				Location: "eastus",
				Properties: &datamodel.Properties{
					OrchestratorProfile: &datamodel.OrchestratorProfile{
						OrchestratorVersion: "1.29.0",
						OrchestratorType:    datamodel.Kubernetes,
						KubernetesConfig: &datamodel.KubernetesConfig{
							ContainerRuntimeConfig: map[string]string{},
						},
					},
					HostedMasterProfile: &datamodel.HostedMasterProfile{
						FQDN: "test-cluster.hcp.eastus.azmk8s.io",
					},
					AgentPoolProfiles: []*datamodel.AgentPoolProfile{agentPoolProfile},
				},
			},
			AgentPoolProfile:          agentPoolProfile,
			CloudSpecConfig:           datamodel.AzurePublicCloudSpecForTest,
			K8sComponents:             &datamodel.K8sComponents{},
			KubeletConfig:             map[string]string{},
			EnableScriptlessNBCCSECmd: true,
			PreProvisionOnly:          true,
		}

		Expect(templateGenerator.getNodeBootstrappingCmd(config)).To(Equal("/opt/azure/containers/aks-node-controller provision-wait"))
	})

	newScriptlessCmdTestConfig := func() *datamodel.NodeBootstrappingConfiguration {
		agentPoolProfile := &datamodel.AgentPoolProfile{
			Name:   "nodepool1",
			OSType: datamodel.Linux,
			Distro: datamodel.AKSUbuntuContainerd2404Gen2,
		}
		return &datamodel.NodeBootstrappingConfiguration{
			ContainerService: &datamodel.ContainerService{
				Location: "eastus",
				Properties: &datamodel.Properties{
					OrchestratorProfile: &datamodel.OrchestratorProfile{
						OrchestratorVersion: "1.29.0",
						OrchestratorType:    datamodel.Kubernetes,
						KubernetesConfig: &datamodel.KubernetesConfig{
							ContainerRuntimeConfig: map[string]string{},
						},
					},
					HostedMasterProfile: &datamodel.HostedMasterProfile{
						FQDN: "test-cluster.hcp.eastus.azmk8s.io",
					},
					AgentPoolProfiles: []*datamodel.AgentPoolProfile{agentPoolProfile},
				},
			},
			AgentPoolProfile: agentPoolProfile,
			CloudSpecConfig:  datamodel.AzurePublicCloudSpecForTest,
			K8sComponents:    &datamodel.K8sComponents{},
			KubeletConfig:    map[string]string{},
		}
	}

	It("should use the aks-node-controller provision-wait command when scriptless phase2 is supported", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newScriptlessCmdTestConfig()
		config.EnableScriptlessNBCCSECmd = true
		config.PreProvisionOnly = false
		b := make([]byte, 87*1024)
		_, err := rand.Read(b)
		Expect(err).NotTo(HaveOccurred())
		config.CustomCATrustConfig = &datamodel.CustomCATrustConfig{
			CustomCATrustCerts: []string{string(b)},
		}
		config.AKSNodeConfigJSON = `{"foo":"bar"}`
		templateGenerator.getLinuxNodeBootstrappingPayload(config)
		cmd := templateGenerator.getNodeBootstrappingCmd(config)

		// Derive the wrapper from the template constant rather than hardcoding the command chain,
		// so adding/reordering steps in cseScriptlessPhase2Template doesn't break this spec.
		prefix, suffix, ok := strings.Cut(cseScriptlessPhase2Template, "%s")
		Expect(ok).To(BeTrue())

		// commandToExecute is run as a single shell string, so it must never span multiple lines.
		Expect(cmd).NotTo(ContainSubstring("\n"))
		Expect(cmd).To(HavePrefix(prefix))
		Expect(cmd).To(HaveSuffix(suffix))
		// whatever else the chain does, provisioning must be the last thing it waits on.
		Expect(cmd).To(HaveSuffix("/opt/azure/containers/aks-node-controller provision-wait"))

		// the blob piped into base64 -d is the scriptless boothook document itself.
		encoded := strings.TrimSuffix(strings.TrimPrefix(cmd, prefix), suffix)
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		Expect(err).NotTo(HaveOccurred())
		decodedGzip, err := getGzipDecodedValue(decoded)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(decodedGzip)).To(ContainSubstring(aksNbcCmdFilepath))
		Expect(string(decodedGzip)).To(ContainSubstring(aksNodeConfigFilepath))

		// custom data now carries the early boothook, which fetches and decrypts these
		// same CSE settings itself so provisioning can start ahead of the CSE handler.
		payload, err := base64.StdEncoding.DecodeString(templateGenerator.getNodeBootstrappingPayload(config))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(payload)).To(HavePrefix("#cloud-boothook\n"))
	})

	It("should use the regular linux CSE command when EnableScriptlessNBCCSECmd is false", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newScriptlessCmdTestConfig()
		config.EnableScriptlessNBCCSECmd = false
		config.PreProvisionOnly = false

		Expect(templateGenerator.getNodeBootstrappingCmd(config)).To(Equal(templateGenerator.getLinuxNodeCSECommand(config)))
		Expect(templateGenerator.getNodeBootstrappingCmd(config)).NotTo(Equal("/opt/azure/containers/aks-node-controller provision-wait"))

		payload, err := base64.StdEncoding.DecodeString(templateGenerator.getNodeBootstrappingPayload(config))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(payload)).NotTo(ContainSubstring("# azure-experimental-node-ready"))
		Expect(string(payload)).NotTo(ContainSubstring("experimental_skip_ready_report: true"))
	})

	It("should preserve script bytes when serializing a cloud-config archive", func() {
		for _, script := range []string{
			"#!/bin/bash\nprintf '%s\\n' 'quoted: # text'\n\ttrue\n",
			"#!/bin/bash\ncat <<'EOF'\n  indented text\n\nEOF\n\n",
			"#!/bin/bash\nprintf '%s' 'Unicode: \u0085\u2028\u2029'\n",
			"#!/bin/bash\ntrue",
		} {
			archive, err := buildCloudConfigArchive(script)
			Expect(err).NotTo(HaveOccurred())
			Expect(archive).To(HavePrefix("#cloud-config-archive\n"))
			var parts []struct {
				Type    string `yaml:"type"`
				Content string `yaml:"content"`
			}
			Expect(yaml.Unmarshal([]byte(archive), &parts)).To(Succeed())
			Expect(parts).To(HaveLen(2))
			Expect(parts[0].Type).To(Equal("text/cloud-boothook"))
			Expect(parts[0].Content).To(Equal(script))
			Expect(parts[1].Type).To(Equal("text/cloud-config"))
			Expect(parts[1].Content).To(Equal(readyReportCloudConfig))
			repeated, err := buildCloudConfigArchive(script)
			Expect(err).NotTo(HaveOccurred())
			Expect(repeated).To(Equal(archive))
		}
	})

	It("should put provisioning in CustomData and retain the CSE wait command when CustomData-only provisioning is enabled", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newScriptlessCmdTestConfig()
		config.CustomDataOnlyProvisioning = true

		payload, err := base64.StdEncoding.DecodeString(templateGenerator.getNodeBootstrappingPayload(config))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(payload)).To(HavePrefix("#cloud-config-archive\n"))
		Expect(string(payload)).To(ContainSubstring(aksNbcCmdFilepath))
		Expect(string(payload)).NotTo(ContainSubstring(enabledFeaturesFilepath))
		Expect(string(payload)).NotTo(ContainSubstring("# azure-experimental-node-ready"))
		Expect(string(payload)).NotTo(ContainSubstring("/etc/cloud/cloud.cfg.d/81_azure_skip_ready_report.cfg"))
		Expect(string(payload)).To(ContainSubstring("experimental_skip_ready_report: true"))
		Expect(string(payload)).To(ContainSubstring("/var/lib/waagent/experimental_skip_ready_report"))
		Expect(string(payload)).To(ContainSubstring("if [ -s /sys/class/dmi/id/product_uuid ]; then"))
		Expect(string(payload)).To(ContainSubstring("cat /sys/class/dmi/id/product_uuid > /var/lib/waagent/provisioned"))
		Expect(templateGenerator.getNodeBootstrappingCmd(config)).To(Equal("/opt/azure/containers/aks-node-controller provision-wait"))

		var parts []struct {
			Type    string `yaml:"type"`
			Content string `yaml:"content"`
		}
		Expect(yaml.Unmarshal(payload, &parts)).To(Succeed())
		Expect(parts).To(HaveLen(2))
		Expect(parts[0].Type).To(Equal("text/cloud-boothook"))
		Expect(parts[1].Type).To(Equal("text/cloud-config"))
		var cloudConfig struct {
			Datasource struct {
				Azure struct {
					SkipReady bool `yaml:"experimental_skip_ready_report"`
				} `yaml:"Azure"`
			} `yaml:"datasource"`
		}
		Expect(yaml.Unmarshal([]byte(parts[1].Content), &cloudConfig)).To(Succeed())
		Expect(cloudConfig.Datasource.Azure.SkipReady).To(BeTrue())
		Expect(parts[0].Content).To(HavePrefix("#!/bin/bash\n"))
		Expect(parts[0].Content).To(HaveSuffix(hotfixMarkerTemplate + serviceStartTemplate))
		cmd := exec.Command("bash", "-n")
		cmd.Stdin = strings.NewReader(parts[0].Content)
		output, err := cmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
	})

	It("should omit the Ready reporting handoff when CSE delivery is already selected", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newScriptlessCmdTestConfig()
		config.CustomDataOnlyProvisioning = false
		config.ScriptlessCSEProvisionMode = true
		config.EnableScriptlessNBCCSECmd = true

		payload, err := base64.StdEncoding.DecodeString(templateGenerator.getNodeBootstrappingPayload(config))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(payload)).NotTo(ContainSubstring("# azure-experimental-node-ready"))
		Expect(string(payload)).NotTo(ContainSubstring("/var/lib/waagent/experimental_skip_ready_report"))
		Expect(string(payload)).NotTo(ContainSubstring("experimental_skip_ready_report: true"))
		Expect(string(payload)).To(HavePrefix("#cloud-boothook\n"))
		Expect(string(payload)).To(ContainSubstring("fetch_provision_config.py"))
		Expect(config.IsCustomDataOnlyProvisioningEnabled()).To(BeFalse())
		Expect(templateGenerator.getNodeBootstrappingCmd(config)).To(Equal(fmt.Sprintf(
			cseScriptlessPhase2Template,
			getBase64EncodedGzippedCustomScriptFromStr(templateGenerator.getScriptlessNBCCmd(config)),
		)))
	})

	It("should fall back to CSE when CustomData-only provisioning exceeds the CustomData limit", func() {
		for _, phase3 := range []bool{false, true} {
			templateGenerator := InitializeTemplateGenerator()
			config := newScriptlessCmdTestConfig()
			config.CustomDataOnlyProvisioning = true
			config.EnableScriptlessAKSNodeConfig = phase3
			certificate := make([]byte, 87*1024)
			_, err := rand.Read(certificate)
			Expect(err).NotTo(HaveOccurred())
			config.CustomCATrustConfig = &datamodel.CustomCATrustConfig{
				CustomCATrustCerts: []string{string(certificate)},
			}
			config.AKSNodeConfigJSON = fmt.Sprintf(`{"version":"v1","data":"%s"}`, base64.StdEncoding.EncodeToString(certificate))

			encodedPayload := templateGenerator.getNodeBootstrappingPayload(config)
			Expect(len(encodedPayload)).To(BeNumerically("<", MaxCustomDataLength))
			payload, err := base64.StdEncoding.DecodeString(encodedPayload)
			Expect(err).NotTo(HaveOccurred())
			Expect(config.IsCustomDataOnlyProvisioningEnabled()).To(BeFalse())
			Expect(config.ScriptlessCSEProvisionMode).To(BeTrue())
			Expect(string(payload)).To(HavePrefix("#cloud-boothook\n"))
			Expect(string(payload)).NotTo(ContainSubstring("# azure-experimental-node-ready"))
			Expect(string(payload)).NotTo(ContainSubstring("/var/lib/waagent/experimental_skip_ready_report"))
			Expect(string(payload)).NotTo(ContainSubstring("experimental_skip_ready_report: true"))
			Expect(string(payload)).NotTo(ContainSubstring(aksNbcCmdFilepath))
			Expect(string(payload)).To(ContainSubstring("fetch_provision_config.py"))
			Expect(templateGenerator.getNodeBootstrappingCmd(config)).NotTo(BeEmpty())
		}
	})

	It("should deliver an archive boothook with datasource options in both provisioning modes", func() {
		for _, distro := range []datamodel.Distro{
			datamodel.AKSUbuntuContainerd2404Gen2,
			datamodel.AKSUbuntuMinimalContainerd2604Gen2,
		} {
			for _, phase3 := range []bool{false, true} {
				config := newScriptlessCmdTestConfig()
				config.AgentPoolProfile.Distro = distro
				config.CustomDataOnlyProvisioning = true
				config.EnableScriptlessAKSNodeConfig = phase3
				config.AKSNodeConfigJSON = `{"version":"v1"}`
				Expect(ValidateAndSetLinuxNodeBootstrappingConfigurationWithError(config)).To(Succeed())
				generator := InitializeTemplateGenerator()
				encoded := generator.getNodeBootstrappingPayload(config)
				Expect(len(encoded)).To(BeNumerically("<", MaxCustomDataLength))
				payload, err := base64.StdEncoding.DecodeString(encoded)
				Expect(err).NotTo(HaveOccurred())
				Expect(string(payload)).To(HavePrefix("#cloud-config-archive\n"))
				var parts []struct {
					Type    string `yaml:"type"`
					Content string `yaml:"content"`
				}
				Expect(yaml.Unmarshal(payload, &parts)).To(Succeed())
				Expect(parts).To(HaveLen(2))
				Expect(parts[0].Type).To(Equal("text/cloud-boothook"))
				Expect(parts[1].Type).To(Equal("text/cloud-config"))
				var cloudConfig struct {
					Datasource map[string]map[string]bool `yaml:"datasource"`
				}
				Expect(yaml.Unmarshal([]byte(parts[1].Content), &cloudConfig)).To(Succeed())
				Expect(cloudConfig.Datasource["Azure"]["experimental_skip_ready_report"]).To(BeTrue())
				script := parts[0].Content
				Expect(script).To(HavePrefix("#!/bin/bash\n"))
				Expect(script).To(ContainSubstring("aks-node-controller.service"))
				Expect(script).To(ContainSubstring("/var/lib/waagent/provisioned"))
				cmd := exec.Command("bash", "-n")
				cmd.Stdin = strings.NewReader(script)
				output, err := cmd.CombinedOutput()
				Expect(err).NotTo(HaveOccurred(), string(output))
				Expect(generator.getNodeBootstrappingCmd(config)).To(Equal("/opt/azure/containers/aks-node-controller provision-wait"))
			}
		}
	})

	It("should support CustomData-only provisioning for pre-provisioning", func() {
		templateGenerator := InitializeTemplateGenerator()
		config := newScriptlessCmdTestConfig()
		config.PreProvisionOnly = true
		config.CustomDataOnlyProvisioning = true

		Expect(templateGenerator.getNodeBootstrappingCmd(config)).To(Equal("/opt/azure/containers/aks-node-controller provision-wait"))
		config.EnableScriptlessNBCCSECmd = true
		Expect(templateGenerator.getNodeBootstrappingCmd(config)).To(Equal("/opt/azure/containers/aks-node-controller provision-wait"))
	})

	It("should disable CustomData-only provisioning for unsupported images", func() {
		templateGenerator := InitializeTemplateGenerator()
		for _, distro := range []datamodel.Distro{
			datamodel.AKSFlatcarGen2,
			datamodel.AKSACLGen2TL,
			datamodel.AKSAzureLinuxV3Gen2,
		} {
			for _, phase3 := range []bool{false, true} {
				description := fmt.Sprintf("distro=%s/phase3=%t", distro, phase3)
				By(description)
				config := newScriptlessCmdTestConfig()
				config.AgentPoolProfile.Distro = distro
				config.CustomDataOnlyProvisioning = true
				config.EnableScriptlessAKSNodeConfig = phase3
				config.AKSNodeConfigJSON = `{"version":"v1"}`

				Expect(ValidateAndSetLinuxNodeBootstrappingConfigurationWithError(config)).To(Succeed(), description)
				Expect(config.IsCustomDataOnlyProvisioningEnabled()).To(BeFalse(), description)
				Expect(templateGenerator.getNodeBootstrappingCmd(config)).NotTo(BeEmpty(), description)

				payload, err := base64.StdEncoding.DecodeString(templateGenerator.getNodeBootstrappingPayload(config))
				Expect(err).NotTo(HaveOccurred(), description)
				Expect(string(payload)).NotTo(ContainSubstring("# azure-experimental-node-ready"), description)
				Expect(string(payload)).NotTo(ContainSubstring("/var/lib/waagent/experimental_skip_ready_report"), description)
			}
		}
	})

	It("should allow CustomData-only provisioning for patched cloud-init images", func() {
		for _, distro := range []datamodel.Distro{
			datamodel.AKSUbuntuContainerd2404Gen2,
			datamodel.AKSUbuntuMinimalContainerd2604Gen2,
		} {
			for _, phase3 := range []bool{false, true} {
				config := newScriptlessCmdTestConfig()
				config.AgentPoolProfile.Distro = distro
				config.CustomDataOnlyProvisioning = true
				config.EnableScriptlessAKSNodeConfig = phase3
				config.AKSNodeConfigJSON = `{"version":"v1"}`
				Expect(ValidateAndSetLinuxNodeBootstrappingConfigurationWithError(config)).To(Succeed())
				Expect(config.IsCustomDataOnlyProvisioningEnabled()).To(BeTrue())
				payload, err := base64.StdEncoding.DecodeString(InitializeTemplateGenerator().getNodeBootstrappingPayload(config))
				Expect(err).NotTo(HaveOccurred())
				Expect(string(payload)).To(HavePrefix("#cloud-config-archive\n"))
			}
		}
	})

	It("should reject CustomData-only provisioning for Ubuntu without patched packages", func() {
		config := newScriptlessCmdTestConfig()
		config.AgentPoolProfile.Distro = datamodel.AKSUbuntuContainerd2204Gen2
		config.CustomDataOnlyProvisioning = true
		Expect(ValidateAndSetLinuxNodeBootstrappingConfigurationWithError(config)).To(
			MatchError("CustomData-only provisioning requires an Ubuntu 24.04 or 26.04 image with patched cloud-init"))
	})
})

var _ = Describe("cloudInitToButane", func() {
	checkForUnit := func(butane flatcar1_1.Config) {
		Expect(butane.Systemd.Units).To(HaveLen(2))
		var unit = butane.Systemd.Units[0]
		Expect(unit.Name).To(Equal("ignition-bootcmds.service"))
		Expect(*unit.Contents).To(ContainSubstring("/etc/ignition-bootcmds.sh"))
	}

	It("should convert bootcmds to a systemd unit and shell script", func() {
		var config = cloudInit{BootCommands: []string{"echo hello world", "ls 'some dir'"}}
		var butane = cloudInitToButane(config, kubernetesFlatcarNodeCustomDataYaml)
		checkForUnit(butane)
		Expect(butane.Storage.Files).To(HaveLen(1))
		var file = butane.Storage.Files[0]
		Expect(file.Path).To(Equal(ignitionFilesTarPath))
		Expect(file.Contents.Source).NotTo(BeNil())
		tarball, err := decodeButaneResource(file.Contents)
		Expect(err).To(BeNil())
		files, err := decodeTarFiles(tarball)
		Expect(err).To(BeNil())
		var ignitionBootcmdScript *decodedValue
		for _, f := range files {
			if f.path == ignitionBootcmdScriptPath {
				ignitionBootcmdScript = f.decodedValue
			}
		}
		Expect(ignitionBootcmdScript).To(Not(BeNil()))
		Expect(ignitionBootcmdScript.value).To(Equal("#!/bin/sh\necho hello world\nls 'some dir'"))
		Expect(butane.Systemd.Units).NotTo(BeEmpty())
		found := false
		for _, unit := range butane.Systemd.Units {
			if unit.Name == ignitionTarUnitName {
				found = true
				Expect(unit.Contents).NotTo(BeNil())
				Expect(*unit.Contents).To(ContainSubstring(ignitionFilesTarPath))
				break
			}
		}
		Expect(found).To(BeTrue())
	})

	It("should decode gzip-encoded write_files and preserve permissions", func() {
		// gzip content is stored as raw bytes via YAML !!binary, so use the raw gzip buffer.
		plainText := "hello from gzip"
		gzipped := getGzippedBufferFromBytes([]byte(plainText))
		var config = cloudInit{WriteFiles: []cloudInitWriteFile{
			{
				Path:        "/etc/test-gzip",
				Permissions: "0644",
				Encoding:    encodingGZIP,
				Content:     string(gzipped),
			},
		}}
		var butane = cloudInitToButane(config, kubernetesFlatcarNodeCustomDataYaml)
		Expect(butane.Storage.Files).To(HaveLen(1))
		var file = butane.Storage.Files[0]
		tarball, err := decodeButaneResource(file.Contents)
		Expect(err).To(BeNil())
		files, err := decodeTarFiles(tarball)
		Expect(err).To(BeNil())
		var decoded *decodedValue
		for _, f := range files {
			if f.path == "/etc/test-gzip" {
				decoded = f.decodedValue
			}
		}
		Expect(decoded).NotTo(BeNil())
		Expect(decoded.value).To(Equal(plainText))
		Expect(decoded.mode).To(Equal(int64(0o644)))
	})

	It("should decode base64-encoded write_files and preserve permissions", func() {
		plainText := "hello from base64"
		encoded := base64.StdEncoding.EncodeToString([]byte(plainText))
		var config = cloudInit{WriteFiles: []cloudInitWriteFile{
			{
				Path:        "/etc/test-base64",
				Permissions: "0600",
				Encoding:    "base64",
				Content:     encoded,
			},
		}}
		var butane = cloudInitToButane(config, kubernetesFlatcarNodeCustomDataYaml)
		Expect(butane.Storage.Files).To(HaveLen(1))
		var file = butane.Storage.Files[0]
		tarball, err := decodeButaneResource(file.Contents)
		Expect(err).To(BeNil())
		files, err := decodeTarFiles(tarball)
		Expect(err).To(BeNil())
		var decoded *decodedValue
		for _, f := range files {
			if f.path == "/etc/test-base64" {
				decoded = f.decodedValue
			}
		}
		Expect(decoded).NotTo(BeNil())
		Expect(decoded.value).To(Equal(plainText))
		Expect(decoded.mode).To(Equal(int64(0o600)))
	})

	It("should create a system unit but not a shell script with no bootcmds", func() {
		var config = cloudInit{BootCommands: []string{}}
		var butane = cloudInitToButane(config, kubernetesFlatcarNodeCustomDataYaml)
		checkForUnit(butane)
		Expect(butane.Storage.Files).To(BeEmpty())
		Expect(butane.Systemd.Units).NotTo(BeEmpty())
		found := false
		for _, unit := range butane.Systemd.Units {
			if unit.Name == ignitionTarUnitName {
				found = true
				Expect(unit.Contents).NotTo(BeNil())
				Expect(*unit.Contents).To(ContainSubstring(ignitionFilesTarPath))
				break
			}
		}
		Expect(found).To(BeTrue())
	})

	It("should include storage links for ACL butane config", func() {
		var config = cloudInit{BootCommands: []string{"echo hello"}}
		var butane = cloudInitToButane(config, kubernetesACLNodeCustomDataYaml)
		checkForUnit(butane)
		Expect(butane.Storage.Links).To(HaveLen(2))
		Expect(butane.Storage.Links[0].Path).To(Equal("/etc/systemd/system/sysinit.target.wants/ignition-bootcmds.service"))
		Expect(*butane.Storage.Links[0].Target).To(Equal("/etc/systemd/system/ignition-bootcmds.service"))
		Expect(butane.Storage.Links[1].Path).To(Equal("/etc/systemd/system/sysinit.target.wants/ignition-file-extract.service"))
		Expect(*butane.Storage.Links[1].Target).To(Equal("/etc/systemd/system/ignition-file-extract.service"))
	})

	It("should not include storage links for Flatcar butane config", func() {
		var config = cloudInit{BootCommands: []string{"echo hello"}}
		var butane = cloudInitToButane(config, kubernetesFlatcarNodeCustomDataYaml)
		checkForUnit(butane)
		Expect(butane.Storage.Links).To(BeEmpty())
	})
})

func decodeButaneResource(resource base0_5.Resource) ([]byte, error) {
	if resource.Source == nil {
		return nil, fmt.Errorf("resource source is nil")
	}
	decodeddata, err := dataurl.DecodeString(*resource.Source)
	if err != nil {
		return nil, err
	}
	contents := decodeddata.Data
	if resource.Compression != nil && *resource.Compression == encodingGZIP {
		contents, err = getGzipDecodedValue(contents)
		if err != nil {
			return nil, err
		}
	}
	return contents, nil
}

// This function does the same processing.
func normalizeResourceGroupNameForLabel(resourceGroupName string) string {
	truncated := resourceGroupName
	truncated = strings.ReplaceAll(truncated, "(", "-")
	truncated = strings.ReplaceAll(truncated, ")", "-")
	const maxKubernetesLabelLength = 63
	if len(truncated) > maxKubernetesLabelLength {
		truncated = truncated[0:maxKubernetesLabelLength]
	}

	if strings.HasSuffix(truncated, "-") ||
		strings.HasSuffix(truncated, "_") ||
		strings.HasSuffix(truncated, ".") {
		if len(truncated) > maxKubernetesLabelLength-1 {
			return truncated[0:len(truncated)-1] + "z"
		}
		return truncated + "z"
	}
	return truncated
}
