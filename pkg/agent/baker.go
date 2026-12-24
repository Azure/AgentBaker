// Copyright (c) Microsoft Corporation. All rights reserved.
// Licensed under the MIT license.

package agent

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/template"
	"unicode/utf8"

	"github.com/Azure/agentbaker/parts"
	"github.com/Azure/agentbaker/pkg/agent/datamodel"
	"github.com/Azure/go-autorest/autorest/to"
	base0_5 "github.com/coreos/butane/base/v0_5"
	butanecommon "github.com/coreos/butane/config/common"
	flatcar1_1 "github.com/coreos/butane/config/flatcar/v1_1"
	"gopkg.in/yaml.v3"
)

const (
	MaxCustomDataLength = 87380
)

// TemplateGenerator represents the object that performs the template generation.
type TemplateGenerator struct{}

// InitializeTemplateGenerator creates a new template generator object.
func InitializeTemplateGenerator() *TemplateGenerator {
	t := &TemplateGenerator{}
	return t
}

// GetNodeBootstrappingPayload get node bootstrapping data.
// This function only can be called after the validation of the input NodeBootstrappingConfiguration.
func (t *TemplateGenerator) getNodeBootstrappingPayload(config *datamodel.NodeBootstrappingConfiguration) string {
	if config.AgentPoolProfile.IsWindows() {
		return t.getWindowsNodeBootstrappingPayload(config)
	}

	return t.getLinuxNodeBootstrappingPayload(config)
}

const (
	cseScriptlessPhase2Template = `echo '%s' | base64 -d | gzip -d > /opt/azure/containers/boothook.sh` +
		` && chmod 0600 /opt/azure/containers/boothook.sh` +
		` && { [ -e /opt/bin/boothook.sh ] || /bin/bash /opt/azure/containers/boothook.sh; }` +
		` && /opt/azure/containers/aks-node-controller provision-wait`
	boothookTemplate = `#cloud-boothook
#!/bin/bash
set -euo pipefail

[ -e /opt/azure/containers/provision.complete ] && exit 0

logger -t aks-boothook "boothook start $(date -Ins)"

mkdir -p /opt/bin /opt/azure/containers /var/lib/waagent /var/log/azure
`
	boothookProvisionTemplate = `
nohup /bin/bash /opt/azure/containers/provision_preload.sh >/dev/null 2>&1 &

%s
`
	hotfixMarkerTemplate = `
#hotfix-marker
`
	readyReportCloudConfig = `datasource:
  Azure:
    experimental_skip_ready_report: true
`
	readyReportHandoffTemplate = `touch /var/lib/waagent/experimental_skip_ready_report
chmod 0644 /var/lib/waagent/experimental_skip_ready_report

# The patched Azure datasource reads the archive's cloud-config flag before the boothook runs.
# WALinuxAgent reports Ready independently once ovf-env.xml and the SSH host key exist.
# A sentinel matching this instance's id makes it skip that report, leaving
# aks-node-controller as the only reporter.
if [ -s /sys/class/dmi/id/product_uuid ]; then
    cat /sys/class/dmi/id/product_uuid > /var/lib/waagent/provisioned
    chmod 0644 /var/lib/waagent/provisioned
fi`
	cseDownloaderTemplate = `
if [ -f /opt/azure/containers/fetch_provision_config.py ]; then
	python3 /opt/azure/containers/fetch_provision_config.py --output /opt/bin/boothook.sh --timeout 60 >>/var/log/azure/aks-early-boothook.log 2>&1 || exit 0
fi

if [ -f /opt/bin/boothook.sh ]; then
	logger -t aks-boothook "starting /opt/bin/boothook.sh $(date -Ins)"
	nohup /bin/bash /opt/bin/boothook.sh >/dev/null 2>&1 &
fi
`

	serviceStartTemplate = `
logger -t aks-boothook "launching aks-node-controller $(date -Ins)"
if [ -f /opt/azure/containers/aks-node-controller-launcher.sh ]; then
	nohup /bin/bash /opt/azure/containers/aks-node-controller-launcher.sh > /var/log/azure/aks-node-controller.output 2>&1 &
else
	systemctl start --no-block aks-node-controller.service
fi
`
	cseBootHookTemplate = `#!/bin/bash
set -euo pipefail
%s
`
	// boothookFileEntry is appended to the boothook for each additional file.
	// It writes gzipped+base64-encoded content to disk before starting aks-node-controller.
	boothookFileEntry = `
cat <<'EOF' | base64 -d | gzip -d >%[1]s
%[2]s
EOF
chmod 0600 %[1]s
`
	flatcarTemplate = `{
     "ignition": { "version": "3.4.0" },
     "storage": {
       "files": [%s]
      }
    }`

	flatcarAutoTemplate = `{
     "ignition": { "version": "3.4.0" },
     "systemd": {
       "units": [{
         "name": "aks-node-controller.service",
         "enabled": true
       }]
     },
     "storage": {
       "files": [%s],
       "links": [{
         "path": "/etc/systemd/system/basic.target.wants/aks-node-controller.service",
         "target": "/etc/systemd/system/aks-node-controller.service",
         "overwrite": true
       }]
      }
	}`
	// flatcarFileEntry is an Ignition file entry appended to the files array
	// when additional files are provided. Entries are joined with "," by
	// buildScriptlessCustomData to form a valid JSON array.
	flatcarFileEntry = `
	   {
        "path": "%[1]s",
        "mode": 384,
        "contents": { "compression": "gzip","source": "data:;base64,%[2]s" }
       }`
)

func (t *TemplateGenerator) getWindowsNodeBootstrappingPayload(config *datamodel.NodeBootstrappingConfiguration) string {
	// this might seem strange that we're encoding the custom data to a JSON string and then extracting it, but without that serialisation and deserialisation
	// lots of tests fail.
	customData := getCustomDataFromJSON(t.getWindowsNodeCustomDataJSONObject(config))
	return base64.StdEncoding.EncodeToString([]byte(customData))
}

func (t *TemplateGenerator) getLinuxNodeBootstrappingPayload(config *datamodel.NodeBootstrappingConfiguration) string {
	if supportsScriptlessProvisioning(config) {
		return t.getScriptlessBoothook(config)
	}

	var encoded string
	if config.IsFlatcar() || config.IsACL() {
		customData := getCustomDataFromJSON(t.getFlatcarLinuxNodeCustomDataJSONObject(config))
		encoded = base64.StdEncoding.EncodeToString([]byte(customData))
	} else {
		customData := t.getLinuxNodeCustomData(config)
		encoded = getBase64EncodedGzippedCustomScriptFromStr(customData)
	}
	return encoded
}

type encodedFile struct {
	path    string
	content string
}

// getScriptlessBoothook builds custom data for scriptless provisioning.
// It encodes the node custom data, cse downloader script
// into the appropriate format (cloud-config, boothook or flatcar ignition).
func (t *TemplateGenerator) getScriptlessBoothook(config *datamodel.NodeBootstrappingConfiguration) string {
	config.DisableCustomData = true
	config.EnableScriptlessCSECmd = true
	nodeCustomData := t.getLinuxNodeCustomData(config)
	encodedNodeCustomData := getBase64EncodedGzippedCustomScriptFromStr(nodeCustomData)

	// hotfixJSONFile is optional: only VHDs that bake a static default hotfix
	// pointer ship this file. Skip silently when it's absent from the embedded parts FS.
	var encodedHotfixJSON string
	if b, err := parts.Templates.ReadFile(hotfixJSONFile); err == nil {
		encodedHotfixJSON = getBase64EncodedGzippedCustomScriptFromStr(string(b))
	}

	// enabledFeaturesFile is dropped only when at least one feature toggle is set. Its KEY=VALUE
	// contents are read by the aks-node-controller wrapper (FEATURES_PATH). Empty content =>
	// skipped by buildScriptlessCustomData, keeping custom data byte-identical when no toggle is set.
	var encodedEnabledFeatures string
	if content := renderEnabledFeatures(config.EnabledFeatures); content != "" {
		encodedEnabledFeatures = getBase64EncodedGzippedCustomScriptFromStr(content)
	}

	// Use an ordered slice (not a map) so the rendered customData is deterministic
	// across runs/tests instead of depending on Go's randomized map iteration order.
	encodedFiles := []encodedFile{
		{aksNodeCustomDataFilepath, encodedNodeCustomData},
		{aksHotfixJSONFilepath, encodedHotfixJSON},
		{enabledFeaturesFilepath, encodedEnabledFeatures},
	}

	var customData, encodedCustomData string
	if config.IsFlatcar() || config.IsACL() {
		customData = buildScriptlessCustomData(flatcarTemplate, flatcarFileEntry, ",", encodedFiles)
		encodedCustomData = base64.StdEncoding.EncodeToString([]byte(customData))
	} else {
		provisionCustomData := buildScriptlessCustomData(boothookProvisionTemplate, boothookFileEntry, "\n", encodedFiles)
		encodedCustomData = base64.StdEncoding.EncodeToString([]byte(boothookTemplate + provisionCustomData + hotfixMarkerTemplate + cseDownloaderTemplate))
		customData = boothookTemplate
		if config.IsCustomDataOnlyProvisioningEnabled() {
			customData += readyReportHandoffTemplate
		}
		customData += provisionCustomData
	}

	if config.ScriptlessCSEProvisionMode {
		return encodedCustomData
	}

	var finalCustomData string
	config.ScriptlessCSEProvisionMode = false
	if config.IsFlatcar() || config.IsACL() {
		encodedFiles = append(encodedFiles, t.getScriptlessConfiguration(config)...)
		finalCustomData = buildScriptlessCustomData(flatcarAutoTemplate, flatcarFileEntry, ",", encodedFiles)
	} else {
		finalCustomData = customData + t.getScriptlessNBCCmd(config)
		if config.IsCustomDataOnlyProvisioningEnabled() {
			script := strings.TrimPrefix(finalCustomData, "#cloud-boothook\n")
			archive, err := buildCloudConfigArchive(script)
			if err != nil {
				panic(fmt.Errorf("failed to marshal cloud-config archive: %w", err))
			}
			finalCustomData = archive
		}
	}
	encodedFinalCustomData := base64.StdEncoding.EncodeToString([]byte(finalCustomData))
	if len(encodedFinalCustomData) < MaxCustomDataLength {
		return encodedFinalCustomData
	}
	config.CustomDataOnlyProvisioning = false
	config.ScriptlessCSEProvisionMode = true
	return encodedCustomData
}

func buildCloudConfigArchive(script string) (string, error) {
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
		return "", err
	}
	return "#cloud-config-archive\n" + string(archive), nil
}

// getScriptlessNBCCmd builds CSE for scriptless provisioning.
// It encodes AKSNodeConfig JSON and/or the NBC command according to the selected mode,
// into a single base64-encoded string for the cse scriptless phase2 template.
func (t *TemplateGenerator) getScriptlessNBCCmd(config *datamodel.NodeBootstrappingConfiguration) string {
	encodedFiles := t.getScriptlessConfiguration(config)
	customData := buildScriptlessCustomData(cseBootHookTemplate, boothookFileEntry, "\n", encodedFiles)
	customData += hotfixMarkerTemplate + serviceStartTemplate
	return customData
}

func (t *TemplateGenerator) getScriptlessConfiguration(config *datamodel.NodeBootstrappingConfiguration) []encodedFile {
	config.DisableCustomData = true
	config.EnableScriptlessCSECmd = true
	if config.EnableScriptlessAKSNodeConfig {
		return []encodedFile{
			{aksNodeConfigFilepath, getBase64EncodedGzippedCustomScriptFromStr(config.AKSNodeConfigJSON)},
		}
	}
	nbcCMD := t.getLinuxNodeCSECommand(config)
	encodedNBCCMD := getBase64EncodedGzippedCustomScriptFromStr(nbcCMD)
	var encodedAKSNodeConfig string
	if config.AKSNodeConfigJSON != "" {
		encodedAKSNodeConfig = getBase64EncodedGzippedCustomScriptFromStr(config.AKSNodeConfigJSON)
	}

	// Use an ordered slice (not a map) so the rendered customData is deterministic
	// across runs/tests instead of depending on Go's randomized map iteration order.
	return []encodedFile{
		{aksNbcCmdFilepath, encodedNBCCMD},
		{aksNodeConfigFilepath, encodedAKSNodeConfig},
	}
}

func supportsScriptlessProvisioning(config *datamodel.NodeBootstrappingConfiguration) bool {
	return config.EnableScriptlessNBCCSECmd || config.EnableScriptlessAKSNodeConfig || config.IsCustomDataOnlyProvisioningEnabled()
}

func validateScriptlessAKSNodeConfig(config *datamodel.NodeBootstrappingConfiguration) error {
	input := strings.TrimSpace(config.AKSNodeConfigJSON)
	if input == "" {
		return fmt.Errorf("EnableScriptlessAKSNodeConfig requires non-empty AKSNodeConfigJSON")
	}
	if !json.Valid([]byte(input)) || input[0] != '{' {
		return fmt.Errorf("EnableScriptlessAKSNodeConfig requires AKSNodeConfigJSON to be a valid JSON object")
	}
	return nil
}

// renderEnabledFeatures serializes the feature toggle map into sorted KEY=VALUE lines for
// enabled_features.sh. Keys are sorted so the output is deterministic (Go map iteration is
// randomized) and filtered to valid shell identifiers - the same set the aks-node-controller
// wrapper accepts. Entries whose value contains a newline or carriage return are dropped so a
// single map entry can never expand into multiple lines (preserving the one-KEY=VALUE-per-line
// contract). Returns "" when no valid entry remains so custom data stays byte-identical to today.
func renderEnabledFeatures(features map[string]string) string {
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
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%s\n", k, features[k])
	}
	return b.String()
}

// featureKeyRe matches a valid shell identifier ([a-zA-Z_][a-zA-Z0-9_]*) - the same set the
// aks-node-controller wrapper parses out of enabled_features.sh.
var featureKeyRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// isValidFeatureKey reports whether k is a valid shell identifier the wrapper would accept.
func isValidFeatureKey(k string) bool {
	return featureKeyRe.MatchString(k)
}

func buildScriptlessCustomData(cloudInitTemplate, fileListTemplate, separator string, encodedFiles []encodedFile) string {
	var fileList []string
	for _, f := range encodedFiles {
		if f.content == "" {
			continue
		}
		fileList = append(fileList, fmt.Sprintf(fileListTemplate, f.path, f.content))
	}

	return fmt.Sprintf(cloudInitTemplate, strings.Join(fileList, separator))
}

func (t *TemplateGenerator) getLinuxNodeCustomData(config *datamodel.NodeBootstrappingConfiguration) string {
	b, err := parts.Templates.ReadFile(kubernetesNodeCustomDataYaml)
	if err != nil {
		panic(err)
	}
	str, err := RenderLinuxNodeCustomDataTemplate(b, config)
	if err != nil {
		panic(err)
	}

	return str
}

const (
	encodingGZIP   = "gzip"
	encodingBase64 = "base64"
)

const (
	ignitionFilesTarPath      = "/var/lib/ignition/ignition-files.tar"
	ignitionBootcmdScriptPath = "/etc/ignition-bootcmds.sh"
	ignitionTarUnitName       = "ignition-file-extract.service"
)

type ignitionTarEntry struct {
	path     string
	mode     int64
	owner    string
	contents []byte
}

