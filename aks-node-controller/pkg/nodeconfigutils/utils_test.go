package nodeconfigutils

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/textproto"
	"os"
	"os/exec"
	"strings"
	"testing"

	aksnodeconfigv1 "github.com/Azure/agentbaker/aks-node-controller/pkg/gen/aksnodeconfig/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"gopkg.in/yaml.v3"
)

func TestContainerdImagePullPresenceRoundTrip(t *testing.T) {
	for _, raw := range []string{
		`{"containerdConfig":{"imagePullWithSyncFs":false,"imagePullProgressTimeout":"0s"}}`,
		`{"containerd_config":{"image_pull_with_sync_fs":true,"image_pull_progress_timeout":"30s"}}`,
		`{"containerd_config":{}}`,
	} {
		cfg, err := UnmarshalConfigurationV1([]byte(raw))
		require.NoError(t, err)
		encoded, err := MarshalConfigurationV1(cfg)
		require.NoError(t, err)
		restored, err := UnmarshalConfigurationV1(encoded)
		require.NoError(t, err)
		require.True(t, proto.Equal(cfg, restored))
		wire, err := proto.Marshal(cfg)
		require.NoError(t, err)
		decoded := &aksnodeconfigv1.Configuration{}
		require.NoError(t, proto.Unmarshal(wire, decoded))
		require.True(t, proto.Equal(cfg, decoded))
		if cfg.ContainerdConfig.ImagePullWithSyncFs != nil {
			require.Contains(t, string(encoded), `"image_pull_with_sync_fs"`)
			require.NotNil(t, decoded.ContainerdConfig.ImagePullWithSyncFs)
			require.NotNil(t, decoded.ContainerdConfig.ImagePullProgressTimeout)
		} else {
			require.NotContains(t, string(encoded), "image_pull_")
		}
	}
}

func TestContainerdTransferPresenceRoundTrip(t *testing.T) {
	for _, raw := range []string{
		`{"containerdConfig":{"transferConfig":{"maxConcurrentDownloads":0,"concurrentLayerFetchBuffer":"0","maxConcurrentUploadedLayers":0,"checkPlatformSupported":false,"configPath":"","maxConcurrentUnpacks":0,"unpackConfig":[{"platform":"linux/amd64","snapshotter":"overlayfs","differ":"walking","configType":"application/vnd.oci.image.config.v1+json","layerTypes":["application/vnd.oci.image.layer.v1.tar"],"optional":false}]}}}`,
		`{"containerd_config":{"transfer_config":{"max_concurrent_downloads":3,"concurrent_layer_fetch_buffer":"1048576","max_concurrent_uploaded_layers":2,"check_platform_supported":true,"config_path":"/etc/containerd/certs.d","max_concurrent_unpacks":3}}}`,
		`{"containerd_config":{"transfer_config":{}}}`,
		`{"containerd_config":{}}`,
	} {
		cfg, err := UnmarshalConfigurationV1([]byte(raw))
		require.NoError(t, err)
		encoded, err := MarshalConfigurationV1(cfg)
		require.NoError(t, err)
		restored, err := UnmarshalConfigurationV1(encoded)
		require.NoError(t, err)
		require.True(t, proto.Equal(cfg, restored))
		wire, err := proto.Marshal(cfg)
		require.NoError(t, err)
		decoded := &aksnodeconfigv1.Configuration{}
		require.NoError(t, proto.Unmarshal(wire, decoded))
		require.True(t, proto.Equal(cfg, decoded))
		if transfer := cfg.GetContainerdConfig().GetTransferConfig(); transfer != nil && transfer.MaxConcurrentDownloads != nil {
			var fields map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(encoded, &fields))
			var containerd map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(fields["containerd_config"], &containerd))
			var settings map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(containerd["transfer_config"], &settings))
			for _, name := range []string{
				"max_concurrent_downloads", "concurrent_layer_fetch_buffer", "max_concurrent_uploaded_layers",
				"check_platform_supported", "config_path", "max_concurrent_unpacks",
			} {
				require.Contains(t, settings, name)
			}
		}
	}
}

