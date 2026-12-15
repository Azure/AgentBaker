package agent

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"text/template"

	"github.com/Azure/agentbaker/parts"
	"github.com/Azure/agentbaker/pkg/agent/datamodel"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestTraditionalCloudInitUsesSingleCompression(t *testing.T) {
	template, err := parts.Templates.ReadFile(kubernetesNodeCustomDataYaml)
	require.NoError(t, err)
	for _, distro := range []datamodel.Distro{datamodel.AKSUbuntuContainerd2204Gen2, datamodel.AKSAzureLinuxV2Gen2, datamodel.AKSAzureLinuxV3Gen2} {
		for _, custom := range []bool{false, true} {
			for _, dns := range []bool{false, true} {
				for _, preProvision := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/custom=%t/localdns=%t/preProvision=%t", distro, custom, dns, preProvision), func(t *testing.T) {
						config := newNodeCustomDataRenderConfig(distro)
						config.PreProvisionOnly = preProvision
						config.AgentPoolProfile.LocalDNSProfile = &datamodel.LocalDNSProfile{EnableLocalDNS: dns}
						if custom {
							config.ContainerService.Properties.CustomCloudEnv = &datamodel.CustomCloudEnv{Name: "akscustom"}
						}
						assertTraditionalCloudInitPayload(t, template, config)
					})
				}
			}
		}
	}
}

func assertTraditionalCloudInitPayload(t *testing.T, template []byte, config *datamodel.NodeBootstrappingConfiguration) {
	t.Helper()
	generator := InitializeTemplateGenerator()
	original, err := generator.getSingleLine(kubernetesNodeCustomDataYaml, config.AgentPoolProfile, legacyCloudInitFuncMap(config), true)
	require.NoError(t, err)
	payload := generator.getLinuxNodeBootstrappingPayload(config)
	compressed, err := base64.StdEncoding.Strict().DecodeString(payload)
	require.NoError(t, err)
	decoded, err := getGzipDecodedValue(compressed)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(string(decoded), "#cloud-config\n"))
	rendered, err := RenderLinuxNodeCustomDataTemplate(template, config)
	require.NoError(t, err)
	require.Equal(t, rendered, string(decoded))
	var before, after cloudInit
	require.NoError(t, yaml.Unmarshal([]byte(original), &before))
	require.NoError(t, yaml.Unmarshal(decoded, &after))
	var document struct {
		WriteFiles []map[string]any `yaml:"write_files"`
	}
	require.NoError(t, yaml.Unmarshal(decoded, &document))
	for _, file := range document.WriteFiles {
		_, hasEncoding := file["encoding"]
		require.False(t, hasEncoding, "plain files must use cloud-init's default, not an invalid empty encoding")
	}
	beforeFiles, err := buildIgnitionTarEntries(before)
	require.NoError(t, err)
	afterFiles, err := buildIgnitionTarEntries(after)
	require.NoError(t, err)
	require.Equal(t, beforeFiles, afterFiles)
	for _, file := range after.WriteFiles {
		require.Empty(t, file.Encoding)
	}
	require.Less(t, len(payload), len(getBase64EncodedGzippedCustomScriptFromStr(original)))
	t.Logf("customData: %d encoded characters", len(payload))
	require.LessOrEqual(t, len(payload), MaxCustomDataLength)
}

func TestCloudInitEncodingLeavesOtherModesUnchanged(t *testing.T) {
	template, err := parts.Templates.ReadFile(kubernetesNodeCustomDataYaml)
	require.NoError(t, err)
	generator := InitializeTemplateGenerator()
	for _, distro := range []datamodel.Distro{datamodel.AKSUbuntuContainerd2204Gen2, datamodel.AKSAzureLinuxV3Gen2, datamodel.AKSFlatcarGen2, datamodel.AKSACLGen2TL} {
		for _, scriptless := range []bool{false, true} {
			if !scriptless && distro != datamodel.AKSFlatcarGen2 && distro != datamodel.AKSACLGen2TL {
				continue
			}
			t.Run(fmt.Sprintf("%s/scriptless=%t", distro, scriptless), func(t *testing.T) {
				config := newNodeCustomDataRenderConfig(distro)
				config.EnableScriptlessCSECmd = scriptless
				config.ContainerService.Properties.CustomCloudEnv = &datamodel.CustomCloudEnv{Name: "akscustom"}
				original, err := generator.getSingleLine(kubernetesNodeCustomDataYaml, config.AgentPoolProfile, legacyCloudInitFuncMap(config), true)
				require.NoError(t, err)
				rendered, err := RenderLinuxNodeCustomDataTemplate(template, config)
				require.NoError(t, err)
				require.Equal(t, original, rendered)
				require.Equal(t, original, generator.getLinuxNodeCustomData(config))
			})
		}
	}
}