// buildIgnitionTarEntries converts cloud-init write_files and bootcmds into tar entries.
func buildIgnitionTarEntries(customData cloudInit) ([]ignitionTarEntry, error) {
	entries := make([]ignitionTarEntry, 0, len(customData.WriteFiles)+1)

	for _, file := range customData.WriteFiles {
		mode, err := strconv.ParseInt(file.Permissions, 8, 32)
		if err != nil {
			return nil, fmt.Errorf("failed to parse file mode: %w", err)
		}

		var contents []byte
		switch {
		case file.Content == "" || file.Encoding == "":
			contents = []byte(file.Content)
		case file.Encoding == encodingGZIP:
			decoded, err := getGzipDecodedValue([]byte(file.Content))
			if err != nil {
				return nil, fmt.Errorf("failed to decode gzip content for %s: %w", file.Path, err)
			}
			contents = decoded
		case file.Encoding == encodingBase64:
			decoded, err := base64.StdEncoding.DecodeString(file.Content)
			if err != nil {
				return nil, fmt.Errorf("failed to decode base64 content: %w", err)
			}
			contents = decoded
		default:
			return nil, fmt.Errorf("unsupported encoding %s for %s", file.Encoding, file.Path)
		}

		entry := ignitionTarEntry{
			path:     file.Path,
			mode:     mode,
			owner:    file.Owner,
			contents: contents,
		}
		entries = append(entries, entry)
	}

	if len(customData.BootCommands) > 0 {
		contents := strings.Join(append([]string{"#!/bin/sh"}, customData.BootCommands...), "\n")
		entries = append(entries, ignitionTarEntry{
			path:     ignitionBootcmdScriptPath,
			mode:     0o755,
			owner:    "root",
			contents: []byte(contents),
		})
	}

	return entries, nil
}

// buildIgnitionTarball builds a tar archive with relative paths for extraction at root.
func buildIgnitionTarball(entries []ignitionTarEntry) ([]byte, error) {
	buf := new(bytes.Buffer)
	tarWriter := tar.NewWriter(buf)

	for _, entry := range entries {
		path := strings.TrimLeft(entry.path, "/")
		header := &tar.Header{
			Name: path,
			Mode: entry.mode,
			Size: int64(len(entry.contents)),
			Uid:  0,
			Gid:  0,
		}
		if entry.owner != "" && entry.owner != "root" {
			header.Uname = entry.owner
		}
		if err := tarWriter.WriteHeader(header); err != nil {
			return nil, fmt.Errorf("failed to write tar header for %s: %w", entry.path, err)
		}
		if _, err := tarWriter.Write(entry.contents); err != nil {
			return nil, fmt.Errorf("failed to write tar contents for %s: %w", entry.path, err)
		}
	}

	if err := tarWriter.Close(); err != nil {
		return nil, fmt.Errorf("failed to close tar writer: %w", err)
	}

	return buf.Bytes(), nil
}

func cloudInitToButane(customData cloudInit, butaneYamlPath string) flatcar1_1.Config {
	butaneconfig := flatcar1_1.Config{}
	b, e := parts.Templates.ReadFile(butaneYamlPath)
	if e != nil {
		panic(fmt.Errorf("yaml file %s does not exist", butaneYamlPath))
	}
	if e = yaml.Unmarshal(b, &butaneconfig); e != nil {
		panic(fmt.Errorf("failed to unmarshal butane config: %w", e))
	}

	entries, err := buildIgnitionTarEntries(customData)
	if err != nil {
		panic(fmt.Errorf("failed to convert cloudInit data to tar entries: %w", err))
	}
	if len(entries) == 0 {
		return butaneconfig
	}

	tarball, err := buildIgnitionTarball(entries)
	if err != nil {
		panic(fmt.Errorf("failed to build ignition tarball: %w", err))
	}
	compressedTarball := getGzippedBufferFromBytes(tarball)
	dataURL := "data:;base64," + base64.StdEncoding.EncodeToString(compressedTarball)

	tarFile := base0_5.File{
		Path:      ignitionFilesTarPath,
		Mode:      new(0o600),
		Overwrite: new(true),
		Contents: base0_5.Resource{
			Source:      new(dataURL),
			Compression: new(encodingGZIP),
		},
	}
	butaneconfig.Storage.Files = append(butaneconfig.Storage.Files, tarFile)
	return butaneconfig
}

// getFlatcarLinuxNodeCustomDataJSONObject returns Linux customData JSON object in the form
// { "customData": "<customData string>" } for Flatcar-based distros (Flatcar and ACL).
// ACL (Azure Container Linux) is Flatcar-based and uses the same Ignition/Butane pipeline,
// so this function handles both cases.
func (t *TemplateGenerator) getFlatcarLinuxNodeCustomDataJSONObject(config *datamodel.NodeBootstrappingConfiguration) string {
	// get parameters
	parameters := getParameters(config)
	// get variable cloudInit
	variables := getCustomDataVariables(config)
	str, e := t.getSingleLine(kubernetesNodeCustomDataYaml, config.AgentPoolProfile, getBakerFuncMap(config, parameters, variables), true)
	if e != nil {
		panic(e)
	}
	var customData cloudInit
	if e = yaml.Unmarshal([]byte(str), &customData); e != nil {
		panic(fmt.Errorf("failed to unmarshal customData: %w", e))
	}
	if len(customData.WriteFiles) == 0 {
		panic(fmt.Errorf("no write files found in customData"))
	}

	butaneYamlPath := kubernetesFlatcarNodeCustomDataYaml
	if config.IsACL() {
		butaneYamlPath = kubernetesACLNodeCustomDataYaml
	}
	var butaneconfig = cloudInitToButane(customData, butaneYamlPath)
	ignition, report, e := butaneconfig.ToIgn3_4(butanecommon.TranslateOptions{})
	if e != nil {
		panic(fmt.Errorf("butane -> ignition: error: %w:\n%s", e, report.String()))
	}
	if len(report.Entries) > 0 {
		panic(fmt.Errorf("butane -> ignition: warning:\n%s", report.String()))
	}
	ignjson, e := json.Marshal(ignition)
	if e != nil {
		panic(fmt.Errorf("failed to marshal Ignition config: %w", e))
	}

	escstr := escapeSingleLine(string(ignjson))

	return fmt.Sprintf("{\"customData\": \"%s\"}", escstr)
}

// GetWindowsNodeCustomDataJSONObject returns Windows customData JSON object in the form.
// { "customData": "<customData string>" }.
func (t *TemplateGenerator) getWindowsNodeCustomDataJSONObject(config *datamodel.NodeBootstrappingConfiguration) string {
	cs := config.ContainerService
	profile := config.AgentPoolProfile
	// get parameters
	parameters := getParameters(config)
	// get variable custom data
	variables := getWindowsCustomDataVariables(config)
	str, e := t.getSingleLineForTemplate(kubernetesWindowsAgentCustomDataPS1, profile, getBakerFuncMap(config, parameters, variables), false)

	if e != nil {
		panic(e)
	}

	preprovisionCmd := ""
	if profile.PreprovisionExtension != nil {
		preprovisionCmd = makeAgentExtensionScriptCommands(cs, profile)
	}

	str = strings.ReplaceAll(str, "PREPROVISION_EXTENSION", escapeSingleLine(strings.TrimSpace(preprovisionCmd)))
	return fmt.Sprintf("{\"customData\": \"%s\"}", str)
}

// GetNodeBootstrappingCmd get node bootstrapping cmd.
// This function only can be called after the validation of the input NodeBootstrappingConfiguration.
func (t *TemplateGenerator) getNodeBootstrappingCmd(config *datamodel.NodeBootstrappingConfiguration) string {
	if config.AgentPoolProfile.IsWindows() {
		return t.getWindowsNodeCSECommand(config)
	}
	if supportsScriptlessProvisioning(config) {
		if config.ScriptlessCSEProvisionMode {
			cseCmd := getBase64EncodedGzippedCustomScriptFromStr(t.getScriptlessNBCCmd(config))
			return fmt.Sprintf(cseScriptlessPhase2Template, cseCmd)
		}
		return "/opt/azure/containers/aks-node-controller provision-wait"
	}
	return t.getLinuxNodeCSECommand(config)
}

// getLinuxNodeCSECommand returns Linux node custom script extension execution command.
func (t *TemplateGenerator) getLinuxNodeCSECommand(config *datamodel.NodeBootstrappingConfiguration) string {
	// get parameters
	parameters := getParameters(config)
	// get variable
	variables := getCSECommandVariables(config)
	// NOTE: that CSE command will be executed by VM/VMSS extension so it doesn't need extra escaping like custom data does
	str, e := t.getSingleLine(
		kubernetesCSECommandString,
		config.AgentPoolProfile,
		getBakerFuncMap(config, parameters, variables),
		true,
	)

	if e != nil {
		panic(e)
	}
	// NOTE: we break the one-line CSE command into different lines in a file for better management
	// so we need to combine them into one line here
	return strings.ReplaceAll(str, "\n", " ")
}

// getWindowsNodeCSECommand returns Windows node custom script extension execution command.
func (t *TemplateGenerator) getWindowsNodeCSECommand(config *datamodel.NodeBootstrappingConfiguration) string {
	// get parameters
	parameters := getParameters(config)
	// get variable
	variables := getCSECommandVariables(config)

	// NOTE: that CSE command will be executed by VMSS extension so it doesn't need extra escaping like custom data does
	str, e := t.getSingleLine(
		kubernetesWindowsAgentCSECommandPS1,
		config.AgentPoolProfile,
		getBakerFuncMap(config, parameters, variables),
		false,
	)

	if e != nil {
		panic(e)
	}
	/* NOTE(qinahao): windows cse cmd uses escaped \" to quote Powershell command in
	[csecmd.p1](https://github.com/Azure/AgentBaker/blob/master/parts/windows/csecmd.ps1). */
	// to not break go template parsing. We switch \" back to " otherwise Azure ARM template will escape \ to be \\\"
	str = strings.ReplaceAll(str, `\"`, `"`)

	// NOTE: we break the one-line CSE command into different lines in a file for better management
	// so we need to combine them into one line here
	return strings.ReplaceAll(str, "\n", " ")
}

// getSingleLineForTemplate returns the file as a single line for embedding in an arm template.
func (t *TemplateGenerator) getSingleLineForTemplate(textFilename string, profile any, funcMap template.FuncMap, isLinux bool) (string, error) {
	expandedTemplate, err := t.getSingleLine(textFilename, profile, funcMap, isLinux)
	if err != nil {
		return "", err
	}

	textStr := escapeSingleLine(expandedTemplate)

	return textStr, nil
}

// getSingleLine returns the file as a single line.
func (t *TemplateGenerator) getSingleLine(textFilename string, profile any, funcMap template.FuncMap, isLinux bool) (string, error) {
	b, err := parts.Templates.ReadFile(textFilename)
	if err != nil {
		return "", fmt.Errorf("yaml file %s does not exist", textFilename)
	}
	if isLinux {
		b = removeComments(b)
	}

	// use go templates to process the text filename
	templ := template.New("customdata template").Option("missingkey=zero").Funcs(funcMap)
	if _, err = templ.New(textFilename).Parse(string(b)); err != nil {
		return "", fmt.Errorf("error parsing file %s: %w", textFilename, err)
	}

	var buffer bytes.Buffer
	if err = templ.ExecuteTemplate(&buffer, textFilename, profile); err != nil {
		return "", fmt.Errorf("error executing template for file %s: %w", textFilename, err)
	}
	expandedTemplate := buffer.String()

	return expandedTemplate, nil
}

// RenderLinuxNodeCustomDataTemplate renders a nodecustomdata template with the
// same variables and functions used by the production AgentBaker path.
// Callers must supply a complete configuration, as required by the production
// rendering helpers.
// File entries must use GetCloudInitFileEncodingLine and GetCloudInitFileContent
// to select the encoding for the delivery mode.
func RenderLinuxNodeCustomDataTemplate(templateContent []byte, config *datamodel.NodeBootstrappingConfiguration) (string, error) {
	parameters := getParameters(config)
	variables := getCustomDataVariables(config)
	templ := template.New("nodecustomdata template").
		Option("missingkey=zero").
		Funcs(getBakerFuncMap(config, parameters, variables))
	if _, err := templ.Parse(string(removeComments(templateContent))); err != nil {
		return "", fmt.Errorf("error parsing nodecustomdata template: %w", err)
	}

	var buffer bytes.Buffer
	if err := templ.Execute(&buffer, config.AgentPoolProfile); err != nil {
		return "", fmt.Errorf("error executing nodecustomdata template: %w", err)
	}
	return buffer.String(), nil
}

// Traditional custom data is gzipped as a whole, so its files need no inner encoding.
func usePlainCloudInit(config *datamodel.NodeBootstrappingConfiguration) bool {
	return !config.EnableScriptlessCSECmd && !config.IsFlatcar() && !config.IsACL()
}

func getCloudInitFileEncodingLine(config *datamodel.NodeBootstrappingConfiguration) string {
	if usePlainCloudInit(config) {
		return ""
	}
	return "encoding: " + encodingGZIP
}

func getCloudInitFileContent(config *datamodel.NodeBootstrappingConfiguration, content string) (string, error) {
	if usePlainCloudInit(config) {
		if !utf8.ValidString(content) {
			return "", fmt.Errorf("cloud-init file content contains invalid UTF-8")
		}
		// YAML quoting preserves Unicode line breaks that JSON leaves unescaped.
		encoded, err := yaml.Marshal(&yaml.Node{
			Kind:  yaml.ScalarNode,
			Style: yaml.DoubleQuotedStyle,
			Value: content,
		})
		return strings.TrimSuffix(string(encoded), "\n"), err
	}
	return "!!binary |\n    " + getBase64EncodedGzippedCustomScriptFromStr(content), nil
}

// getTemplateFuncMap returns the general purpose template func map from getContainerServiceFuncMap.
func getBakerFuncMap(config *datamodel.NodeBootstrappingConfiguration, params paramsMap, variables paramsMap) template.FuncMap {
	funcMap := getContainerServiceFuncMap(config)

	funcMap["GetCloudInitFileEncodingLine"] = func() string {
		return getCloudInitFileEncodingLine(config)
	}
	funcMap["GetCloudInitFileContent"] = func(content string) (string, error) {
		return getCloudInitFileContent(config, content)
	}

	funcMap["GetParameter"] = func(s string) any {
		v, ok := params[s].(paramsMap)
		if !ok || v["value"] == nil {
			// return empty string so we don't get <no value> from go template
			return ""
		}
		return v["value"]
	}

	// TODO: GetParameterPropertyLower
	funcMap["GetParameterProperty"] = func(s, p string) (any, error) {
		if v, ok := params[s].(paramsMap); ok && v != nil {
			value, ok := v["value"].(paramsMap)
			if !ok {
				return nil, fmt.Errorf("parameter %q value is %T, not paramsMap", s, v["value"])
			}
			param := value[p]
			if param == nil {
				// return empty string so we don't get <no value> from go template
				return "", nil
			}
			return param, nil
		}
		return "", nil
	}

	funcMap["GetVariable"] = func(s string) any {
		if variables[s] == nil {
			// return empty string so we don't get <no value> from go template
			return ""
		}
		return variables[s]
	}
	funcMap["ShellQuote"] = shellQuote
	funcMap["IsScriptlessProvisioning"] = func() bool {
		return supportsScriptlessProvisioning(config)
	}

	funcMap["GetVariableProperty"] = func(v, p string) any {
		if v, ok := variables[v].(paramsMap); ok && v != nil {
			if v[p] == nil {
				// return empty string so we don't get <no value> from go template
				return ""
			}
			return v[p]
		}
		return ""
	}

	return funcMap
}

/* normalizeResourceGroupNameForLabel normalizes resource group name to be used as a label,
similar to what the ARM template used to do.

When ARM template was used, the following is used:

variables('labelResourceGroup')

which is defined as:

[if(or(or(endsWith(variables('truncatedResourceGroup'), '-'),
endsWith(variables('truncatedResourceGroup'), '_')),
endsWith(variables('truncatedResourceGroup'), '.')),
concat(take(variables('truncatedResourceGroup'), 62), 'z'), variables('truncatedResourceGroup'))]

the "truncatedResourceGroup" is defined as:

[take(replace(replace(resourceGroup().name, '(', '-'), ')', '-'), 63)]*/