func decodeFlatcarCustomData(t *testing.T, cfg *aksnodeconfigv1.Configuration) map[string]any {
	t.Helper()
	customData, err := CustomDataFlatcar(cfg)
	require.NoError(t, err)
	decoded, err := base64.StdEncoding.DecodeString(customData)
	require.NoError(t, err)

	var ignition map[string]any
	require.NoError(t, json.Unmarshal(decoded, &ignition))
	return ignition
}

func TestUnmarshalConfigurationV1(t *testing.T) {
	tests := []struct {
		name    string
		data    []byte
		want    *aksnodeconfigv1.Configuration
		wantErr bool
	}{
		{
			name: "valid minimal config",
			data: []byte(`{
				"version": "v1",
				"auth_config": {
					"subscription_id": "test-subscription"
				},
				"cluster_config": {
					"resource_group": "test-rg",
					"location": "eastus"
				},
				"api_server_config": {
					"apiServerName": "test-api-server"
				}
			}`),
			want: &aksnodeconfigv1.Configuration{
				Version: "v1",
				AuthConfig: &aksnodeconfigv1.AuthConfig{
					SubscriptionId: "test-subscription",
				},
				ClusterConfig: &aksnodeconfigv1.ClusterConfig{
					ResourceGroup: "test-rg",
					Location:      "eastus",
				},
				ApiServerConfig: &aksnodeconfigv1.ApiServerConfig{
					ApiServerName: "test-api-server",
				},
			},
			wantErr: false,
		},
		{
			name:    "empty data",
			data:    []byte(""),
			want:    &aksnodeconfigv1.Configuration{},
			wantErr: true,
		},
		{
			name: "invalid JSON",
			data: []byte(`{"version": "v1", invalid}`),
			want: &aksnodeconfigv1.Configuration{
				Version: "v1",
			},
			wantErr: true,
		},
		{
			name: "unknown field should be ignored",
			data: []byte(`{
				"version": "v1",
				"unknown_feld": "should be ignored",
				"auth_config": {
					"subscription_id": "test-subscription"
				}
			}`),
			want: &aksnodeconfigv1.Configuration{
				Version: "v1",
				AuthConfig: &aksnodeconfigv1.AuthConfig{
					SubscriptionId: "test-subscription",
				},
			},
			wantErr: false,
		},
		{
			name: "valid enum values as strings",
			data: []byte(`{
				"version": "v1",
				"auth_config": {
					"subscription_id": "test-subscription"
				},
				"workload_runtime": "WORKLOAD_RUNTIME_OCI_CONTAINER"
			}`),
			want: &aksnodeconfigv1.Configuration{
				Version: "v1",
				AuthConfig: &aksnodeconfigv1.AuthConfig{
					SubscriptionId: "test-subscription",
				},
				WorkloadRuntime: aksnodeconfigv1.WorkloadRuntime_WORKLOAD_RUNTIME_OCI_CONTAINER,
			},
			wantErr: false,
		},
		{
			name: "unknown enum values should default to UNSPECIFIED",
			data: []byte(`{
				"version": "v1",
				"auth_config": {
					"subscription_id": "test-subscription"
				},
				"workload_runtime": "WHAT IS THIS?"
			}`),
			want: &aksnodeconfigv1.Configuration{
				Version: "v1",
				AuthConfig: &aksnodeconfigv1.AuthConfig{
					SubscriptionId: "test-subscription",
				},
				WorkloadRuntime: aksnodeconfigv1.WorkloadRuntime_WORKLOAD_RUNTIME_UNSPECIFIED,
			},
			wantErr: false,
		},
		{
			name: "optional int32 field with string value is ignored",
			data: []byte(`{
				"version": "v1",
				"auth_config": {
					"subscription_id": "test-subscription"
				},
				"kubelet_config": {
					"max_pods": "42"
				}
			}`),
			want: &aksnodeconfigv1.Configuration{
				Version: "v1",
				AuthConfig: &aksnodeconfigv1.AuthConfig{
					SubscriptionId: "test-subscription",
				},
				KubeletConfig: &aksnodeconfigv1.KubeletConfig{},
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := UnmarshalConfigurationV1(tt.data)

			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				// here we use proto.Equal for deep equality check
			}
			if !proto.Equal(tt.want, got) {
				assert.Fail(t, "UnmarshalConfigurationV1() result mismatch", "want: %+v\n got: %+v", tt.want, got)
			}
		})
	}
}

