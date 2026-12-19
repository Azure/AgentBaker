package nodeconfigutils

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"mime/multipart"
	"net/textproto"
	"os"
	"regexp"
	"sort"
	"strings"

	aksnodeconfigv1 "github.com/Azure/agentbaker/aks-node-controller/pkg/gen/aksnodeconfig/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"gopkg.in/yaml.v3"
)

const (
	CSE = "/opt/azure/containers/aks-node-controller provision-wait"

	AKSNodeConfigFilePath = "/opt/azure/containers/aks-node-controller-config.json"

	// EnabledFeaturesFilePath is read by the wrapper; must match its FEATURES_PATH.
	EnabledFeaturesFilePath = "/opt/azure/containers/enabled_features.sh"

	boothookTemplate = `#cloud-boothook
#!/bin/bash
set -euo pipefail

logger -t aks-boothook "boothook start $(date -Ins)"

mkdir -p /opt/azure/containers /var/lib/waagent /var/log/azure
%[1]s
nohup /bin/bash /opt/azure/containers/provision_preload.sh >/dev/null 2>&1 &

cat <<'EOF' | base64 -d >%[2]s
%[3]s
EOF
chmod 0600 %[2]s
%[4]s
logger -t aks-boothook "launching aks-node-controller $(date -Ins)"
if [ -f /opt/azure/containers/aks-node-controller-launcher.sh ]; then
	nohup /bin/bash /opt/azure/containers/aks-node-controller-launcher.sh > /var/log/azure/aks-node-controller.output 2>&1 &
else
	systemctl start --no-block aks-node-controller.service
fi
`

	cloudConfigTemplate = `#cloud-config
runcmd:
- echo "AKS Node Controller cloud-init completed at $(date)"
`

	readyReportCloudConfig = `datasource:
  Azure:
    experimental_skip_ready_report: true
`

	readyReportHandoffTemplate = `touch /var/lib/waagent/experimental_skip_ready_report
chmod 0644 /var/lib/waagent/experimental_skip_ready_report

# The patched datasource reads the archive's cloud-config flag before the boothook. WALinuxAgent reports Ready
# independently once ovf-env.xml and the SSH host key exist. A sentinel matching this
# instance's id makes it skip that report, leaving aks-node-controller as the only reporter.
if [ -s /sys/class/dmi/id/product_uuid ]; then
    cat /sys/class/dmi/id/product_uuid > /var/lib/waagent/provisioned
    chmod 0644 /var/lib/waagent/provisioned
fi`

	flatcarTemplate = `{
     "ignition": { "version": "3.4.0" },
     "storage": {
       "files": [{
         "path": "/opt/azure/containers/aks-node-controller-config.json",
         "mode": 384,
         "contents": { "source": "data:;base64,%[1]s" }
       }]
     }
    }`
)