// ValidateAndSetLinuxNodeBootstrappingConfiguration is exported only for temporary usage in e2e testing of new config.
func ValidateAndSetLinuxNodeBootstrappingConfiguration(config *datamodel.NodeBootstrappingConfiguration) {
	_ = ValidateAndSetLinuxNodeBootstrappingConfigurationWithError(config)
}

// ValidateAndSetLinuxNodeBootstrappingConfigurationWithError validates and updates Linux node bootstrapping configuration.
func ValidateAndSetLinuxNodeBootstrappingConfigurationWithError(config *datamodel.NodeBootstrappingConfiguration) error {
	if err := validateAndSetCustomDataOnlyProvisioning(config); err != nil {
		return err
	}

	if config.EnableScriptlessAKSNodeConfig {
		if err := validateScriptlessAKSNodeConfig(config); err != nil {
			return err
		}
		return nil
	}

	if err := validateCustomLinuxOSConfig(config.AgentPoolProfile.GetCustomLinuxOSConfig()); err != nil {
		return err
	}

	if config.KubeletConfig == nil {
		return nil
	}
	kubeletFlags := config.KubeletConfig

	// If using kubelet config file, disable DynamicKubeletConfig feature gate and remove dynamic-config-dir
	// we should only allow users to configure from API (20201101 and later)
	delete(kubeletFlags, "--dynamic-config-dir")
	delete(kubeletFlags, "--non-masquerade-cidr")

	// Docker and dockershim were removed in Kubernetes 1.24
	// These flags are no longer supported and should be removed for all configurations
	dockerShimFlags := []string{
		"--cni-bin-dir",
		"--cni-cache-dir",
		"--cni-conf-dir",
		"--docker-endpoint",
		"--image-pull-progress-deadline",
		"--network-plugin",
		"--network-plugin-mtu",
	}
	for _, flag := range dockerShimFlags {
		delete(kubeletFlags, flag)
	}

	if IsKubeletServingCertificateRotationEnabled(config) {
		// ensure the required feature gate is set
		kubeletFlags["--feature-gates"] = addFeatureGateString(kubeletFlags["--feature-gates"], "RotateKubeletServerCertificate", true)
	}

	// The gate makes kubelet pass the RuntimeClass handler to PullImage, so kata-v2 images unpack straight into erofs.
	if config.AgentPoolProfile != nil && config.AgentPoolProfile.Distro.IsKataDistro() &&
		IsKubernetesVersionGe(config.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion, "1.29.0") {
		// Default only, so the RP can still turn it off.
		if _, set := strKeyValToMapBool(kubeletFlags["--feature-gates"])["RuntimeClassInImageCriApi"]; !set {
			kubeletFlags["--feature-gates"] = addFeatureGateString(kubeletFlags["--feature-gates"], "RuntimeClassInImageCriApi", true)
		}
	}

	if IsKubernetesVersionGe(config.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion, "1.24.0") {
		kubeletFlags["--feature-gates"] = removeFeatureGateString(kubeletFlags["--feature-gates"], "DynamicKubeletConfig")
	} else if IsKubernetesVersionGe(config.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion, "1.11.0") {
		kubeletFlags["--feature-gates"] = addFeatureGateString(kubeletFlags["--feature-gates"], "DynamicKubeletConfig", false)
	}

	// Node Hardening: AgentBaker, not the RP, owns the cgroup slice
	// names that --kube-reserved-cgroup/--system-reserved-cgroup resolve to, since
	// AgentBaker is what actually creates (or doesn't create) the systemd slice unit
	// on the node (see cse_helpers.sh::ensureKubeletCgroupHierarchy). The RP only
	// signals intent via --enforce-node-allocatable=pods,kube-reserved,system-reserved;
	// any value it may still send for the two cgroup flags themselves is ignored and
	// overwritten here so there is a single source of truth for the slice names.
	setNodeHardeningCgroupFlags(kubeletFlags)

	/* ContainerInsights depends on GPU accelerator Usage metrics from Kubelet cAdvisor endpoint but
	deprecation of this feature moved to beta which breaks the ContainerInsights customers with K8s
		version 1.20 or higher */
	/* Until Container Insights move to new API adding this feature gate to get the GPU metrics
	continue to work */
	/* Reference -
	https://github.com/kubernetes/enhancements/tree/master/keps/sig-node/1867-disable-accelerator-usage-metrics */
	if IsKubernetesVersionGe(config.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion, "1.20.0") &&
		!IsKubernetesVersionGe(config.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion, "1.25.0") {
		kubeletFlags["--feature-gates"] = addFeatureGateString(kubeletFlags["--feature-gates"], "DisableAcceleratorUsageMetrics", false)
	}

	// streamingConnectionIdleTimeout was removed from KubeletConfiguration in k8s 1.34+.
	// It must not appear on the command line or in the config file for those versions.
	if IsKubernetesVersionGe(config.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion, "1.34.0") {
		delete(kubeletFlags, "--streaming-connection-idle-timeout")
	}
	return nil
}

func validateAndSetCustomDataOnlyProvisioning(config *datamodel.NodeBootstrappingConfiguration) error {
	if config.IsCustomDataOnlyProvisioningEnabled() && (config.IsFlatcar() || config.IsACL() || config.IsAzureLinux()) {
		config.CustomDataOnlyProvisioning = false
	}
	if config.IsCustomDataOnlyProvisioningEnabled() &&
		!config.AgentPoolProfile.Distro.Is2404VHDDistro() &&
		!config.AgentPoolProfile.Distro.Is2604VHDDistro() {
		return fmt.Errorf("CustomData-only provisioning requires an Ubuntu 24.04 or 26.04 image with patched cloud-init")
	}
	return nil
}

func validateCustomLinuxOSConfig(config *datamodel.CustomLinuxOSConfig) error {
	if config == nil {
		return nil
	}

	if err := validateTransparentHugePageConfigValue(
		"transparentHugePageEnabled",
		config.TransparentHugePageEnabled,
		[]string{"always", "madvise", "never"},
	); err != nil {
		return err
	}

	return validateTransparentHugePageConfigValue(
		"transparentHugePageDefrag",
		config.TransparentHugePageDefrag,
		[]string{"always", "defer", "defer+madvise", "madvise", "never"},
	)
}

func validateTransparentHugePageConfigValue(fieldName, value string, allowedValues []string) error {
	if value == "" {
		return nil
	}

	if slices.Contains(allowedValues, value) {
		return nil
	}

	return fmt.Errorf("customLinuxOSConfig.%s value %q is invalid; allowed values are: %s", fieldName, value, strings.Join(allowedValues, ", "))
}

func validateAndSetWindowsNodeBootstrappingConfiguration(config *datamodel.NodeBootstrappingConfiguration) {
	if IsTLSBootstrappingEnabledWithHardCodedToken(config.KubeletClientTLSBootstrapToken) {
		// backfill proper flags for Windows agent node TLS bootstrapping
		if config.KubeletConfig == nil {
			config.KubeletConfig = make(map[string]string)
		}
		config.KubeletConfig["--bootstrap-kubeconfig"] = "c:\\k\\bootstrap-config"
		config.KubeletConfig["--cert-dir"] = "c:\\k\\pki"
	}

	if config.KubeletConfig != nil {
		kubeletFlags := config.KubeletConfig
		delete(kubeletFlags, "--dynamic-config-dir")

		if IsKubernetesVersionGe(config.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion, "1.24.0") {
			kubeletFlags["--feature-gates"] = removeFeatureGateString(kubeletFlags["--feature-gates"], "DynamicKubeletConfig")
		} else if IsKubernetesVersionGe(config.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion, "1.11.0") {
			kubeletFlags["--feature-gates"] = addFeatureGateString(kubeletFlags["--feature-gates"], "DynamicKubeletConfig", false)
		}

		if IsKubeletServingCertificateRotationEnabled(config) {
			kubeletFlags["--feature-gates"] = addFeatureGateString(kubeletFlags["--feature-gates"], "RotateKubeletServerCertificate", true)
		}

		// streamingConnectionIdleTimeout was removed from KubeletConfiguration in k8s 1.34+.
		if IsKubernetesVersionGe(config.ContainerService.Properties.OrchestratorProfile.OrchestratorVersion, "1.34.0") {
			delete(kubeletFlags, "--streaming-connection-idle-timeout")
		}
	}
}