func legacyCloudInitFuncMap(config *datamodel.NodeBootstrappingConfiguration) template.FuncMap {
	funcs := getBakerFuncMap(config, getParameters(config), getCustomDataVariables(config))
	funcs["GetCloudInitFileEncodingLine"] = func() string { return "encoding: " + encodingGZIP }
	funcs["GetCloudInitFileContent"] = func(content string) string {
		return "!!binary |\n    " + getBase64EncodedGzippedCustomScriptFromStr(content)
	}
	return funcs
}

func TestChronyTimeSyncPolicy(t *testing.T) {
	tests := []struct {
		name       string
		distro     datamodel.Distro
		outbound   string
		custom     bool
		prePrepare bool
		expected   string
	}{
		{name: "Ubuntu", distro: datamodel.AKSUbuntuContainerd2204Gen2, expected: "ALLOW_PUBLIC_NTP=true\n"},
		{name: "AzureLinux", distro: datamodel.AKSAzureLinuxV3Gen2, expected: "ALLOW_PUBLIC_NTP=true\n"},
		{name: "isolated-none", distro: datamodel.AKSUbuntuContainerd2204Gen2, outbound: datamodel.OutboundTypeNone, expected: "ALLOW_PUBLIC_NTP=false\n"},
		{name: "isolated-block", distro: datamodel.AKSAzureLinuxV3Gen2, outbound: datamodel.OutboundTypeBlock, expected: "ALLOW_PUBLIC_NTP=false\n"},
		{name: "AGC", distro: datamodel.AKSUbuntuContainerd2204Gen2, custom: true, expected: "ALLOW_PUBLIC_NTP=false\n"},
		{name: "PIS", distro: datamodel.AKSUbuntuContainerd2204Gen2, prePrepare: true},
		{name: "ACL", distro: datamodel.AKSACLGen2TL},
		{name: "Flatcar", distro: datamodel.AKSFlatcarGen2},
	}
	input, err := parts.Templates.ReadFile(kubernetesNodeCustomDataYaml)
	require.NoError(t, err)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := newNodeCustomDataRenderConfig(tt.distro)
			config.OutboundType = tt.outbound
			config.PreProvisionOnly = tt.prePrepare
			if tt.custom {
				config.ContainerService.Properties.CustomCloudEnv = &datamodel.CustomCloudEnv{Name: "akscustom"}
			}
			rendered, err := RenderLinuxNodeCustomDataTemplate(input, config)
			require.NoError(t, err)
			var data cloudInit
			require.NoError(t, yaml.Unmarshal([]byte(rendered), &data))
			entries, err := buildIgnitionTarEntries(data)
			require.NoError(t, err)
			var policy string
			for _, entry := range entries {
				if entry.path == "/etc/default/aks-time-sync" {
					policy = string(entry.contents)
				}
			}
			require.Equal(t, tt.expected, policy)

			config.EnableScriptlessNBCCSECmd = true
			config.ScriptlessCSEProvisionMode = true
			payload := InitializeTemplateGenerator().getScriptlessBoothook(config)
			boothook, err := base64.StdEncoding.DecodeString(payload)
			require.NoError(t, err)
			if tt.expected == "" {
				require.NotContains(t, string(boothook), "/etc/default/aks-time-sync")
			} else {
				require.Contains(t, string(boothook), fmt.Sprintf(boothookFileEntry,
					"/etc/default/aks-time-sync", getBase64EncodedGzippedCustomScriptFromStr(tt.expected)))
			}
		})
	}
}