func TestUnmarshalConfigurationV1FromAJsonFile(t *testing.T) {
	tests := []struct {
		name    string
		data    []byte
		want    *aksnodeconfigv1.Configuration
		wantErr bool
	}{
		{
			name: "valid config from test file",
			data: func() []byte {
				data, err := os.ReadFile("../../parser/testdata/test_aksnodeconfig.json")
				if err != nil {
					t.Logf("Could not read test file, skipping: %v", err)
					return []byte(`{"version": "v1"}`)
				}
				return data
			}(),
			want:    nil, // We'll check for non-nil result instead of exact match
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := UnmarshalConfigurationV1(tt.data)

			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				// The input is from a JSON file so we don't have an exact expected struct to compare against.
				// Instead, we just check that we got a non-nil result.
				assert.NotNil(t, got, "UnmarshalConfigurationV1() returned nil for valid test file")
			}
		})
	}
}

func TestMarsalConfiguratioV1(t *testing.T) {
	cfg := &aksnodeconfigv1.Configuration{
		Version: "v1",
		AuthConfig: &aksnodeconfigv1.AuthConfig{
			SubscriptionId: "test-subscription",
		},
		WorkloadRuntime: aksnodeconfigv1.WorkloadRuntime_WORKLOAD_RUNTIME_OCI_CONTAINER,
	}
	data, err := MarshalConfigurationV1(cfg)
	require.NoError(t, err)
	require.JSONEq(t, `{"version":"v1","auth_config":{"subscription_id":"test-subscription"}, "workload_runtime":"WORKLOAD_RUNTIME_OCI_CONTAINER"}`, string(data))
}

func TestCustomDataUsesMultipartBoothookAndCloudConfig(t *testing.T) {
	cfg := &aksnodeconfigv1.Configuration{
		Version: "v1",
		AuthConfig: &aksnodeconfigv1.AuthConfig{
			SubscriptionId: "test-subscription",
		},
		ClusterConfig: &aksnodeconfigv1.ClusterConfig{
			ResourceGroup: "test-rg",
			Location:      "eastus",
		},
		ApiServerConfig: &aksnodeconfigv1.ApiServerConfig{
			ApiServerName: "test-api-server",
		},
	}

	customData, err := CustomData(cfg)
	require.NoError(t, err)

	decoded, err := base64.StdEncoding.DecodeString(customData)
	require.NoError(t, err)

	sections := strings.SplitN(string(decoded), "\r\n\r\n", 2)
	require.Len(t, sections, 2)

	message := textproto.MIMEHeader{}
	for line := range strings.SplitSeq(sections[0], "\r\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, ": ", 2)
		require.Len(t, parts, 2)
		message.Add(parts[0], parts[1])
	}
	mediaType, params, err := mime.ParseMediaType(message.Get("Content-Type"))
	require.NoError(t, err)
	require.Equal(t, "multipart/mixed", mediaType)

	reader := multipart.NewReader(strings.NewReader(sections[1]), params["boundary"])

	part, err := reader.NextPart()
	require.NoError(t, err)
	require.Equal(t, "text/cloud-boothook", part.Header.Get("Content-Type"))
	boothook, err := io.ReadAll(part)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(string(boothook), "#cloud-boothook\n"))
	require.Contains(t, string(boothook), "/opt/azure/containers/aks-node-controller-config.json")
	require.Contains(t, string(boothook), "launching aks-node-controller")
	require.Contains(t, string(boothook), "aks-node-controller.service")
	require.Contains(t, string(boothook), "/opt/azure/containers/aks-node-controller-launcher.sh")
	require.NotContains(t, string(boothook), AKSNodeConfigFilePath+".mode")

	part, err = reader.NextPart()
	require.NoError(t, err)
	require.Equal(t, "text/cloud-config", part.Header.Get("Content-Type"))
	cloudConfig, err := io.ReadAll(part)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(string(cloudConfig), "#cloud-config\n"))
	require.Contains(t, string(cloudConfig), "runcmd:")

	_, err = reader.NextPart()
	require.ErrorIs(t, err, io.EOF)
}