// getContainerServiceFuncMap returns all functions used in template generation.
/* These funcs are a thin wrapper for template generation operations,
all business logic is implemented in the underlying func. */
func getContainerServiceFuncMap(config *datamodel.NodeBootstrappingConfiguration) template.FuncMap {
	cs := config.ContainerService
	profile := config.AgentPoolProfile
	return template.FuncMap{
		// This was DisableUnattendedUpgrade when we had UU enabled by default in image.
		// Now we don't, so we have to deliberately enable it.
		// Someone smarter than me can fix the API.
		"EnableUnattendedUpgrade": func() bool {
			return !config.DisableUnattendedUpgrades
		},
		"IsIPMasqAgentEnabled": func() bool {
			return cs.Properties.IsIPMasqAgentEnabled()
		},
		"IsKubernetesVersionGe": func(version string) bool {
			return cs.Properties.OrchestratorProfile.IsKubernetes() && IsKubernetesVersionGe(cs.Properties.OrchestratorProfile.OrchestratorVersion, version)
		},
		"GetAgentKubernetesLabels": func(profile *datamodel.AgentPoolProfile) string {
			return profile.GetKubernetesLabels()
		},
		"GetAgentKubernetesLabelsDeprecated": func(profile *datamodel.AgentPoolProfile) string {
			return profile.GetKubernetesLabels()
		},
		"GetGPUInstanceProfile": func() string {
			return config.GPUInstanceProfile
		},
		"GetMIGProfileLayout": func() string {
			return strings.Join(config.MIGProfileLayout, ",")
		},
		"IsMIGEnabledNode": func() bool {
			return datamodel.IsMIGNode(config.GPUInstanceProfile, config.MIGProfileLayout)
		},
		"GetMigStrategy": func() string {
			return config.MigStrategy
		},
		"GetKubeletConfigFileContent": func() string {
			return GetKubeletConfigFileContent(config.KubeletConfig, profile.CustomKubeletConfig)
		},
		"GetKubeletConfigFileContentBase64": func() string {
			return base64.StdEncoding.EncodeToString([]byte(GetKubeletConfigFileContent(config.KubeletConfig, profile.CustomKubeletConfig)))
		},
		"IsKubeletConfigFileEnabled": func() bool {
			return IsKubeletConfigFileEnabled(cs, profile, config.EnableKubeletConfigFile)
		},
		"EnableSecureTLSBootstrapping": func() bool {
			return config.SecureTLSBootstrappingConfig.GetEnabled()
		},
		"GetSecureTLSBootstrappingAADResource": func() string {
			return config.SecureTLSBootstrappingConfig.GetAADResource()
		},
		"GetSecureTLSBootstrappingUserAssignedIdentityID": func() string {
			return config.SecureTLSBootstrappingConfig.GetUserAssignedIdentityID()
		},
		"GetCustomSecureTLSBootstrappingClientDownloadURL": func() string {
			return config.SecureTLSBootstrappingConfig.GetCustomClientDownloadURL()
		},
		"GetSecureTLSBootstrappingValidateKubeconfigTimeout": func() string {
			return config.SecureTLSBootstrappingConfig.GetValidateKubeconfigTimeout()
		},
		"GetSecureTLSBootstrappingGetAccessTokenTimeout": func() string {
			return config.SecureTLSBootstrappingConfig.GetGetAccessTokenTimeout()
		},
		"GetSecureTLSBootstrappingGetInstanceDataTimeout": func() string {
			return config.SecureTLSBootstrappingConfig.GetGetInstanceDataTimeout()
		},
		"GetSecureTLSBootstrappingGetNonceTimeout": func() string {
			return config.SecureTLSBootstrappingConfig.GetGetNonceTimeout()
		},
		"GetSecureTLSBootstrappingGetAttestedDataTimeout": func() string {
			return config.SecureTLSBootstrappingConfig.GetGetAttestedDataTimeout()
		},
		"GetSecureTLSBootstrappingGetCredentialTimeout": func() string {
			return config.SecureTLSBootstrappingConfig.GetGetCredentialTimeout()
		},
		"GetTLSBootstrapTokenForKubeConfig": func() string {
			if config.PreProvisionOnly {
				return ""
			}
			return GetTLSBootstrapTokenForKubeConfig(config.KubeletClientTLSBootstrapToken)
		},
		"RemoveBootstrapKubeconfig": func() bool {
			return config.RemoveBootstrapKubeconfig
		},
		"EnableKubeletServingCertificateRotation": func() bool {
			return IsKubeletServingCertificateRotationEnabled(config)
		},
		"GetKubeletConfigKeyVals": func() string {
			return GetOrderedKubeletConfigFlagString(config)
		},
		"GetKubeletConfigKeyValsPsh": func() string {
			return config.GetOrderedKubeletConfigStringForPowershell(profile.CustomKubeletConfig)
		},
		"GetKubeproxyConfigKeyValsPsh": func() string {
			return config.GetOrderedKubeproxyConfigStringForPowershell()
		},
		"IsCgroupV2": func() bool {
			return profile.Is2204VHDDistro() || profile.Is2404VHDDistro() || profile.Is2604VHDDistro() ||
				config.IsAzureLinux() || config.IsFlatcar() || config.IsACL()
		},
		"IsCustomDataOnlyProvisioningEnabled": func() bool {
			return config.IsCustomDataOnlyProvisioningEnabled()
		},
		"GetKubeProxyFeatureGatesPsh": func() string {
			return cs.Properties.GetKubeProxyFeatureGatesWindowsArguments()
		},
		"ShouldConfigCustomSysctl": func() bool {
			return profile.CustomLinuxOSConfig != nil && profile.CustomLinuxOSConfig.Sysctls != nil
		},
		"GetCustomSysctlConfigByName": func(fn string) any {
			if profile.CustomLinuxOSConfig != nil && profile.CustomLinuxOSConfig.Sysctls != nil {
				v := reflect.ValueOf(*profile.CustomLinuxOSConfig.Sysctls)
				return v.FieldByName(fn).Interface()
			}
			return nil
		},
		"ShouldConfigTransparentHugePage": func() bool {
			return profile.CustomLinuxOSConfig != nil && (profile.CustomLinuxOSConfig.TransparentHugePageEnabled != "" ||
				profile.CustomLinuxOSConfig.TransparentHugePageDefrag != "")
		},
		"GetTransparentHugePageEnabled": func() string {
			if profile.CustomLinuxOSConfig == nil {
				return ""
			}
			return profile.CustomLinuxOSConfig.TransparentHugePageEnabled
		},
		"GetTransparentHugePageDefrag": func() string {
			if profile.CustomLinuxOSConfig == nil {
				return ""
			}
			return profile.CustomLinuxOSConfig.TransparentHugePageDefrag
		},
		"ShouldConfigSwapFile": func() bool {
			// only configure swap file when FailSwapOn is false and SwapFileSizeMB is valid
			return profile.CustomKubeletConfig != nil && profile.CustomKubeletConfig.FailSwapOn != nil && !*profile.CustomKubeletConfig.FailSwapOn &&
				profile.CustomLinuxOSConfig != nil && profile.CustomLinuxOSConfig.SwapFileSizeMB != nil && *profile.CustomLinuxOSConfig.SwapFileSizeMB > 0
		},
		"GetSwapFileSizeMB": func() int32 {
			if profile.CustomLinuxOSConfig != nil && profile.CustomLinuxOSConfig.SwapFileSizeMB != nil {
				return *profile.CustomLinuxOSConfig.SwapFileSizeMB
			}
			return 0
		},
		"ShouldConfigContainerdUlimits": func() bool {
			return profile.GetCustomLinuxOSConfig().GetUlimitConfig() != nil
		},
		"GetContainerdUlimitString": func() string {
			ulimitConfig := profile.GetCustomLinuxOSConfig().GetUlimitConfig()
			if ulimitConfig == nil {
				return ""
			}
			var sb strings.Builder
			sb.WriteString("[Service]\n")
			if ulimitConfig.MaxLockedMemory != "" {
				fmt.Fprintf(&sb, "LimitMEMLOCK=%s\n", ulimitConfig.MaxLockedMemory)
			}
			if ulimitConfig.NoFile != "" {
				// ulimit is removed in containerd 2.0+, which is available only in ubuntu2404/ubuntu2604 distros
				// https://github.com/containerd/containerd/blob/main/docs/containerd-2.0.md#limitnofile-configuration-has-been-removed
				if !profile.Is2404VHDDistro() && !profile.Is2604VHDDistro() {
					fmt.Fprintf(&sb, "LimitNOFILE=%s\n", ulimitConfig.NoFile)
				}
			}
			return sb.String()
		},
		"IsKubernetes": func() bool {
			return cs.Properties.OrchestratorProfile.IsKubernetes()
		},
		"GetKubernetesEndpoint": func() string {
			return GetKubernetesEndpoint(cs)
		},
		"IsAzureCNI": func() bool {
			return cs.Properties.OrchestratorProfile.IsAzureCNI()
		},
		"IsNoneCNI": func() bool {
			return cs.Properties.OrchestratorProfile.IsNoneCNI()
		},
		"IsFlatcar": func() bool {
			return config.IsFlatcar()
		},
		"IsACL": func() bool {
			return config.IsACL()
		},
		"IsMariner": func() bool {
			// TODO(ace): do we care about both? 2nd one should be more general and catch custom VHD for mariner
			return profile.Distro.IsAzureLinuxDistro() || isMariner(config.OSSKU)
		},
		"IsKata": func() bool {
			return profile.Distro.IsKataDistro()
		},
		"IsAzureLinuxV3KataCC": func() bool {
			return profile.Distro == datamodel.AKSAzureLinuxV3Gen2KataCC
		},
		"IsAzlOSGuard": func() bool {
			return profile.Distro.IsAzureLinuxOSGuardDistro() ||
				profile.Distro == datamodel.CustomizedImageLinuxGuard
		},
		"IsCustomImage": func() bool {
			return profile.Distro == datamodel.CustomizedImage ||
				profile.Distro == datamodel.CustomizedImageKata ||
				profile.Distro == datamodel.CustomizedImageLinuxGuard ||
				profile.Distro == datamodel.CustomizedImageTrustedLaunch
		},
		"EnableHostsConfigAgent": func() bool {
			return cs.Properties.OrchestratorProfile.KubernetesConfig != nil &&
				cs.Properties.OrchestratorProfile.KubernetesConfig.PrivateCluster != nil &&
				to.Bool(cs.Properties.OrchestratorProfile.KubernetesConfig.PrivateCluster.EnableHostsConfigAgent)
		},
		"UseManagedIdentity": func() bool {
			return cs.Properties.OrchestratorProfile.KubernetesConfig.UseManagedIdentity
		},
		"GetSshPublicKeysPowerShell": func() string {
			return getSSHPublicKeysPowerShell(cs.Properties.LinuxProfile)
		},
		"GetKubernetesAgentPreprovisionYaml": func(profile *datamodel.AgentPoolProfile) string {
			str := ""
			if profile.PreprovisionExtension != nil {
				str += "\n"
				str += makeAgentExtensionScriptCommands(cs, profile)
			}
			return str
		},
		"GetKubernetesWindowsAgentFunctions": func() string {
			// Collect all the parts into a zip
			neededParts := []string{
				kubernetesWindowsCSEHelperPS1,
				kubernetesWindowsSendLogsPS1,
			}

			// Create a buffer, new zip
			buf := new(bytes.Buffer)
			zw := zip.NewWriter(buf)

			for _, part := range neededParts {
				f, err := zw.Create(part)
				if err != nil {
					panic(err)
				}
				partContents, err := parts.Templates.ReadFile(part)
				if err != nil {
					panic(err)
				}
				_, err = f.Write(partContents)
				if err != nil {
					panic(err)
				}
			}
			err := zw.Close()
			if err != nil {
				panic(err)
			}
			return base64.StdEncoding.EncodeToString(buf.Bytes())
		},
		"IsNSeriesSKU": func() bool {
			return config.EnableNvidia
		},
		"HasCustomSearchDomain": func() bool {
			return cs.Properties.LinuxProfile != nil && cs.Properties.LinuxProfile.HasSearchDomain()
		},
		"GetSearchDomainName": func() string {
			if cs.Properties.LinuxProfile != nil && cs.Properties.LinuxProfile.HasSearchDomain() {
				return cs.Properties.LinuxProfile.CustomSearchDomain.Name
			}
			return ""
		},
		"GetSearchDomainRealmUser": func() string {
			if cs.Properties.LinuxProfile != nil && cs.Properties.LinuxProfile.HasSearchDomain() {
				return cs.Properties.LinuxProfile.CustomSearchDomain.RealmUser
			}
			return ""
		},
		"GetSearchDomainRealmPassword": func() string {
			if cs.Properties.LinuxProfile != nil && cs.Properties.LinuxProfile.HasSearchDomain() {
				return cs.Properties.LinuxProfile.CustomSearchDomain.RealmPassword
			}
			return ""
		},
		"HasCalicoNetworkPolicy": func() bool {
			return cs.Properties.OrchestratorProfile.KubernetesConfig.NetworkPolicy == NetworkPolicyCalico
		},
		"HasAntreaNetworkPolicy": func() bool {
			return cs.Properties.OrchestratorProfile.KubernetesConfig.NetworkPolicy == NetworkPolicyAntrea
		},
		"HasFlannelNetworkPlugin": func() bool {
			return cs.Properties.OrchestratorProfile.KubernetesConfig.NetworkPlugin == NetworkPluginFlannel
		},
		"HasKubeletClientKey": func() bool {
			return cs.Properties.CertificateProfile != nil && cs.Properties.CertificateProfile.ClientPrivateKey != ""
		},
		"GetKubeletClientKey": func() string {
			if cs.Properties.CertificateProfile != nil && cs.Properties.CertificateProfile.ClientPrivateKey != "" {
				encoded := base64.StdEncoding.EncodeToString([]byte(cs.Properties.CertificateProfile.ClientPrivateKey))
				return encoded
			}
			return ""
		},
		"GetKubeletClientCert": func() string {
			if cs.Properties.CertificateProfile != nil && cs.Properties.CertificateProfile.ClientCertificate != "" {
				encoded := base64.StdEncoding.EncodeToString([]byte(cs.Properties.CertificateProfile.ClientCertificate))
				return encoded
			}
			return ""
		},
		"HasServicePrincipalSecret": func() bool {
			return cs.Properties.ServicePrincipalProfile != nil && cs.Properties.ServicePrincipalProfile.Secret != ""
		},
		"GetServicePrincipalSecret": func() string {
			if cs.Properties.ServicePrincipalProfile != nil && cs.Properties.ServicePrincipalProfile.Secret != "" {
				encoded := base64.StdEncoding.EncodeToString([]byte(cs.Properties.ServicePrincipalProfile.Secret))
				return encoded
			}
			return ""
		},
		"WindowsSSHEnabled": func() bool {
			return cs.Properties.WindowsProfile.GetSSHEnabled()
		},
		"IsIPv6DualStackFeatureEnabled": func() bool {
			return cs.Properties.FeatureFlags.IsFeatureEnabled("EnableIPv6DualStack")
		},
		"IsAzureCNIOverlayFeatureEnabled": func() bool {
			return cs.Properties.OrchestratorProfile.KubernetesConfig.IsUsingNetworkPluginMode("overlay")
		},
		"CiliumDataplaneEnabled": func() bool {
			return cs.Properties.OrchestratorProfile.KubernetesConfig.EbpfDataplane == datamodel.EbpfDataplane_cilium
		},
		"GetBase64EncodedEnvironmentJSON": func() string {
			customEnvironmentJSON, _ := cs.Properties.GetCustomEnvironmentJSON(false)
			return base64.StdEncoding.EncodeToString([]byte(customEnvironmentJSON))
		},
		"GetIdentitySystem": func() string {
			return datamodel.AzureADIdentitySystem
		},
		"GetPodInfraContainerSpec": func() string {
			if config.K8sComponents == nil {
				return ""
			}
			return config.K8sComponents.PodInfraContainerImageURL
		},
		"IsKubenet": func() bool {
			return cs.Properties.OrchestratorProfile.KubernetesConfig.NetworkPlugin == NetworkPluginKubenet
		},
		"UseRuncShimV2": func() bool {
			return config.EnableRuncShimV2
		},
		"HasDataDir": func() bool {
			return HasDataDir(config)
		},
		"GetDataDir": func() string {
			return GetDataDir(config)
		},
		"HasKubeletDiskType": func() bool {
			return profile != nil && profile.KubeletDiskType != "" && profile.KubeletDiskType != datamodel.OSDisk
		},
		"GetKubeletDiskType": func() string {
			if profile != nil && profile.KubeletDiskType != "" && profile.KubeletDiskType != datamodel.OSDisk {
				return string(profile.KubeletDiskType)
			}
			return ""
		},
		"GetBase64CertificateAuthorityData": func() string {
			if cs != nil && cs.Properties != nil && cs.Properties.CertificateProfile != nil && cs.Properties.CertificateProfile.CaCertificate != "" {
				data := cs.Properties.CertificateProfile.CaCertificate
				return base64.StdEncoding.EncodeToString([]byte(data))
			}
			return ""
		},
		"GetKubenetTemplate": func() string {
			return base64.StdEncoding.EncodeToString([]byte(kubenetCniTemplate))
		},
		"GetContainerdConfigContent": func() string {
			output, err := containerdConfigFromTemplate(config, profile, func(profile *datamodel.AgentPoolProfile) ContainerdConfigTemplate {
				if profile.IsContainerdV2Distro() {
					return containerdV2ConfigTemplate
				}
				return containerdV1ConfigTemplate
			}(profile))
			if err != nil {
				panic(err)
			}
			return output
		},
		"GetContainerdConfigNoGPUContent": func() string {
			output, err := containerdConfigFromTemplate(config, profile, func(profile *datamodel.AgentPoolProfile) ContainerdConfigTemplate {
				if profile.IsContainerdV2Distro() {
					return containerdV2NoGPUConfigTemplate
				}
				return containerdV1NoGPUConfigTemplate
			}(profile))
			if err != nil {
				panic(err)
			}
			return output
		},
		"HasDCSeriesSKU": func() bool {
			return cs.Properties.HasDCSeriesSKU()
		},
		"GetHyperkubeImageReference": func() string {
			if config.K8sComponents == nil {
				return ""
			}
			return config.K8sComponents.HyperkubeImageURL
		},
		"GetLinuxPrivatePackageURL": func() string {
			if config.K8sComponents == nil {
				return ""
			}
			return config.K8sComponents.LinuxPrivatePackageURL
		},
		"GetTargetEnvironment": func() string {
			if cs.IsAKSCustomCloud() {
				return cs.Properties.CustomCloudEnv.Name
			}
			return GetCloudTargetEnv(cs.Location)
		},
		"GetArmResourceEndpoint": func() string {
			// Custom clouds (Azure Stack): RP populates CustomCloudEnv.ResourceManagerEndpoint.
			if cs.Properties != nil && cs.Properties.CustomCloudEnv != nil {
				return cs.Properties.CustomCloudEnv.ResourceManagerEndpoint
			}
			// Public sovereign clouds (FF/MC) — endpoints are public knowledge so
			// it's safe to map by cloud name. Default to public cloud otherwise.
			switch GetCloudTargetEnv(cs.Location) {
			case datamodel.AzureUSGovernmentCloud:
				return "https://management.usgovcloudapi.net/"
			case datamodel.AzureChinaCloud:
				return "https://management.chinacloudapi.cn/"
			}
			return "https://management.azure.com/"
		},
		"IsAKSCustomCloud": func() bool {
			return cs.IsAKSCustomCloud()
		},
		"GetInitAKSCloudFilepath": func() string {
			return initAKSCloudFilepath
		},
		"AKSCustomCloudRepoDepotEndpoint": func() string {
			if cs.IsAKSCustomCloud() {
				return cs.Properties.CustomCloudEnv.RepoDepotEndpoint
			}
			return ""
		},
		"AKSCustomCloudManagementPortalURL": func() string {
			return cs.Properties.CustomCloudEnv.ManagementPortalURL
		},
		"AKSCustomCloudPublishSettingsURL": func() string {
			return cs.Properties.CustomCloudEnv.PublishSettingsURL
		},
		"AKSCustomCloudServiceManagementEndpoint": func() string {
			return cs.Properties.CustomCloudEnv.ServiceManagementEndpoint
		},
		"AKSCustomCloudResourceManagerEndpoint": func() string {
			return cs.Properties.CustomCloudEnv.ResourceManagerEndpoint
		},
		"AKSCustomCloudActiveDirectoryEndpoint": func() string {
			return cs.Properties.CustomCloudEnv.ActiveDirectoryEndpoint
		},
		"AKSCustomCloudGalleryEndpoint": func() string {
			return cs.Properties.CustomCloudEnv.GalleryEndpoint
		},
		"AKSCustomCloudKeyVaultEndpoint": func() string {
			return cs.Properties.CustomCloudEnv.KeyVaultEndpoint
		},
		"AKSCustomCloudGraphEndpoint": func() string {
			return cs.Properties.CustomCloudEnv.GraphEndpoint
		},
		"AKSCustomCloudServiceBusEndpoint": func() string {
			return cs.Properties.CustomCloudEnv.ServiceBusEndpoint
		},
		"AKSCustomCloudBatchManagementEndpoint": func() string {
			return cs.Properties.CustomCloudEnv.BatchManagementEndpoint
		},
		"AKSCustomCloudStorageEndpointSuffix": func() string {
			return cs.Properties.CustomCloudEnv.StorageEndpointSuffix
		},
		"AKSCustomCloudSqlDatabaseDNSSuffix": func() string {
			return cs.Properties.CustomCloudEnv.SQLDatabaseDNSSuffix
		},
		"AKSCustomCloudTrafficManagerDNSSuffix": func() string {
			return cs.Properties.CustomCloudEnv.TrafficManagerDNSSuffix
		},
		"AKSCustomCloudKeyVaultDNSSuffix": func() string {
			return cs.Properties.CustomCloudEnv.KeyVaultDNSSuffix
		},
		"AKSCustomCloudServiceBusEndpointSuffix": func() string {
			return cs.Properties.CustomCloudEnv.ServiceBusEndpointSuffix
		},
		"AKSCustomCloudServiceManagementVMDNSSuffix": func() string {
			return cs.Properties.CustomCloudEnv.ServiceManagementVMDNSSuffix
		},
		"AKSCustomCloudResourceManagerVMDNSSuffix": func() string {
			return cs.Properties.CustomCloudEnv.ResourceManagerVMDNSSuffix
		},
		"AKSCustomCloudContainerRegistryDNSSuffix": func() string {
			return cs.Properties.CustomCloudEnv.ContainerRegistryDNSSuffix
		},
		"AKSCustomCloudCosmosDBDNSSuffix": func() string {
			return cs.Properties.CustomCloudEnv.CosmosDBDNSSuffix
		},
		"AKSCustomCloudTokenAudience": func() string {
			return cs.Properties.CustomCloudEnv.TokenAudience
		},
		"AKSCustomCloudResourceIdentifiersGraph": func() string {
			return cs.Properties.CustomCloudEnv.ResourceIdentifiers.Graph
		},
		"AKSCustomCloudResourceIdentifiersKeyVault": func() string {
			return cs.Properties.CustomCloudEnv.ResourceIdentifiers.KeyVault
		},
		"AKSCustomCloudResourceIdentifiersDatalake": func() string {
			return cs.Properties.CustomCloudEnv.ResourceIdentifiers.Datalake
		},
		"AKSCustomCloudResourceIdentifiersBatch": func() string {
			return cs.Properties.CustomCloudEnv.ResourceIdentifiers.Batch
		},
		"AKSCustomCloudResourceIdentifiersOperationalInsights": func() string {
			return cs.Properties.CustomCloudEnv.ResourceIdentifiers.OperationalInsights
		},
		"AKSCustomCloudResourceIdentifiersStorage": func() string {
			return cs.Properties.CustomCloudEnv.ResourceIdentifiers.Storage
		},
		"GetCSEHelpersScriptFilepath": func() string {
			return cseHelpersScriptFilepath
		},
		"GetCSEHelpersScriptDistroFilepath": func() string {
			return cseHelpersScriptDistroFilepath
		},
		"GetCSEInstallScriptFilepath": func() string {
			return cseInstallScriptFilepath
		},
		"GetCSEInstallScriptDistroFilepath": func() string {
			return cseInstallScriptDistroFilepath
		},
		"GetCSEConfigScriptFilepath": func() string {
			return cseConfigScriptFilepath
		},
		"GetCSEConfigGPUScriptFilepath": func() string {
			return cseConfigGPUScriptFilepath
		},
		"GetCSEConfigLocalDNSScriptFilepath": func() string {
			return cseConfigLocalDNSScriptFilepath
		},
		"GetCSEConfigKubeletScriptFilepath": func() string {
			return cseConfigKubeletScriptFilepath
		},
		"GetCSEConfigNetworkScriptFilepath": func() string {
			return cseConfigNetworkScriptFilepath
		},
		"GetCSEConfigChronyScriptFilepath": func() string {
			return cseConfigChronyScriptFilepath
		},
		"GetCustomSearchDomainsCSEScriptFilepath": func() string {
			return customSearchDomainsCSEScriptFilepath
		},
		"GetDHCPv6ServiceCSEScriptFilepath": func() string {
			return dhcpV6ServiceCSEScriptFilepath
		},
		"GetDHCPv6ConfigCSEScriptFilepath": func() string {
			return dhcpV6ConfigCSEScriptFilepath
		},
		"HasPrivateAzureRegistryServer": func() bool {
			return cs.Properties.OrchestratorProfile.KubernetesConfig.PrivateAzureRegistryServer != ""
		},
		"GetPrivateAzureRegistryServer": func() string {
			return cs.Properties.OrchestratorProfile.KubernetesConfig.PrivateAzureRegistryServer
		},
		"OpenBraces": func() string {
			return "{{"
		},
		"CloseBraces": func() string {
			return "}}"
		},
		"BoolPtrToInt": func(p *bool) int {
			if p == nil {
				return 0
			}
			if v := *p; v {
				return 1
			}
			return 0
		},
		"UserAssignedIDEnabled": func() bool {
			// TODO(qinhao): we need to move this to NodeBootstrappingConfiguration as cs.Properties
			//               is to be moved away from NodeBootstrappingConfiguration
			return cs.Properties.OrchestratorProfile.KubernetesConfig.UserAssignedIDEnabled()
		},
		// HTTP proxy related funcs
		"ShouldConfigureHTTPProxy": func() bool {
			return config.HTTPProxyConfig != nil && (config.HTTPProxyConfig.HTTPProxy != nil || config.HTTPProxyConfig.HTTPSProxy != nil)
		},
		"HasHTTPProxy": func() bool {
			return config.HTTPProxyConfig != nil && config.HTTPProxyConfig.HTTPProxy != nil
		},
		"HasHTTPSProxy": func() bool {
			return config.HTTPProxyConfig != nil && config.HTTPProxyConfig.HTTPSProxy != nil
		},
		"HasNoProxy": func() bool {
			return config.HTTPProxyConfig != nil && config.HTTPProxyConfig.NoProxy != nil
		},
		"GetHTTPProxy": func() string {
			if config.HTTPProxyConfig != nil && config.HTTPProxyConfig.HTTPProxy != nil {
				return *config.HTTPProxyConfig.HTTPProxy
			}
			return ""
		},
		"GetHTTPSProxy": func() string {
			if config.HTTPProxyConfig != nil && config.HTTPProxyConfig.HTTPSProxy != nil {
				return *config.HTTPProxyConfig.HTTPSProxy
			}
			return ""
		},
		"GetNoProxy": func() string {
			if config.HTTPProxyConfig != nil && config.HTTPProxyConfig.NoProxy != nil {
				return strings.Join(*config.HTTPProxyConfig.NoProxy, ",")
			}
			return ""
		},
		"ShouldConfigureHTTPProxyCA": func() bool {
			return config.HTTPProxyConfig != nil && config.HTTPProxyConfig.TrustedCA != nil
		},
		"GetHTTPProxyCA": func() string {
			if config.HTTPProxyConfig != nil && config.HTTPProxyConfig.TrustedCA != nil {
				// remove newline so it does not interfere with cse script formatting
				return removeNewlines(*config.HTTPProxyConfig.TrustedCA)
			}
			return ""
		},
		"FIPSEnabled": func() bool {
			return config.FIPSEnabled
		},
		"GetMessageOfTheDay": func() string {
			return profile.MessageOfTheDay
		},
		"GetProxyVariables": func() string {
			return getProxyVariables(config)
		},
		"GetOutboundCommand": func() string {
			return getOutBoundCmd(config, config.CloudSpecConfig)
		},
		"BlockOutboundNetwork": func() bool {
			if config.OutboundType == datamodel.OutboundTypeBlock || config.OutboundType == datamodel.OutboundTypeNone {
				return true
			}
			return false
		},
		"GPUNeedsFabricManager": func() bool {
			return GPUNeedsFabricManager(profile.VMSize)
		},
		"GPUDriverVersion": func() string {
			return GetGPUDriverVersion(profile.VMSize)
		},
		"GPUImageSHA": func() string {
			return GetAKSGPUImageSHA(profile.VMSize)
		},
		"GPUDriverType": func() string {
			return GetGPUDriverType(profile.VMSize)
		},
		"GetHnsRemediatorIntervalInMinutes": func() uint32 {
			// Only need to enable HNSRemediator for Windows 2019
			if cs.Properties.WindowsProfile != nil && profile.Distro == datamodel.AKSWindows2019Containerd {
				return cs.Properties.WindowsProfile.GetHnsRemediatorIntervalInMinutes()
			}
			return 0
		},
		"ShouldConfigureCustomCATrust": func() bool {
			return areCustomCATrustCertsPopulated(*config)
		},
		"GetCustomCATrustConfigCerts": func() []string {
			if areCustomCATrustCertsPopulated(*config) {
				var customCATrustCerts []string
				for _, cert := range config.CustomCATrustConfig.CustomCATrustCerts {
					// remove newline so it does not interfere with cse script formatting
					caCert := removeNewlines(cert)
					customCATrustCerts = append(customCATrustCerts, caCert)
				}
				return customCATrustCerts
			}
			return []string{}
		},
		"GetLogGeneratorIntervalInMinutes": func() uint32 {
			if cs.Properties.WindowsProfile != nil {
				return cs.Properties.WindowsProfile.GetLogGeneratorIntervalInMinutes()
			}
			return 0
		},
		"ShouldDisableSSH": func() bool {
			return config.SSHStatus == datamodel.SSHOff
		},
		"ShouldTurnOffPubkeyAuthSSH": func() bool {
			return config.SSHStatus == datamodel.EntraIDSSH
		},
		"GetSysctlContent": func() (string, error) {
			templateFuncMap := make(template.FuncMap)
			templateFuncMap["getPortRangeEndValue"] = getPortRangeEndValue
			sysctlTemplate, err := template.New("sysctl").Funcs(templateFuncMap).Parse(sysctlTemplateString)
			if err != nil {
				return "", fmt.Errorf("failed to parse sysctl template: %w", err)
			}

			var b bytes.Buffer
			if err = sysctlTemplate.Execute(&b, profile); err != nil {
				return "", fmt.Errorf("failed to execute sysctl template: %w", err)
			}
			return base64.StdEncoding.EncodeToString(b.Bytes()), nil
		},
		"ShouldEnableCustomData": func() bool {
			return !config.DisableCustomData && !config.IsFlatcar() && !config.IsACL()
		},
		"GetPrivateEgressProxyAddress": func() string {
			return config.ContainerService.Properties.SecurityProfile.GetProxyAddress()
		},
		"GetBootstrapProfileContainerRegistryServer": func() string {
			return config.ContainerService.Properties.SecurityProfile.GetPrivateEgressContainerRegistryServer()
		},
		// Used for internal e2e test only, won't be set by RP or used in production.
		"GetNetworkIsolatedClusterTestMode": func() bool {
			return config.ContainerService.Properties.SecurityProfile.GetPrivateEgressTestMode()
		},
		"GetMCRRepositoryBase": func() string {
			if config.CloudSpecConfig.KubernetesSpecConfig.MCRKubernetesImageBase == "" {
				return "mcr.microsoft.com"
			}
			return config.CloudSpecConfig.KubernetesSpecConfig.MCRKubernetesImageBase
		},
		"IsArtifactStreamingEnabled": func() bool {
			return config.EnableArtifactStreaming
		},
		"IsManagedGPUExperienceAFECEnabled": func() bool {
			return config.ManagedGPUExperienceAFECEnabled
		},
		"IsEnableManagedGPU": func() bool {
			return config.EnableManagedGPU
		},
		"IsEnableManagedGPUDRA": func() bool {
			return config.EnableManagedGPUDRA
		},
		"EnableIMDSRestriction": func() bool {
			return config.EnableIMDSRestriction
		},
		"InsertIMDSRestrictionRuleToMangleTable": func() bool {
			return config.InsertIMDSRestrictionRuleToMangleTable
		},
		"EnableKMPP": func() bool {
			return config.EnableKMPP
		},
		"ShouldEnableLocalDNS": func() bool {
			return profile.ShouldEnableLocalDNS()
		},
		"ShouldEnableHostsPlugin": func() bool {
			return profile.ShouldEnableHostsPlugin()
		},
		"ShouldEnableLocalDNSLivePatching": func() bool {
			return profile.ShouldEnableLocalDNSLivePatching()
		},
		"GetGeneratedLocalDNSCoreFile": func() (string, error) {
			// Legacy variable: kept for backward compat with old VHDs that only know
			// LOCALDNS_GENERATED_COREFILE. Must use includeHostsPlugin=false because
			// old VHDs don't provision /etc/localdns/hosts.
			output, err := GenerateLocalDNSCoreFile(config, profile, false)
			if err != nil {
				return "", fmt.Errorf("failed to generate localdns corefile: %w", err)
			}
			return base64.StdEncoding.EncodeToString([]byte(output)), nil
		},
		"GetGeneratedLocalDNSCoreFileBase": func() (string, error) {
			output, err := GenerateLocalDNSCoreFile(config, profile, false)
			if err != nil {
				return "", fmt.Errorf("failed generate base corefile for localdns using template: %w", err)
			}
			return base64.StdEncoding.EncodeToString([]byte(output)), nil
		},
		"GetGeneratedLocalDNSCoreFileWithHosts": func() (string, error) {
			output, err := GenerateLocalDNSCoreFile(config, profile, true)
			if err != nil {
				return "", fmt.Errorf("failed generate corefile with hosts plugin for localdns using template: %w", err)
			}
			return base64.StdEncoding.EncodeToString([]byte(output)), nil
		},
		"GetLocalDNSCPULimitInPercentage": func() string {
			return profile.GetLocalDNSCPULimitInPercentage()
		},
		"GetLocalDNSMemoryLimitInMB": func() string {
			return profile.GetLocalDNSMemoryLimitInMB()
		},
		"GetLocalDNSCriticalFQDNs": func() string {
			if profile.LocalDNSProfile == nil {
				return ""
			}
			criticalFQDNs := make([]string, 0, len(profile.LocalDNSProfile.CriticalFQDNs))
			for _, fqdn := range profile.LocalDNSProfile.CriticalFQDNs {
				trimmedFQDN := strings.TrimSpace(fqdn)
				if trimmedFQDN == "" {
					continue
				}
				criticalFQDNs = append(criticalFQDNs, trimmedFQDN)
			}
			return strings.Join(criticalFQDNs, ",")
		},
		"GetLocalDNSHostsPluginRefreshIntervalInSeconds": func() string {
			if profile.LocalDNSProfile == nil || profile.LocalDNSProfile.HostsPluginRefreshIntervalInSeconds == nil {
				return ""
			}
			refreshIntervalInSeconds := *profile.LocalDNSProfile.HostsPluginRefreshIntervalInSeconds
			if refreshIntervalInSeconds <= 0 {
				return ""
			}
			return strconv.FormatInt(int64(refreshIntervalInSeconds), 10)
		},
		"GetPreProvisionOnly": func() bool { return config.PreProvisionOnly },
		"GetCSETimeout":       func() string { return datamodel.GetCSETimeout(config.CSETimeout) },
		"GetSkipWaAgentHold":  func() bool { return supportsScriptlessProvisioning(config) },
		"BlockIptables": func() bool {
			return cs.Properties.OrchestratorProfile.KubernetesConfig.BlockIptables
		},
		"EnableScriptlessCSECmd":       func() bool { return config.EnableScriptlessCSECmd },
		"VHDHasInitAKSCloudScript":     func() bool { return config.VHDHasInitAKSCloudScript },
		"GetStandardSecondaryNICCount": func() int { return config.StandardSecondaryNICCount },
	}
}