// CustomData builds base64-encoded VM custom data for cloud-init. CustomData-only provisioning
// requires patched cloud-init and uses a cloud-config-archive with a provisioning boothook
// and a separate cloud-config datasource override.
// Other modes retain the boothook and cloud-config parts in a MIME multipart document.
func CustomData(cfg *aksnodeconfigv1.Configuration) (string, error) {
	aksNodeConfigJSON, err := MarshalConfigurationV1(cfg)
	if err != nil {
		return "", fmt.Errorf("failed to marshal nbc, error: %w", err)
	}

	encodedAksNodeConfigJSON := base64.StdEncoding.EncodeToString(aksNodeConfigJSON)
	boothook := fmt.Sprintf(
		boothookTemplate,
		readyReportHandoffBlock(cfg),
		AKSNodeConfigFilePath,
		encodedAksNodeConfigJSON,
		enabledFeaturesBlock(cfg),
	)

	if cfg.GetCustomDataOnlyProvisioning() {
		script := strings.TrimPrefix(boothook, "#cloud-boothook\n")
		parts := []struct {
			Type    string    `yaml:"type"`
			Content yaml.Node `yaml:"content"`
		}{
			{
				Type: "text/cloud-boothook",
				// Quoting preserves Unicode line separators as script bytes, not YAML line breaks.
				Content: yaml.Node{Kind: yaml.ScalarNode, Style: yaml.DoubleQuotedStyle, Value: script},
			},
			{
				Type:    "text/cloud-config",
				Content: yaml.Node{Kind: yaml.ScalarNode, Style: yaml.LiteralStyle, Value: readyReportCloudConfig},
			},
		}
		archive, err := yaml.Marshal(parts)
		if err != nil {
			return "", fmt.Errorf("failed to marshal cloud-config archive: %w", err)
		}
		customData := "#cloud-config-archive\n" + string(archive)
		return base64.StdEncoding.EncodeToString([]byte(customData)), nil
	}

	var customData bytes.Buffer
	writer := multipart.NewWriter(&customData)

	fmt.Fprintf(&customData, "MIME-Version: 1.0\r\n")
	fmt.Fprintf(&customData, "Content-Type: multipart/mixed; boundary=%q\r\n\r\n", writer.Boundary())

	if err := writeMIMEPart(writer, "text/cloud-boothook", boothook); err != nil {
		return "", fmt.Errorf("failed to write boothook part: %w", err)
	}
	if err := writeMIMEPart(writer, "text/cloud-config", cloudConfigTemplate); err != nil {
		return "", fmt.Errorf("failed to write cloud-config part: %w", err)
	}
	if err := writer.Close(); err != nil {
		return "", fmt.Errorf("failed to finalize multipart custom data: %w", err)
	}

	return base64.StdEncoding.EncodeToString(customData.Bytes()), nil
}

func readyReportHandoffBlock(cfg *aksnodeconfigv1.Configuration) string {
	if !cfg.GetCustomDataOnlyProvisioning() {
		return ""
	}
	return readyReportHandoffTemplate
}

// CustomDataFlatcar builds base64-encoded custom data for Flatcar Container Linux nodes.
// Unlike Ubuntu/Azure Linux which use cloud-init,
// Flatcar uses Ignition (configured via Butane) to process machine configuration. Ignition
// consumes a JSON document that declaratively specifies files to write to disk, so we embed
// the node config directly as a base64 data URI in an Ignition storage entry instead of
// wrapping it in a MIME multipart boothook script.
func CustomDataFlatcar(cfg *aksnodeconfigv1.Configuration) (string, error) {
	aksNodeConfigJSON, err := MarshalConfigurationV1(cfg)
	if err != nil {
		return "", fmt.Errorf("failed to marshal nbc, error: %w", err)
	}

	encodedAksNodeConfigJSON := base64.StdEncoding.EncodeToString(aksNodeConfigJSON)
	customDataYAML := fmt.Sprintf(flatcarTemplate, encodedAksNodeConfigJSON)
	return base64.StdEncoding.EncodeToString([]byte(customDataYAML)), nil
}

// writeMIMEPart writes a single part to a MIME multipart message. Cloud-init expects custom data
// as a MIME multipart document where each part carries a Content-Type that tells cloud-init how to
// process it (e.g. "text/cloud-boothook" for early-boot scripts, "text/cloud-config" for declarative
// cloud-config YAML). This helper creates one such part with the appropriate headers.
func writeMIMEPart(writer *multipart.Writer, contentType, content string) error {
	header := textproto.MIMEHeader{}
	header.Set("Content-Type", contentType)
	header.Set("MIME-Version", "1.0")
	header.Set("Content-Transfer-Encoding", "7bit")

	part, err := writer.CreatePart(header)
	if err != nil {
		return err
	}

	_, err = part.Write([]byte(content))
	return err
}