func TestCustomDataFlatcarDefersArtifactStreamingToProvisioning(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		cfg := &aksnodeconfigv1.Configuration{EnableArtifactStreaming: enabled}
		ignition := decodeFlatcarCustomData(t, cfg)
		require.NotContains(t, ignition, "systemd", "Ignition must not start streaming before containerd is configured")

		storage, ok := ignition["storage"].(map[string]any)
		require.True(t, ok)
		files, ok := storage["files"].([]any)
		require.True(t, ok)
		require.NotEmpty(t, files)
		file, ok := files[0].(map[string]any)
		require.True(t, ok)
		contents, ok := file["contents"].(map[string]any)
		require.True(t, ok)
		source, ok := contents["source"].(string)
		require.True(t, ok)
		configJSON, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(source, "data:;base64,"))
		require.NoError(t, err)
		decoded, err := UnmarshalConfigurationV1(configJSON)
		require.NoError(t, err)
		require.Equal(t, enabled, decoded.GetEnableArtifactStreaming())
		require.Len(t, files, 1)
		require.Empty(t, decoded.GetProvisioningMode())
	}
}

func TestCustomDataProvisioningModeRequiresExplicitSelection(t *testing.T) {
	for _, mode := range []string{"", "phase3", "nbc"} {
		for _, archive := range []bool{false, true} {
			t.Run(fmt.Sprintf("mode=%q/archive=%t", mode, archive), func(t *testing.T) {
				cfg := &aksnodeconfigv1.Configuration{
					Version: "v1", ProvisioningMode: mode, CustomDataOnlyProvisioning: archive,
				}
				customData, err := CustomData(cfg)
				require.NoError(t, err)
				decoded, err := base64.StdEncoding.DecodeString(customData)
				require.NoError(t, err)
				boothook := string(decoded)
				if archive {
					var parts []struct {
						Content string `yaml:"content"`
					}
					require.NoError(t, yaml.Unmarshal(decoded, &parts))
					require.NotEmpty(t, parts)
					boothook = parts[0].Content
				}
				_, content, ok := strings.Cut(boothook, "base64 -d >"+AKSNodeConfigFilePath+"\n")
				require.True(t, ok)
				encoded, _, ok := strings.Cut(content, "\nEOF")
				require.True(t, ok)
				config, err := base64.StdEncoding.DecodeString(encoded)
				require.NoError(t, err)
				restored, err := UnmarshalConfigurationV1(config)
				require.NoError(t, err)
				require.Equal(t, mode, restored.GetProvisioningMode())
				require.NotContains(t, boothook, AKSNodeConfigFilePath+".mode")

				flatcar := decodeFlatcarCustomData(t, cfg)
				storage, ok := flatcar["storage"].(map[string]any)
				require.True(t, ok)
				files, ok := storage["files"].([]any)
				require.True(t, ok)
				require.Len(t, files, 1)
				file, ok := files[0].(map[string]any)
				require.True(t, ok)
				contents, ok := file["contents"].(map[string]any)
				require.True(t, ok)
				require.Equal(t, "data:;base64,"+encoded, contents["source"])
			})
		}
	}
}