func GetDataDir(config *datamodel.NodeBootstrappingConfiguration) string {
	cs := config.ContainerService
	profile := config.AgentPoolProfile
	if profile != nil && profile.KubernetesConfig != nil &&
		profile.KubernetesConfig.ContainerRuntimeConfig != nil &&
		profile.KubernetesConfig.ContainerRuntimeConfig[datamodel.ContainerDataDirKey] != "" {
		return profile.KubernetesConfig.ContainerRuntimeConfig[datamodel.ContainerDataDirKey]
	}
	if profile.KubeletDiskType == datamodel.TempDisk {
		return datamodel.TempDiskContainerDataDir
	}
	return cs.Properties.OrchestratorProfile.KubernetesConfig.ContainerRuntimeConfig[datamodel.ContainerDataDirKey]
}

func HasDataDir(config *datamodel.NodeBootstrappingConfiguration) bool {
	cs := config.ContainerService
	profile := config.AgentPoolProfile
	if profile != nil && profile.KubernetesConfig != nil && profile.KubernetesConfig.ContainerRuntimeConfig != nil &&
		profile.KubernetesConfig.ContainerRuntimeConfig[datamodel.ContainerDataDirKey] != "" {
		return true
	}
	if profile.KubeletDiskType == datamodel.TempDisk {
		return true
	}
	return cs.Properties.OrchestratorProfile.KubernetesConfig.ContainerRuntimeConfig != nil &&
		cs.Properties.OrchestratorProfile.KubernetesConfig.ContainerRuntimeConfig[datamodel.ContainerDataDirKey] != ""
}

func GetKubernetesEndpoint(cs *datamodel.ContainerService) string {
	if cs.Properties.HostedMasterProfile == nil {
		return ""
	}
	if cs.Properties.HostedMasterProfile.IPAddress != "" {
		return cs.Properties.HostedMasterProfile.IPAddress
	}
	return cs.Properties.HostedMasterProfile.FQDN
}