// enabledFeaturesBlock returns the boothook snippet writing the enabled-features file, or ""
// when no valid feature is set (keeping custom data byte-identical to the default for VHD
// compat). Keys are sorted for deterministic output and filtered to valid shell identifiers -
// the same set the wrapper parses. Entries whose value contains a newline or carriage return
// are dropped so a single entry can never expand into multiple lines in the heredoc.
func enabledFeaturesBlock(cfg *aksnodeconfigv1.Configuration) string {
	features := cfg.GetEnabledFeatures()
	keys := make([]string, 0, len(features))
	for k, v := range features {
		if isValidFeatureKey(k) && !strings.ContainsAny(v, "\n\r") {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return ""
	}
	sort.Strings(keys)
	var lines strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&lines, "%s=%s\n", k, features[k])
	}
	return fmt.Sprintf(`cat <<'EOF' >%[1]s
%[2]sEOF
chmod 0600 %[1]s
`, EnabledFeaturesFilePath, lines.String())
}

// featureKeyRe matches a valid shell identifier ([a-zA-Z_][a-zA-Z0-9_]*) - the same set the
// aks-node-controller wrapper parses out of enabled_features.sh.
var featureKeyRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// isValidFeatureKey reports whether k is a valid shell identifier the wrapper would accept.
func isValidFeatureKey(k string) bool {
	return featureKeyRe.MatchString(k)
}

func MarshalConfigurationV1(cfg *aksnodeconfigv1.Configuration) ([]byte, error) {
	options := protojson.MarshalOptions{
		UseEnumNumbers: false,
		UseProtoNames:  true,
		Indent:         "  ",
	}
	return options.Marshal(cfg)
}

func UnmarshalConfigurationV1(data []byte) (*aksnodeconfigv1.Configuration, error) {
	cfg := &aksnodeconfigv1.Configuration{}
	options := protojson.UnmarshalOptions{
		DiscardUnknown: true, // ignore unknown fields to allow forward compatibility
	}
	err := options.Unmarshal(data, cfg)
	return cfg, err
}

// LoadValidatedConfigurationV1 reads, decodes, and validates AKSNodeConfig from a regular file.
// It is the single loader for provisioning and for diagnostics that snapshot the same input.
func LoadValidatedConfigurationV1(path string) (*aksnodeconfigv1.Configuration, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("open provision file %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("provision file %s must be a regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("open provision file %s: %w", path, err)
	}
	cfg, err := UnmarshalConfigurationV1(data)
	if err != nil {
		return nil, fmt.Errorf("decode provision config: %w", err)
	}
	// TODO: "v0" were a mistake. We are not going to have different logic maintaining both v0 and v1
	// Disallow "v0" after some time (allow some time to update consumers)
	if err := Validate(cfg); err != nil {
		return nil, fmt.Errorf("validate provision config: %w", err)
	}
	return cfg, nil
}

// Validate checks required fields, then validates and normalizes provisioning settings in place.
// Producers (RP, E2E) call it before serialization and ANC calls it before rendering, so both
// sides enforce the same contract. It is idempotent.
func Validate(cfg *aksnodeconfigv1.Configuration) error {
	requiredStrings := map[string]string{
		"version":                                           cfg.GetVersion(),
		"auth_config.subscription_id":                       cfg.GetAuthConfig().GetSubscriptionId(),
		"cluster_config.resource_group":                     cfg.GetClusterConfig().GetResourceGroup(),
		"cluster_config.location":                           cfg.GetClusterConfig().GetLocation(),
		"cluster_config.cluster_network_config.vnet_name":   cfg.GetClusterConfig().GetClusterNetworkConfig().GetVnetName(),
		"cluster_config.cluster_network_config.route_table": cfg.GetClusterConfig().GetClusterNetworkConfig().GetRouteTable(),
		"api_server_config.api_server_name":                 cfg.GetApiServerConfig().GetApiServerName(),
	}

	for field, value := range requiredStrings {
		if value == "" {
			return fmt.Errorf("required field %v is missing", field)
		}
	}
	return validateAndNormalize(cfg)
}