// decodeBoothook extracts the decoded cloud-boothook part from the base64-encoded custom data.
func decodeBoothook(t *testing.T, cfg *aksnodeconfigv1.Configuration) string {
	t.Helper()
	customData, err := CustomData(cfg)
	require.NoError(t, err)
	decoded, err := base64.StdEncoding.DecodeString(customData)
	require.NoError(t, err)
	sections := strings.SplitN(string(decoded), "\r\n\r\n", 2)
	require.Len(t, sections, 2)
	message := textproto.MIMEHeader{}
	for line := range strings.SplitSeq(sections[0], "\r\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, ": ", 2)
		require.Len(t, parts, 2)
		message.Add(parts[0], parts[1])
	}
	_, params, err := mime.ParseMediaType(message.Get("Content-Type"))
	require.NoError(t, err)
	reader := multipart.NewReader(strings.NewReader(sections[1]), params["boundary"])
	part, err := reader.NextPart()
	require.NoError(t, err)
	require.Equal(t, "text/cloud-boothook", part.Header.Get("Content-Type"))
	boothook, err := io.ReadAll(part)
	require.NoError(t, err)
	return string(boothook)
}

func TestEnabledFeaturesBlockEmptyWhenDisabled(t *testing.T) {
	// The empty return is the load-bearing byte-identity guarantee: with no features set the
	// boothook template's %[4]s placeholder expands to "", so custom data is byte-identical to
	// the output produced before this feature existed. This protects the 6-month VHD window.
	require.Empty(t, enabledFeaturesBlock(&aksnodeconfigv1.Configuration{}), "expected no features block when EnabledFeatures is unset")
	require.Empty(t, enabledFeaturesBlock(&aksnodeconfigv1.Configuration{EnabledFeatures: map[string]string{}}))
}

func TestCustomDataOmitsEnabledFeaturesWhenHotfixDisabled(t *testing.T) {
	// Off-case: no enabled_features.sh write anywhere in the boothook, and no ENABLE_PROVISIONING_HOTFIX.
	off := decodeBoothook(t, &aksnodeconfigv1.Configuration{})
	require.NotContains(t, off, "enabled_features.sh")
	require.NotContains(t, off, "ENABLE_PROVISIONING_HOTFIX")
	require.NotContains(t, off, "81_azure_skip_ready_report.cfg")
	require.NotContains(t, off, "experimental_skip_ready_report")
	require.NotContains(t, off, "/var/lib/waagent/provisioned")

	// Byte-identity: an empty features map must produce the same output as an unset one.
	emptyMap := decodeBoothook(t, &aksnodeconfigv1.Configuration{EnabledFeatures: map[string]string{}})
	require.Equal(t, off, emptyMap)
}

func TestCustomDataWritesEnabledFeaturesWhenHotfixEnabled(t *testing.T) {
	on := decodeBoothook(t, &aksnodeconfigv1.Configuration{EnabledFeatures: map[string]string{"ENABLE_PROVISIONING_HOTFIX": "true"}})

	// Written via a quoted heredoc to the shared feature-flag path, chmod 0600, literal KEY=VALUE line.
	require.Contains(t, on, "cat <<'EOF' >/opt/azure/containers/enabled_features.sh")
	require.Contains(t, on, "\nENABLE_PROVISIONING_HOTFIX=true\n")
	require.Contains(t, on, "chmod 0600 /opt/azure/containers/enabled_features.sh")

	// The features file must be written BEFORE the service starts, so the wrapper can read it.
	featuresIdx := strings.Index(on, "enabled_features.sh")
	startIdx := strings.Index(on, "systemctl start --no-block aks-node-controller.service")
	require.NotEqual(t, -1, featuresIdx)
	require.NotEqual(t, -1, startIdx)
	require.Less(t, featuresIdx, startIdx, "enabled_features.sh must be written before the service starts")
	require.NotContains(t, on, "81_azure_skip_ready_report.cfg")
	require.NotContains(t, on, "experimental_skip_ready_report")
	require.NotContains(t, on, "/var/lib/waagent/provisioned")
}