func getPortRangeEndValue(portRange string) int {
	arr := strings.Split(portRange, " ")
	num, err := strconv.Atoi(arr[1])
	if err != nil {
		return -1
	}
	return num
}

// NV series GPUs target graphics workloads vs NC which targets compute.
// they typically use GRID, not CUDA drivers, and will fail to install CUDA drivers.
// NVv1 seems to run with CUDA, NVv5 requires GRID.
// NVv3 is untested on AKS, NVv4 is AMD so n/a, and NVv2 no longer seems to exist (?).
func GetGPUDriverVersion(size string) string {
	if useGridV20Drivers(size) {
		return datamodel.NvidiaGridV20DriverVersion
	}
	if useGridDrivers(size) {
		return datamodel.NvidiaGridDriverVersion
	}
	if isStandardNCv1(size) {
		return datamodel.Nvidia470CudaDriverVersion
	}
	return datamodel.NvidiaCudaLTSDriverVersion
}

func isStandardNCv1(size string) bool {
	tmp := strings.ToLower(size)
	return strings.HasPrefix(tmp, "standard_nc") && !strings.Contains(tmp, "_v")
}

func useGridDrivers(size string) bool {
	return datamodel.ConvergedGPUDriverSizes[strings.ToLower(size)]
}

// useGridV20Drivers reports whether the SKU needs the GRID v20 (595.x) driver
// image (aks-gpu-grid-v20) rather than the standard GRID image (aks-gpu-grid).
func useGridV20Drivers(size string) bool {
	return datamodel.RTXPro6000GPUDriverSizes[strings.ToLower(size)]
}

func GetAKSGPUImageSHA(size string) string {
	if useGridV20Drivers(size) {
		return datamodel.AKSGPUGridV20VersionSuffix
	}
	if useGridDrivers(size) {
		return datamodel.AKSGPUGridVersionSuffix
	}
	return datamodel.AKSGPUCudaLTSVersionSuffix
}

// GetGPUDriverType maps a GPU VM size to the aks-gpu image variant used to install its driver.
// The value becomes NVIDIA_GPU_DRIVER_TYPE at provision time, which selects the container image
// mcr.microsoft.com/aks/aks-gpu-<type>. Modern CUDA compute SKUs (T4, V100, A100, H100, H200, ...)
// use the R580 LTS image (aks-gpu-cuda-lts): it retains Volta/V100 support that the newer aks-gpu-cuda
// R595 line drops, is supported through Aug 2028, and is the branch the VHD driver prebake is built
// against. Legacy NCv1 (K80) keeps the separate "cuda" path with its pinned R470 driver.
func GetGPUDriverType(size string) string {
	if useGridV20Drivers(size) {
		return "grid-v20"
	}
	if useGridDrivers(size) {
		return "grid"
	}
	if isStandardNCv1(size) {
		return "cuda"
	}
	return "cuda-lts"
}

func GPUNeedsFabricManager(size string) bool {
	return datamodel.FabricManagerGPUSizes[strings.ToLower(size)]
}

func areCustomCATrustCertsPopulated(config datamodel.NodeBootstrappingConfiguration) bool {
	return config.CustomCATrustConfig != nil && len(config.CustomCATrustConfig.CustomCATrustCerts) > 0
}

func isMariner(osSku string) bool {
	return osSku == datamodel.OSSKUCBLMariner || osSku == datamodel.OSSKUMariner || osSku == datamodel.OSSKUAzureLinux
}

const sysctlTemplateString = `# This is a partial workaround to this upstream Kubernetes issue:
# https://github.com/kubernetes/kubernetes/issues/41916#issuecomment-312428731
net.ipv4.tcp_retries2=8
net.core.message_burst=80
net.core.message_cost=40
{{- if .CustomLinuxOSConfig}}
{{- if .CustomLinuxOSConfig.Sysctls}}
{{- if .CustomLinuxOSConfig.Sysctls.NetCoreSomaxconn}}
net.core.somaxconn={{.CustomLinuxOSConfig.Sysctls.NetCoreSomaxconn}}
{{- else}}
net.core.somaxconn=16384
{{- end}}
{{- if .CustomLinuxOSConfig.Sysctls.NetIpv4TcpMaxSynBacklog}}
net.ipv4.tcp_max_syn_backlog={{.CustomLinuxOSConfig.Sysctls.NetIpv4TcpMaxSynBacklog}}
{{- else}}
net.ipv4.tcp_max_syn_backlog=16384
{{- end}}
{{- if .CustomLinuxOSConfig.Sysctls.NetIpv4NeighDefaultGcThresh1}}
net.ipv4.neigh.default.gc_thresh1={{.CustomLinuxOSConfig.Sysctls.NetIpv4NeighDefaultGcThresh1}}
{{- else}}
net.ipv4.neigh.default.gc_thresh1=4096
{{- end}}
{{- if .CustomLinuxOSConfig.Sysctls.NetIpv4NeighDefaultGcThresh2}}
net.ipv4.neigh.default.gc_thresh2={{.CustomLinuxOSConfig.Sysctls.NetIpv4NeighDefaultGcThresh2}}
{{- else}}
net.ipv4.neigh.default.gc_thresh2=8192
{{- end}}
{{- if .CustomLinuxOSConfig.Sysctls.NetIpv4NeighDefaultGcThresh3}}
net.ipv4.neigh.default.gc_thresh3={{.CustomLinuxOSConfig.Sysctls.NetIpv4NeighDefaultGcThresh3}}
{{- else}}
net.ipv4.neigh.default.gc_thresh3=16384
{{- end}}
{{- else}}
net.core.somaxconn=16384
net.ipv4.tcp_max_syn_backlog=16384
net.ipv4.neigh.default.gc_thresh1=4096
net.ipv4.neigh.default.gc_thresh2=8192
net.ipv4.neigh.default.gc_thresh3=16384
{{- end}}
{{- else}}
net.core.somaxconn=16384
net.ipv4.tcp_max_syn_backlog=16384
net.ipv4.neigh.default.gc_thresh1=4096
net.ipv4.neigh.default.gc_thresh2=8192
net.ipv4.neigh.default.gc_thresh3=16384
{{- end}}
{{- if .CustomLinuxOSConfig}}
{{- if .CustomLinuxOSConfig.Sysctls}}
# The following are sysctl configs passed from API
{{- $s:=.CustomLinuxOSConfig.Sysctls}}
{{- if $s.NetCoreNetdevMaxBacklog}}
net.core.netdev_max_backlog={{$s.NetCoreNetdevMaxBacklog}}
{{- end}}
{{- if $s.NetCoreRmemDefault}}
net.core.rmem_default={{$s.NetCoreRmemDefault}}
{{- end}}
{{- if $s.NetCoreRmemMax}}
net.core.rmem_max={{$s.NetCoreRmemMax}}
{{- end}}
{{- if $s.NetCoreWmemDefault}}
net.core.wmem_default={{$s.NetCoreWmemDefault}}
{{- end}}
{{- if $s.NetCoreWmemMax}}
net.core.wmem_max={{$s.NetCoreWmemMax}}
{{- end}}
{{- if $s.NetCoreOptmemMax}}
net.core.optmem_max={{$s.NetCoreOptmemMax}}
{{- end}}
{{- if $s.NetIpv4TcpMaxTwBuckets}}
net.ipv4.tcp_max_tw_buckets={{$s.NetIpv4TcpMaxTwBuckets}}
{{- end}}
{{- if $s.NetIpv4TcpFinTimeout}}
net.ipv4.tcp_fin_timeout={{$s.NetIpv4TcpFinTimeout}}
{{- end}}
{{- if $s.NetIpv4TcpKeepaliveTime}}
net.ipv4.tcp_keepalive_time={{$s.NetIpv4TcpKeepaliveTime}}
{{- end}}
{{- if $s.NetIpv4TcpKeepaliveProbes}}
net.ipv4.tcp_keepalive_probes={{$s.NetIpv4TcpKeepaliveProbes}}
{{- end}}
{{- if $s.NetIpv4TcpkeepaliveIntvl}}
net.ipv4.tcp_keepalive_intvl={{$s.NetIpv4TcpkeepaliveIntvl}}
{{- end}}
{{- if $s.NetIpv4TcpTwReuse}}
net.ipv4.tcp_tw_reuse={{if $s.NetIpv4TcpTwReuse}}1{{else}}0{{end}}
{{- end}}
{{- if $s.NetIpv4IpLocalPortRange}}
net.ipv4.ip_local_port_range={{$s.NetIpv4IpLocalPortRange}}
{{$rangeEnd := getPortRangeEndValue $s.NetIpv4IpLocalPortRange}}
{{ if ge $rangeEnd 65330}}
net.ipv4.ip_local_reserved_ports=65330
{{- end}}
{{- end}}
{{- if $s.NetNetfilterNfConntrackMax}}
net.netfilter.nf_conntrack_max={{$s.NetNetfilterNfConntrackMax}}
{{- end}}
{{- if $s.NetNetfilterNfConntrackBuckets}}
net.netfilter.nf_conntrack_buckets={{$s.NetNetfilterNfConntrackBuckets}}
{{- end}}
{{- if $s.FsInotifyMaxUserWatches}}
fs.inotify.max_user_watches={{$s.FsInotifyMaxUserWatches}}
{{- end}}
{{- if $s.FsFileMax}}
fs.file-max={{$s.FsFileMax}}
{{- end}}
{{- if $s.FsAioMaxNr}}
fs.aio-max-nr={{$s.FsAioMaxNr}}
{{- end}}
{{- if $s.FsNrOpen}}
fs.nr_open={{$s.FsNrOpen}}
{{- end}}
{{- if $s.KernelThreadsMax}}
kernel.threads-max={{$s.KernelThreadsMax}}
{{- end}}
{{- if $s.VMMaxMapCount}}
vm.max_map_count={{$s.VMMaxMapCount}}
{{- end}}
{{- if $s.VMSwappiness}}
vm.swappiness={{$s.VMSwappiness}}
{{- end}}
{{- if $s.VMVfsCachePressure}}
vm.vfs_cache_pressure={{$s.VMVfsCachePressure}}
{{- end}}
{{- end}}
{{- end}}
`

const kubenetCniTemplate = `{
	"cniVersion": "0.3.1",
	"name": "kubenet",
	"plugins": [{
		"type": "bridge",
		"bridge": "cbr0",
		"mtu": 1500,
		"addIf": "eth0",
		"isGateway": true,
		"ipMasq": false,
		"promiscMode": true,
		"hairpinMode": false,
		"ipam": {
			"type": "host-local",
			"ranges": [{{range $i, $range := .PodCIDRRanges}}{{if $i}}, {{end}}[{"subnet": "{{$range}}"}]{{end}}],
			"routes": [{{range $i, $route := .Routes}}{{if $i}}, {{end}}{"dst": "{{$route}}"}{{end}}]
		}
	},
	{
		"type": "portmap",
		"capabilities": {"portMappings": true},
		"externalSetMarkChain": "KUBE-MARK-MASQ"
	}]
}
`

type ContainerdConfigTemplate string