func TestCloudInitRenderingPreservesAdditionalFields(t *testing.T) {
	input := []byte("#cloud-config\nruncmd:\n- echo hello\nwrite_files:\n- path: /opt/example\n  append: true\n  defer: true\n  content: \"a\\tb\\n\\n\"\n")
	output, err := RenderLinuxNodeCustomDataTemplate(input, newNodeCustomDataRenderConfig(datamodel.AKSUbuntuContainerd2204Gen2))
	require.NoError(t, err)
	require.Equal(t, string(input), output)
}

func TestPlainCloudInitFileContentPreservesWhitespace(t *testing.T) {
	input := []byte(`#cloud-config
write_files:
- path: /opt/example
  {{GetCloudInitFileEncodingLine}}
  content: {{.Name | GetCloudInitFileContent}}
`)
	for _, content := range []string{
		"",
		"tab\tquote\"backslash\\",
		"trailing newline\n\n",
		"\u00e9\r\n",
		"next\u0085line\u2028paragraph\u2029end",
		"nul\x00escape\x1b",
		"echo \"$HOME\"; printf '%s\\n' 'a: # & < >'\n",
		strings.Repeat("long line: # \"\\ ", 1024),
	} {
		config := newNodeCustomDataRenderConfig(datamodel.AKSUbuntuContainerd2204Gen2)
		config.AgentPoolProfile.Name = content
		output, err := RenderLinuxNodeCustomDataTemplate(input, config)
		require.NoError(t, err)
		var parsed cloudInit
		require.NoError(t, yaml.Unmarshal([]byte(output), &parsed))
		require.Len(t, parsed.WriteFiles, 1)
		require.Empty(t, parsed.WriteFiles[0].Encoding)
		require.Equal(t, content, parsed.WriteFiles[0].Content)
	}
}

func TestPlainCloudInitFileContentRejectsInvalidUTF8(t *testing.T) {
	input := []byte("#cloud-config\nwrite_files:\n- path: /opt/example\n  content: {{.Name | GetCloudInitFileContent}}\n")
	config := newNodeCustomDataRenderConfig(datamodel.AKSUbuntuContainerd2204Gen2)
	config.AgentPoolProfile.Name = string([]byte{'a', 0xff, 'b'})
	output, err := RenderLinuxNodeCustomDataTemplate(input, config)
	require.ErrorContains(t, err, "invalid UTF-8")
	require.Empty(t, output)
}

func TestEncodedCloudInitFileContentUsesRawBytes(t *testing.T) {
	for _, distro := range []datamodel.Distro{datamodel.AKSUbuntuContainerd2204Gen2, datamodel.AKSFlatcarGen2, datamodel.AKSACLGen2TL} {
		for i, content := range []string{"", "#!/bin/bash\nprintf 'hello\\n'\n", "\x00\xff\r\n\u0085\u2028\u2029"} {
			t.Run(fmt.Sprintf("%s/%d", distro, i), func(t *testing.T) {
				config := newNodeCustomDataRenderConfig(distro)
				config.EnableScriptlessCSECmd = true
				encoded, err := getCloudInitFileContent(config, content)
				require.NoError(t, err)
				var file cloudInitWriteFile
				require.NoError(t, yaml.Unmarshal([]byte("content: "+encoded+"\n"), &file))
				decoded, err := getGzipDecodedValue([]byte(file.Content))
				require.NoError(t, err)
				require.Equal(t, []byte(content), decoded)
			})
		}
	}
}

func BenchmarkTraditionalCloudInitEncoding(b *testing.B) {
	for _, old := range []bool{true, false} {
		b.Run(fmt.Sprintf("legacy=%t", old), func(b *testing.B) {
			config := newNodeCustomDataRenderConfig(datamodel.AKSUbuntuContainerd2204Gen2)
			generator := InitializeTemplateGenerator()
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if old {
					rendered, err := generator.getSingleLineForTemplate(kubernetesNodeCustomDataYaml, config.AgentPoolProfile, legacyCloudInitFuncMap(config), true)
					if err != nil {
						b.Fatal(err)
					}
					customData := getCustomDataFromJSON(fmt.Sprintf("{\"customData\": \"%s\"}", rendered))
					_ = getBase64EncodedGzippedCustomScriptFromStr(customData)
				} else {
					_ = generator.getLinuxNodeBootstrappingPayload(config)
				}
			}
		})
	}
}