func TestCustomDataAddsReadyReportHandoffWhenCustomDataOnlyProvisioningEnabled(t *testing.T) {
	customData, err := CustomData(&aksnodeconfigv1.Configuration{CustomDataOnlyProvisioning: true})
	require.NoError(t, err)
	decoded, err := base64.StdEncoding.DecodeString(customData)
	require.NoError(t, err)
	on := string(decoded)

	require.True(t, strings.HasPrefix(on, "#cloud-config-archive\n"))
	require.NotContains(t, on, "MIME-Version:")
	require.NotContains(t, on, "multipart/mixed")
	require.NotContains(t, on, "# azure-experimental-node-ready")
	require.Contains(t, on, "experimental_skip_ready_report: true")
	require.Contains(t, on, "touch /var/lib/waagent/experimental_skip_ready_report")
	require.Contains(t, on, "if [ -s /sys/class/dmi/id/product_uuid ]; then")
	require.Contains(t, on, "cat /sys/class/dmi/id/product_uuid > /var/lib/waagent/provisioned")
	require.Contains(t, on, AKSNodeConfigFilePath)
	require.Contains(t, on, "systemctl start --no-block aks-node-controller.service")
	var parts []struct {
		Type    string `yaml:"type"`
		Content string `yaml:"content"`
	}
	require.NoError(t, yaml.Unmarshal(decoded, &parts))
	require.Len(t, parts, 2)
	require.Equal(t, "text/cloud-boothook", parts[0].Type)
	require.True(t, strings.HasPrefix(parts[0].Content, "#!/bin/bash\n"))
	require.Contains(t, parts[0].Content, AKSNodeConfigFilePath)
	require.Contains(t, parts[0].Content, "/var/lib/waagent/provisioned")
	require.Equal(t, "text/cloud-config", parts[1].Type)
	var config struct {
		Datasource map[string]map[string]bool `yaml:"datasource"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(parts[1].Content), &config))
	require.True(t, config.Datasource["Azure"]["experimental_skip_ready_report"])
	cmd := exec.Command("bash", "-n")
	cmd.Stdin = strings.NewReader(parts[0].Content)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, string(output))
}

func TestCustomDataArchivePreservesScriptBytes(t *testing.T) {
	for _, value := range []string{
		"quoted: # text \"backslash\\\"\ttab",
		"Unicode: \u0085\u2028\u2029",
		"",
	} {
		cfg := &aksnodeconfigv1.Configuration{
			CustomDataOnlyProvisioning: true,
			EnabledFeatures:            map[string]string{"TEST_FEATURE": value},
		}
		customData, err := CustomData(cfg)
		require.NoError(t, err)
		decoded, err := base64.StdEncoding.DecodeString(customData)
		require.NoError(t, err)
		var parts []struct {
			Type    string `yaml:"type"`
			Content string `yaml:"content"`
		}
		require.NoError(t, yaml.Unmarshal(decoded, &parts))
		require.Len(t, parts, 2)
		configJSON, err := MarshalConfigurationV1(cfg)
		require.NoError(t, err)
		boothook := fmt.Sprintf(boothookTemplate, readyReportHandoffBlock(cfg),
			AKSNodeConfigFilePath, base64.StdEncoding.EncodeToString(configJSON), enabledFeaturesBlock(cfg))
		require.Equal(t, "text/cloud-boothook", parts[0].Type)
		require.Equal(t, strings.TrimPrefix(boothook, "#cloud-boothook\n"), parts[0].Content)
		require.Equal(t, "text/cloud-config", parts[1].Type)
		require.Equal(t, readyReportCloudConfig, parts[1].Content)
		repeated, err := CustomData(cfg)
		require.NoError(t, err)
		require.Equal(t, customData, repeated)
	}
}

func TestEnabledFeaturesBlockRendersMultipleSortedFeatures(t *testing.T) {
	// Multiple toggles render as sorted KEY=VALUE lines so the output is deterministic.
	block := enabledFeaturesBlock(&aksnodeconfigv1.Configuration{EnabledFeatures: map[string]string{
		"ZED_FEATURE":                "1",
		"ENABLE_PROVISIONING_HOTFIX": "true",
	}})
	require.Contains(t, block, "ENABLE_PROVISIONING_HOTFIX=true\nZED_FEATURE=1\n")
}

func TestEnabledFeaturesBlockSkipsInvalidKeys(t *testing.T) {
	// Keys the wrapper would reject (leading digit, dash, empty) are dropped. When only invalid
	// keys are present, no block is emitted so custom data stays byte-identical to the default.
	require.Empty(t, enabledFeaturesBlock(&aksnodeconfigv1.Configuration{EnabledFeatures: map[string]string{
		"1BAD": "x", "has-dash": "y", "": "z",
	}}))

	// A mix keeps only the valid identifier.
	block := enabledFeaturesBlock(&aksnodeconfigv1.Configuration{EnabledFeatures: map[string]string{
		"1BAD": "x", "GOOD_KEY": "1",
	}})
	require.Contains(t, block, "GOOD_KEY=1\n")
	require.NotContains(t, block, "1BAD")
}

func TestEnabledFeaturesBlockSkipsValuesWithNewlines(t *testing.T) {
	// A value containing a newline/CR would inject extra lines into the heredoc, so the entry
	// is dropped. When it's the only entry, no block is emitted.
	require.Empty(t, enabledFeaturesBlock(&aksnodeconfigv1.Configuration{EnabledFeatures: map[string]string{
		"INJECT": "true\nEVIL=1",
	}}))
	require.Empty(t, enabledFeaturesBlock(&aksnodeconfigv1.Configuration{EnabledFeatures: map[string]string{
		"CR": "a\rb",
	}}))

	// A clean entry alongside a newline-tainted one keeps only the clean one.
	block := enabledFeaturesBlock(&aksnodeconfigv1.Configuration{EnabledFeatures: map[string]string{
		"INJECT": "x\nEVIL=1", "GOOD_KEY": "1",
	}})
	require.Contains(t, block, "GOOD_KEY=1\n")
	require.NotContains(t, block, "EVIL")
}

func TestEnabledFeaturesFilePathMatchesWrapperContract(t *testing.T) {
	// Shared contract with the wrapper's FEATURES_PATH default; if it changes here it must
	// change there too, or the wrapper will never read the file.
	require.Equal(t, "/opt/azure/containers/enabled_features.sh", EnabledFeaturesFilePath)
}

func TestMarshalUnmarshalWithPopulatedConfig(t *testing.T) {
	t.Run("fully populated config marshals to >100 bytes", func(t *testing.T) {
		cfg := &aksnodeconfigv1.Configuration{}
		PopulateAllFields(cfg)

		marshaled, err := MarshalConfigurationV1(cfg)
		require.NoError(t, err)
		assert.Greater(t, len(marshaled), 100, "Fully populated config should marshal to >100 bytes")
		t.Logf("Marshaled %d bytes", len(marshaled))
	})

	t.Run("marshal and unmarshal round-trip preserves data", func(t *testing.T) {
		original := &aksnodeconfigv1.Configuration{}
		PopulateAllFields(original)

		// Marshal
		marshaled, err := MarshalConfigurationV1(original)
		require.NoError(t, err)

		// Unmarshal
		restored, err := UnmarshalConfigurationV1(marshaled)
		require.NoError(t, err)

		// Verify key fields preserved
		assert.Equal(t, original, restored)
	})
}