// this pains me, but to make it respect mutability of vmss tags,
// we cannot use go templates at runtime.
// CSE needs to be able to generate the full config, with all params,
// with the tags pulled from wireserver. this is a hack to avoid
// moving all the go templates to CSE -- we allow two options,
// duplicate them in CSE base64-encoded, and pick the right one.
// they're identical except for GPU runtime class.
const (
	containerdV1ConfigTemplate ContainerdConfigTemplate = `version = 2
oom_score = -999{{if HasDataDir }}
root = "{{GetDataDir}}"{{- end}}
{{- if IsKata }}
[plugins."io.containerd.snapshotter.v1.erofs"]
  default_size = "10G"
  enable_fsverity = false
  ovl_mount_options = []

[plugins."io.containerd.service.v1.diff-service"]
  default = ["erofs", "walking"]

[plugins."io.containerd.differ.v1.erofs"]
  mkfs_options = ["-T0", "--mkfs-time", "--sort=none"]
  enable_tar_index = false
{{- end}}
[plugins."io.containerd.grpc.v1.cri"]
  sandbox_image = "{{GetPodInfraContainerSpec}}"
  enable_cdi = true
  [plugins."io.containerd.grpc.v1.cri".containerd]
    {{- if IsKata }}
    disable_snapshot_annotations = false
    snapshotter = "overlayfs"
    {{- end}}
    {{- if IsArtifactStreamingEnabled }}
    snapshotter = "overlaybd"
    disable_snapshot_annotations = false
    {{- end}}
    {{- if IsNSeriesSKU }}
    default_runtime_name = "nvidia-container-runtime"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.nvidia-container-runtime]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.nvidia-container-runtime.options]
      BinaryName = "/usr/bin/nvidia-container-runtime"
      {{- if IsCgroupV2 }}
      SystemdCgroup = true
      {{- end}}
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.untrusted]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.untrusted.options]
      BinaryName = "/usr/bin/nvidia-container-runtime"
    {{- else}}
    default_runtime_name = "runc"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc.options]
      BinaryName = "/usr/bin/runc"
      {{- if IsCgroupV2 }}
      SystemdCgroup = true
      {{- end}}
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.untrusted]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.untrusted.options]
      BinaryName = "/usr/bin/runc"
    {{- end}}
  {{- if and (IsKubenet) (not HasCalicoNetworkPolicy) }}
  [plugins."io.containerd.grpc.v1.cri".cni]
    bin_dir = "/opt/cni/bin"
    conf_dir = "/etc/cni/net.d"
    conf_template = "/etc/containerd/kubenet_template.conf"
  {{- end}}
  {{- if IsKubernetesVersionGe "1.22.0"}}
  [plugins."io.containerd.grpc.v1.cri".registry]
    config_path = "/etc/containerd/certs.d"
  {{- end}}
  [plugins."io.containerd.grpc.v1.cri".registry.headers]
    X-Meta-Source-Client = ["azure/aks"]
[metrics]
  address = "0.0.0.0:10257"
{{- if IsArtifactStreamingEnabled }}
[proxy_plugins]
  [proxy_plugins.overlaybd]
    type = "snapshot"
    address = "/run/overlaybd-snapshotter/overlaybd.sock"
{{- end}}
{{- if IsKata }}
[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata]
  runtime_type = "io.containerd.kata.v2"
  privileged_without_host_devices = true
  snapshotter = "overlayfs"
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata.options]
    ConfigPath = "/usr/share/defaults/kata-containers/configuration.toml"
[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata-v2]
  runtime_path = "/usr/local/bin/containerd-shim-kata-v2-rs"
  runtime_type = "io.containerd.kata.v2"
  privileged_without_host_devices = true
  pod_annotations = ["io.katacontainers.snapshot-name"]
  snapshotter = "erofs"
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata-v2.options]
    ConfigPath = "/usr/share/defaults/kata-containers/configuration-clh-azure-runtime-rs-v2.toml"
[proxy_plugins]
  [proxy_plugins.tardev]
    type = "snapshot"
    address = "/run/containerd/tardev-snapshotter.sock"
[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata-cc]
  snapshotter = "tardev"
  runtime_type = "io.containerd.kata-cc.v2"
  privileged_without_host_devices = true
  pod_annotations = ["io.katacontainers.*"]
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata-cc.options]
    ConfigPath = "/opt/confidential-containers/share/defaults/kata-containers/configuration-clh-snp.toml"
{{- end}}
`
	// Keep the 2.3 baseline in sync with ANC's containerd_v2_defaults.toml.gtpl.
	// Server settings use schema 3 so older 2.x binaries can still load the config.
	containerdV2DefaultsTemplate = `{{- define "containerd-v2-defaults" }}
state = "/run/containerd"
temp = ""
disabled_plugins = []
required_plugins = []

[grpc]
  address = "/run/containerd/containerd.sock"
  tcp_address = ""
  tcp_tls_ca = ""
  tcp_tls_cert = ""
  tcp_tls_key = ""
  uid = 0
  gid = 0
  max_recv_message_size = 16777216
  max_send_message_size = 16777216

[ttrpc]
  address = ""
  uid = 0
  gid = 0

[debug]
  address = ""
  uid = 0
  gid = 0
  level = ""
  format = ""
  log_trace_id = false

[plugins."io.containerd.cri.v1.runtime"]
  enable_selinux = false
  selinux_category_range = 1024
  max_container_log_line_size = 16384
  disable_apparmor = false
  restrict_oom_score_adj = false
  disable_proc_mount = false
  unset_seccomp_profile = ""
  tolerate_missing_hugetlb_controller = true
  disable_hugetlb_controller = true
  device_ownership_from_security_context = false
  ignore_image_defined_volumes = false
  netns_mounts_under_state_dir = false
  enable_unprivileged_ports = true
  enable_unprivileged_icmp = true
  enable_cdi = true
  cdi_spec_dirs = ["/etc/cdi", "/var/run/cdi"]
  drain_exec_sync_io_timeout = "0s"
  ignore_deprecation_warnings = []
  stats_collect_period = ""
  stats_retention_period = ""
  enable_criu = true
  enable_experimental_restore_via_create = false

[plugins."io.containerd.gc.v1.scheduler"]
  pause_threshold = 0.02
  deletion_threshold = 0
  mutation_threshold = 100
  schedule_delay = "0s"
  startup_delay = "100ms"

[plugins."io.containerd.grpc.v1.cri"]
  disable_tcp_service = true
  stream_server_address = "127.0.0.1"
  stream_server_port = "0"
  stream_idle_timeout = "4h0m0s"
  enable_tls_streaming = false
  [plugins."io.containerd.grpc.v1.cri".x509_key_pair_streaming]
    tls_cert_file = ""
    tls_key_file = ""

[plugins."io.containerd.image-verifier.v1.bindir"]
  bin_dir = "/opt/containerd/image-verifier/bin"
  max_verifiers = 10
  per_verifier_timeout = "10s"

[plugins."io.containerd.internal.v1.opt"]
  path = "/opt/containerd"

[plugins."io.containerd.internal.v1.tracing"]

[plugins."io.containerd.metadata.v1.bolt"]
  content_sharing_policy = "shared"
  no_sync = false

[plugins."io.containerd.monitor.container.v1.restart"]
  interval = "10s"

[plugins."io.containerd.monitor.task.v1.cgroups"]
  no_prometheus = false

[plugins."io.containerd.mount-handler.v1.erofs"]

[plugins."io.containerd.nri.v1.nri"]
  disable = false
  socket_path = "/var/run/nri/nri.sock"
  plugin_path = "/opt/nri/plugins"
  plugin_config_path = "/etc/nri/conf.d"
  plugin_registration_timeout = "5s"
  plugin_request_timeout = "2s"
  disable_connections = false
  [plugins."io.containerd.nri.v1.nri".default_validator]
    enable = false
    reject_oci_hook_adjustment = false
    reject_runtime_default_seccomp_adjustment = false
    reject_unconfined_seccomp_adjustment = false
    reject_custom_seccomp_adjustment = false
    reject_namespace_adjustment = false
    reject_sysctl_adjustment = false
    required_plugins = []
    tolerate_missing_plugins_annotation = ""

[plugins."io.containerd.service.v1.tasks-service"]
  blockio_config_file = ""
  rdt_config_file = ""

[plugins."io.containerd.shim.v1.manager"]
  env = []
  socket_dir = ""

[plugins."io.containerd.snapshotter.v1.blockfile"]
  root_path = ""
  scratch_file = ""
  fs_type = ""
  mount_options = []
  recreate_scratch = false

[plugins."io.containerd.snapshotter.v1.btrfs"]
  root_path = ""

[plugins."io.containerd.snapshotter.v1.devmapper"]
  root_path = ""
  pool_name = ""
  base_image_size = ""
  async_remove = false
  discard_blocks = false
  fs_type = ""
  fs_options = ""

[plugins."io.containerd.snapshotter.v1.native"]
  root_path = ""

[plugins."io.containerd.snapshotter.v1.overlayfs"]
  root_path = ""
  upperdir_label = false
  sync_remove = false
  slow_chown = false
  mount_options = []

[plugins."io.containerd.snapshotter.v1.zfs"]
  root_path = ""

[plugins."io.containerd.tracing.processor.v1.otlp"]

[cgroup]
  path = ""

[timeouts]
  "io.containerd.timeout.bolt.open" = "0s"
  "io.containerd.timeout.cri.defercleanup" = "1m0s"
  "io.containerd.timeout.metrics.shimstats" = "2s"
  "io.containerd.timeout.shim.cleanup" = "5s"
  "io.containerd.timeout.shim.load" = "5s"
  "io.containerd.timeout.shim.shutdown" = "3s"
  "io.containerd.timeout.task.state" = "2s"

[stream_processors."io.containerd.ocicrypt.decoder.v1.tar"]
  accepts = ["application/vnd.oci.image.layer.v1.tar+encrypted"]
  returns = "application/vnd.oci.image.layer.v1.tar"
  path = "ctd-decoder"
  args = ["--decryption-keys-path", "/etc/containerd/ocicrypt/keys"]
  env = ["OCICRYPT_KEYPROVIDER_CONFIG=/etc/containerd/ocicrypt/ocicrypt_keyprovider.conf"]

[stream_processors."io.containerd.ocicrypt.decoder.v1.tar.gzip"]
  accepts = ["application/vnd.oci.image.layer.v1.tar+gzip+encrypted"]
  returns = "application/vnd.oci.image.layer.v1.tar+gzip"
  path = "ctd-decoder"
  args = ["--decryption-keys-path", "/etc/containerd/ocicrypt/keys"]
  env = ["OCICRYPT_KEYPROVIDER_CONFIG=/etc/containerd/ocicrypt/ocicrypt_keyprovider.conf"]
{{- end }}`
	containerdV2ConfigTemplate ContainerdConfigTemplate = `version = 3
oom_score = -999{{if HasDataDir }}
root = "{{GetDataDir}}"{{- else}}
root = "/var/lib/containerd"{{- end}}
{{- template "containerd-v2-defaults" . }}
{{- if IsKata }}
[plugins."io.containerd.snapshotter.v1.erofs"]
  default_size = "10G"
  enable_fsverity = false
  ovl_mount_options = []

[plugins."io.containerd.service.v1.diff-service"]
  default = ["erofs", "walking"]

[plugins."io.containerd.differ.v1.erofs"]
  mkfs_options = ["-T0", "--mkfs-time", "--sort=none"]
  enable_tar_index = false
{{- else}}
[plugins."io.containerd.snapshotter.v1.erofs"]
  root_path = ""
  ovl_mount_options = []
  enable_fsverity = false
  set_immutable = false
  default_size = ""
  dmverity_mode = ""

[plugins."io.containerd.service.v1.diff-service"]
  default = ["walking"]
  sync_fs = false

[plugins."io.containerd.differ.v1.erofs"]
  mkfs_options = []
  enable_tar_index = false
  enable_dmverity = false
{{- end}}
[plugins."io.containerd.cri.v1.images"]
  discard_unpacked_layers = false
  max_concurrent_downloads = 3
  concurrent_layer_fetch_buffer = 0
  stats_collect_period = 10
  use_local_image_pull = false
  image_pull_with_sync_fs = false
  image_pull_progress_timeout = "5m0s"
{{- if IsArtifactStreamingEnabled }}
  snapshotter = "overlaybd"
  disable_snapshot_annotations = false
{{- else}}
  snapshotter = "overlayfs"
  disable_snapshot_annotations = true
{{- end}}
  [plugins."io.containerd.cri.v1.images".image_decryption]
    key_model = "node"
  [plugins."io.containerd.cri.v1.images".pinned_images]
    sandbox = "{{GetPodInfraContainerSpec}}"
  {{- if IsKubernetesVersionGe "1.22.0"}}
  [plugins."io.containerd.cri.v1.images".registry]
    config_path = "/etc/containerd/certs.d"
  {{- end}}
  [plugins."io.containerd.cri.v1.images".registry.headers]
    X-Meta-Source-Client = ["azure/aks"]
[plugins."io.containerd.cri.v1.runtime".containerd]
    ignore_blockio_not_enabled_errors = false
    ignore_rdt_not_enabled_errors = false
    {{- if IsNSeriesSKU }}
    default_runtime_name = "nvidia-container-runtime"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.nvidia-container-runtime]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.nvidia-container-runtime.options]
      BinaryName = "/usr/bin/nvidia-container-runtime"
      SystemdCgroup = true
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.untrusted]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.untrusted.options]
      BinaryName = "/usr/bin/nvidia-container-runtime"
    {{- else}}
    default_runtime_name = "runc"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.runc]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.runc.options]
      BinaryName = "/usr/bin/runc"
      SystemdCgroup = true
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.untrusted]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.untrusted.options]
      BinaryName = "/usr/bin/runc"
    {{- end}}
  [plugins."io.containerd.cri.v1.runtime".cni]
    bin_dirs = ["/opt/cni/bin"]
    conf_dir = "/etc/cni/net.d"
    max_conf_num = 1
    setup_serially = false
    ip_pref = ""
    use_internal_loopback = false
  {{- if and (IsKubenet) (not HasCalicoNetworkPolicy) }}
    conf_template = "/etc/containerd/kubenet_template.conf"
  {{- else}}
    conf_template = ""
  {{- end}}
[plugins."io.containerd.transfer.v1.local"]
  max_concurrent_downloads = 3
  concurrent_layer_fetch_buffer = 0
  max_concurrent_uploaded_layers = 3
  check_platform_supported = false
  config_path = ""
  max_concurrent_unpacks = 1
[metrics]
  address = "0.0.0.0:10257"
  grpc_histogram = false
{{- if IsArtifactStreamingEnabled }}
[proxy_plugins]
  [proxy_plugins.overlaybd]
    type = "snapshot"
    address = "/run/overlaybd-snapshotter/overlaybd.sock"
{{- end}}
{{- if IsKata }}
[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata]
  runtime_type = "io.containerd.kata.v2"
  privileged_without_host_devices = true
  snapshotter = "overlayfs"
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata.options]
    ConfigPath = "/usr/share/defaults/kata-containers/configuration.toml"
[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata-v2]
  runtime_path = "/usr/local/bin/containerd-shim-kata-v2-rs"
  runtime_type = "io.containerd.kata.v2"
  privileged_without_host_devices = true
  pod_annotations = ["io.katacontainers.snapshot-name"]
  snapshotter = "erofs"
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata-v2.options]
    ConfigPath = "/usr/share/defaults/kata-containers/configuration-clh-azure-runtime-rs-v2.toml"
[proxy_plugins]
  [proxy_plugins.tardev]
    type = "snapshot"
    address = "/run/containerd/tardev-snapshotter.sock"
[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata-cc]
  snapshotter = "tardev"
  runtime_type = "io.containerd.kata-cc.v2"
  privileged_without_host_devices = true
  pod_annotations = ["io.katacontainers.*"]
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata-cc.options]
    ConfigPath = "/opt/confidential-containers/share/defaults/kata-containers/configuration-clh-snp.toml"
{{- if IsAzureLinuxV3KataCC }}
[plugins."io.containerd.cri.v1.runtime".containerd.runtimes.kata-cc]
  snapshotter = "tardev"
  runtime_type = "io.containerd.kata-cc.v2"
  privileged_without_host_devices = true
  pod_annotations = ["io.katacontainers.*"]
  [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.kata-cc.options]
    ConfigPath = "/opt/confidential-containers/share/defaults/kata-containers/configuration-clh-snp.toml"
{{- end}}
{{- end}}
`
	containerdV2NoGPUConfigTemplate ContainerdConfigTemplate = `version = 3
oom_score = -999{{if HasDataDir }}
root = "{{GetDataDir}}"{{- else}}
root = "/var/lib/containerd"{{- end}}
{{- template "containerd-v2-defaults" . }}
{{- if IsKata }}
[plugins."io.containerd.snapshotter.v1.erofs"]
  default_size = "10G"
  enable_fsverity = false
  ovl_mount_options = []

[plugins."io.containerd.service.v1.diff-service"]
  default = ["erofs", "walking"]

[plugins."io.containerd.differ.v1.erofs"]
  mkfs_options = ["-T0", "--mkfs-time", "--sort=none"]
  enable_tar_index = false
{{- else}}
[plugins."io.containerd.snapshotter.v1.erofs"]
  root_path = ""
  ovl_mount_options = []
  enable_fsverity = false
  set_immutable = false
  default_size = ""
  dmverity_mode = ""

[plugins."io.containerd.service.v1.diff-service"]
  default = ["walking"]
  sync_fs = false

[plugins."io.containerd.differ.v1.erofs"]
  mkfs_options = []
  enable_tar_index = false
  enable_dmverity = false
{{- end}}
[plugins."io.containerd.cri.v1.images"]
  discard_unpacked_layers = false
  max_concurrent_downloads = 3
  concurrent_layer_fetch_buffer = 0
  stats_collect_period = 10
  use_local_image_pull = false
  image_pull_with_sync_fs = false
  image_pull_progress_timeout = "5m0s"
{{- if IsArtifactStreamingEnabled }}
  snapshotter = "overlaybd"
  disable_snapshot_annotations = false
{{- else}}
  snapshotter = "overlayfs"
  disable_snapshot_annotations = true
{{- end}}
  [plugins."io.containerd.cri.v1.images".image_decryption]
    key_model = "node"
  [plugins."io.containerd.cri.v1.images".pinned_images]
    sandbox = "{{GetPodInfraContainerSpec}}"
  {{- if IsKubernetesVersionGe "1.22.0"}}
  [plugins."io.containerd.cri.v1.images".registry]
    config_path = "/etc/containerd/certs.d"
  {{- end}}
  [plugins."io.containerd.cri.v1.images".registry.headers]
    X-Meta-Source-Client = ["azure/aks"]
[plugins."io.containerd.cri.v1.runtime".containerd]
    ignore_blockio_not_enabled_errors = false
    ignore_rdt_not_enabled_errors = false
    default_runtime_name = "runc"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.runc]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.runc.options]
      BinaryName = "/usr/bin/runc"
      SystemdCgroup = true
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.untrusted]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.untrusted.options]
      BinaryName = "/usr/bin/runc"
  [plugins."io.containerd.cri.v1.runtime".cni]
    bin_dirs = ["/opt/cni/bin"]
    conf_dir = "/etc/cni/net.d"
    max_conf_num = 1
    setup_serially = false
    ip_pref = ""
    use_internal_loopback = false
  {{- if and (IsKubenet) (not HasCalicoNetworkPolicy) }}
    conf_template = "/etc/containerd/kubenet_template.conf"
  {{- else}}
    conf_template = ""
  {{- end}}
[plugins."io.containerd.transfer.v1.local"]
  max_concurrent_downloads = 3
  concurrent_layer_fetch_buffer = 0
  max_concurrent_uploaded_layers = 3
  check_platform_supported = false
  config_path = ""
  max_concurrent_unpacks = 1
[metrics]
  address = "0.0.0.0:10257"
  grpc_histogram = false
{{- if IsArtifactStreamingEnabled }}
[proxy_plugins]
  [proxy_plugins.overlaybd]
    type = "snapshot"
    address = "/run/overlaybd-snapshotter/overlaybd.sock"
{{- end}}
{{- if IsKata }}
[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata]
  runtime_type = "io.containerd.kata.v2"
  privileged_without_host_devices = true
  snapshotter = "overlayfs"
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata.options]
    ConfigPath = "/usr/share/defaults/kata-containers/configuration.toml"
[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata-v2]
  runtime_path = "/usr/local/bin/containerd-shim-kata-v2-rs"
  runtime_type = "io.containerd.kata.v2"
  privileged_without_host_devices = true
  pod_annotations = ["io.katacontainers.snapshot-name"]
  snapshotter = "erofs"
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata-v2.options]
    ConfigPath = "/usr/share/defaults/kata-containers/configuration-clh-azure-runtime-rs-v2.toml"
[proxy_plugins]
  [proxy_plugins.tardev]
    type = "snapshot"
    address = "/run/containerd/tardev-snapshotter.sock"
{{- if IsAzureLinuxV3KataCC }}
[plugins."io.containerd.cri.v1.runtime".containerd.runtimes.kata-cc]
  snapshotter = "tardev"
  runtime_type = "io.containerd.kata-cc.v2"
  privileged_without_host_devices = true
  pod_annotations = ["io.katacontainers.*"]
  [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.kata-cc.options]
    ConfigPath = "/opt/confidential-containers/share/defaults/kata-containers/configuration-clh-snp.toml"
{{- end}}
{{- end}}
`
	containerdV1NoGPUConfigTemplate ContainerdConfigTemplate = `version = 2
oom_score = -999{{if HasDataDir }}
root = "{{GetDataDir}}"{{- end}}
{{- if IsKata }}
[plugins."io.containerd.snapshotter.v1.erofs"]
  default_size = "10G"
  enable_fsverity = false
  ovl_mount_options = []

[plugins."io.containerd.service.v1.diff-service"]
  default = ["erofs", "walking"]

[plugins."io.containerd.differ.v1.erofs"]
  mkfs_options = ["-T0", "--mkfs-time", "--sort=none"]
  enable_tar_index = false
{{- end}}
[plugins."io.containerd.grpc.v1.cri"]
  sandbox_image = "{{GetPodInfraContainerSpec}}"
  [plugins."io.containerd.grpc.v1.cri".containerd]
    {{- if IsKata }}
    disable_snapshot_annotations = false
    snapshotter = "overlayfs"
    {{- end}}
    {{- if IsArtifactStreamingEnabled }}
    snapshotter = "overlaybd"
    disable_snapshot_annotations = false
    {{- end}}
    default_runtime_name = "runc"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc.options]
      BinaryName = "/usr/bin/runc"
      {{- if IsCgroupV2 }}
      SystemdCgroup = true
      {{- end}}
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.untrusted]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.untrusted.options]
      BinaryName = "/usr/bin/runc"
  {{- if and (IsKubenet) (not HasCalicoNetworkPolicy) }}
  [plugins."io.containerd.grpc.v1.cri".cni]
    bin_dir = "/opt/cni/bin"
    conf_dir = "/etc/cni/net.d"
    conf_template = "/etc/containerd/kubenet_template.conf"
  {{- end}}
  {{- if IsKubernetesVersionGe "1.22.0"}}
  [plugins."io.containerd.grpc.v1.cri".registry]
    config_path = "/etc/containerd/certs.d"
  {{- end}}
  [plugins."io.containerd.grpc.v1.cri".registry.headers]
    X-Meta-Source-Client = ["azure/aks"]
[metrics]
  address = "0.0.0.0:10257"
{{- if IsArtifactStreamingEnabled }}
[proxy_plugins]
  [proxy_plugins.overlaybd]
    type = "snapshot"
    address = "/run/overlaybd-snapshotter/overlaybd.sock"
{{- end}}
{{- if IsKata }}
[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata]
  runtime_type = "io.containerd.kata.v2"
  privileged_without_host_devices = true
  snapshotter = "overlayfs"
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata.options]
    ConfigPath = "/usr/share/defaults/kata-containers/configuration.toml"
[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata-v2]
  runtime_path = "/usr/local/bin/containerd-shim-kata-v2-rs"
  runtime_type = "io.containerd.kata.v2"
  privileged_without_host_devices = true
  pod_annotations = ["io.katacontainers.snapshot-name"]
  snapshotter = "erofs"
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata-v2.options]
    ConfigPath = "/usr/share/defaults/kata-containers/configuration-clh-azure-runtime-rs-v2.toml"
[proxy_plugins]
  [proxy_plugins.tardev]
    type = "snapshot"
    address = "/run/containerd/tardev-snapshotter.sock"
[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata-cc]
  snapshotter = "tardev"
  runtime_type = "io.containerd.kata-cc.v2"
  privileged_without_host_devices = true
  pod_annotations = ["io.katacontainers.*"]
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata-cc.options]
    ConfigPath = "/opt/confidential-containers/share/defaults/kata-containers/configuration-clh-snp.toml"
{{- end}}
`
)

func containerdConfigFromTemplate(
	config *datamodel.NodeBootstrappingConfiguration,
	profile *datamodel.AgentPoolProfile,
	tmpl ContainerdConfigTemplate,
) (string, error) {
	parameters := getParameters(config)
	variables := getCustomDataVariables(config)
	bakerFuncMap := getBakerFuncMap(config, parameters, variables)
	text := string(tmpl)
	if tmpl == containerdV2ConfigTemplate || tmpl == containerdV2NoGPUConfigTemplate {
		text = containerdV2DefaultsTemplate + text
	}
	containerdConfigTemplate := template.Must(template.New("kubenet").Funcs(bakerFuncMap).Parse(text))
	var b bytes.Buffer
	if err := containerdConfigTemplate.Execute(&b, profile); err != nil {
		return "", fmt.Errorf("failed to execute sysctl template: %w", err)
	}
	return base64.StdEncoding.EncodeToString(b.Bytes()), nil
}

// ----------------------- Start of changes related to localdns ------------------------------------------.
// Parse and generate localdns Corefile from template and LocalDNSProfile.
// includeHostsPlugin controls whether the hosts plugin blocks for caching critical AKS FQDNs
// are included in the generated Corefile. When false, the same template is rendered without
// the hosts blocks, used as a fallback when enableAKSLocalDNSHostsSetup fails at provisioning time.
func GenerateLocalDNSCoreFile(
	config *datamodel.NodeBootstrappingConfiguration,
	profile *datamodel.AgentPoolProfile,
	includeHostsPlugin bool,
) (string, error) {
	parameters := getParameters(config)
	variables := getCustomDataVariables(config)
	bakerFuncMap := getBakerFuncMap(config, parameters, variables)

	if profile == nil || profile.LocalDNSProfile == nil || !profile.ShouldEnableLocalDNS() {
		return "", nil
	}

	funcMapForHasSuffix := template.FuncMap{
		"hasSuffix": strings.HasSuffix,
	}
	localDNSCoreFileData := profile.GetLocalDNSCoreFileData()
	localDNSCoreFileData.IncludeHostsPlugin = includeHostsPlugin
	localDNSCorefileTemplate, err := template.New("localdnscorefile").Funcs(bakerFuncMap).Funcs(funcMapForHasSuffix).Parse(localDNSCoreFileTemplateString)
	if err != nil {
		return "", fmt.Errorf("failed to parse localdns corefile template: %w", err)
	}

	// Generate the Corefile content.
	var corefileBuffer bytes.Buffer
	if err := localDNSCorefileTemplate.Execute(&corefileBuffer, localDNSCoreFileData); err != nil {
		return "", fmt.Errorf("failed to execute localdns corefile template: %w", err)
	}

	// Return the rendered Corefile as a plain string.
	return corefileBuffer.String(), nil
}

// Template to create corefile that will be used by localdns service.
// When IncludeHostsPlugin is true, the hosts plugin blocks for caching critical AKS FQDNs
// (mcr.microsoft.com, packages.aks.azure.com, etc.) are included in root domain server blocks.
// When false, hosts blocks are omitted — used as a fallback when enableAKSLocalDNSHostsSetup fails at
// provisioning time, following the same dual-config pattern used for containerd GPU/no-GPU configs.
// FIPS nodes skip loadbalance to avoid blocking DNS response workers in OpenSSL randomness.
const localDNSCoreFileTemplateString = `# ***********************************************************************************
# WARNING: Changes to this file will be overwritten and not persisted.
# ***********************************************************************************
# whoami (used for health check of DNS)
health-check.localdns.local:53 {
    bind {{$.NodeListenerIP}} {{$.ClusterListenerIP}}
    reload
    whoami
}
# VnetDNS overrides apply to DNS traffic from pods with dnsPolicy:default or kubelet (referred to as VnetDNS traffic).
{{- range $domain, $override := $.VnetDNSOverrides -}}
{{- $isRootDomain := eq $domain "." -}}
{{- $fwdToClusterCoreDNS := or (hasSuffix $domain "cluster.local") (eq $override.ForwardDestination "ClusterCoreDNS")}}
{{- $forwardPolicy := "sequential" -}}
{{- if eq $override.ForwardPolicy "RoundRobin" -}}
    {{- $forwardPolicy = "round_robin" -}}
{{- else if eq $override.ForwardPolicy "Random" -}}
    {{- $forwardPolicy = "random" -}}
{{- end }}
{{$domain}}:53 {
	{{- if eq $override.QueryLogging "Error" }}
    errors
    {{- else if eq $override.QueryLogging "Log" }}
    log
    {{- end }}
    bind {{$.NodeListenerIP}}
    {{- if and $isRootDomain $.IncludeHostsPlugin}}
    # Check /etc/localdns/hosts first for critical AKS FQDNs (mcr.microsoft.com, packages.aks.azure.com, etc.)
    hosts /etc/localdns/hosts {
        ttl 5
        reload 5s
        fallthrough
    }
    {{- end}}
    {{- if $isRootDomain}}
    forward . {{$.AzureDNSIP}} {
    {{- else}}
    {{- if $fwdToClusterCoreDNS}}
    forward . {{$.CoreDNSServiceIP}} {
    {{- else}}
    forward . {{$.AzureDNSIP}} {
    {{- end}}
	{{- end}}
        {{- if eq $override.Protocol "ForceTCP"}}
        force_tcp
        {{- end}}
        {{- if eq $override.Protocol "PreferUDP"}}
        prefer_udp
        {{- end}}
        policy {{$forwardPolicy}}
        max_concurrent {{$override.MaxConcurrent}}
        {{- if and $override.HealthCheck $override.HealthCheck.GetDuration}}
        {{- $duration := $override.HealthCheck.GetDuration}}
        {{- $noRec := $override.HealthCheck.GetNoRec}}
        {{- $domain := $override.HealthCheck.GetDomain}}
        health_check {{$duration}}{{if $noRec}} no_rec{{end}}{{if $domain}} domain {{$domain}}{{end}}
        {{- end}}
        {{- if $override.GetFailfastAllUnhealthyUpstreams}}
        failfast_all_unhealthy_upstreams
        {{- end}}
    }
    ready {{$.NodeListenerIP}}:8181
    cache {{$override.CacheDurationInSeconds}} {
        success 9984
        denial 9984
        {{- if ne $override.ServeStale "Disable"}}
        {{- if eq $override.ServeStale "Verify"}}
        serve_stale {{$override.ServeStaleDurationInSeconds}}s verify
        {{- else if eq $override.ServeStale "Immediate"}}
        serve_stale {{$override.ServeStaleDurationInSeconds}}s immediate
        {{- end }}
        {{- if and $isRootDomain (eq $override.ServeStalePolicy "PreferPositive") (or (eq $override.ServeStale "Verify") (eq $override.ServeStale "Immediate"))}}
        serve_stale_policy prefer_positive
        {{- end }}
        {{- end }}
        servfail 0
    }
    {{- if not (FIPSEnabled)}}
    loadbalance
    {{- end}}
    loop
    nsid localdns
    prometheus :9253
    {{- if $isRootDomain}}
    template ANY ANY internal.cloudapp.net {
        match "^(?:[^.]+\.){4,}internal\.cloudapp\.net\.$"
        rcode NXDOMAIN
        fallthrough
    }
    template ANY ANY reddog.microsoft.com {
        rcode NXDOMAIN
    }
    {{- end}}
}
{{- end}}
# KubeDNS overrides apply to DNS traffic from pods with dnsPolicy:ClusterFirst (referred to as KubeDNS traffic).
{{- range $domain, $override := $.KubeDNSOverrides}}
{{- $isRootDomain := eq $domain "." -}}
{{- $fwdToClusterCoreDNS := or (hasSuffix $domain "cluster.local") (eq $override.ForwardDestination "ClusterCoreDNS")}}
{{- $forwardPolicy := "" }}
{{- $forwardPolicy := "sequential" -}}
{{- if eq $override.ForwardPolicy "RoundRobin" -}}
    {{- $forwardPolicy = "round_robin" -}}
{{- else if eq $override.ForwardPolicy "Random" -}}
    {{- $forwardPolicy = "random" -}}
{{- end }}
{{$domain}}:53 {
	{{- if eq $override.QueryLogging "Error" }}
    errors
    {{- else if eq $override.QueryLogging "Log" }}
    log
    {{- end }}
    bind {{$.ClusterListenerIP}}
    {{- if and $isRootDomain $.IncludeHostsPlugin}}
    # Check /etc/localdns/hosts first for critical AKS FQDNs (mcr.microsoft.com, packages.aks.azure.com, etc.)
    hosts /etc/localdns/hosts {
        ttl 5
        reload 5s
        fallthrough
    }
    {{- end}}
    {{- if $fwdToClusterCoreDNS}}
    forward . {{$.CoreDNSServiceIP}} {
    {{- else}}
    forward . {{$.AzureDNSIP}} {
    {{- end}}
        {{- if eq $override.Protocol "ForceTCP"}}
        force_tcp
        {{- end}}
        {{- if eq $override.Protocol "PreferUDP"}}
        prefer_udp
        {{- end}}
        policy {{$forwardPolicy}}
        max_concurrent {{$override.MaxConcurrent}}
        {{- if and $override.HealthCheck $override.HealthCheck.GetDuration}}
        {{- $duration := $override.HealthCheck.GetDuration}}
        {{- $noRec := $override.HealthCheck.GetNoRec}}
        {{- $domain := $override.HealthCheck.GetDomain}}
        health_check {{$duration}}{{if $noRec}} no_rec{{end}}{{if $domain}} domain {{$domain}}{{end}}
        {{- end}}
        {{- if $override.GetFailfastAllUnhealthyUpstreams}}
        failfast_all_unhealthy_upstreams
        {{- end}}
    }
    ready {{$.ClusterListenerIP}}:8181
    cache {{$override.CacheDurationInSeconds}} {
        success 9984
        denial 9984
        {{- if ne $override.ServeStale "Disable"}}
        {{- if eq $override.ServeStale "Verify"}}
        serve_stale {{$override.ServeStaleDurationInSeconds}}s verify
        {{- else if eq $override.ServeStale "Immediate"}}
        serve_stale {{$override.ServeStaleDurationInSeconds}}s immediate
        {{- end }}
        {{- if and $isRootDomain (eq $override.ServeStalePolicy "PreferPositive") (or (eq $override.ServeStale "Verify") (eq $override.ServeStale "Immediate"))}}
        serve_stale_policy prefer_positive
        {{- end }}
        {{- end }}
        servfail 0
    }
    {{- if not (FIPSEnabled)}}
    loadbalance
    {{- end}}
    loop
    nsid localdns-pod
    prometheus :9253
    {{- if $isRootDomain}}
    template ANY ANY internal.cloudapp.net {
        match "^(?:[^.]+\.){4,}internal\.cloudapp\.net\.$"
        rcode NXDOMAIN
        fallthrough
    }
    template ANY ANY reddog.microsoft.com {
        rcode NXDOMAIN
    }
    {{- end}}
}
{{- end}}
`

// ----------------------- End of changes related to localdns ------------------------------------------.
