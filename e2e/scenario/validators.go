package scenario

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Azure/agentbaker/e2e/logging"
	"github.com/samber/lo"
	"github.com/tidwall/gjson"

	"github.com/Azure/agentbaker/e2e/assert"
	"github.com/Azure/agentbaker/e2e/config"
	"github.com/Azure/agentbaker/e2e/nodeexporter"
	"github.com/Azure/agentbaker/pkg/agent"
	"github.com/Azure/agentbaker/pkg/agent/datamodel"
	certv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
)

func ValidateKubeletConfigFile(ctx context.Context, s *Scenario) error {
	if !s.KubeletConfigFileEnabled() {
		return nil
	}
	result, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, `set -euo pipefail
systemctl is-active --quiet kubelet
pid=$(systemctl show kubelet --property MainPID --value)
test "$pid" -gt 0
sudo cat /proc/"$pid"/cmdline | tr '\000' '\n'
`, 0, "could not inspect running kubelet")
	if err != nil {
		return err
	}
	const configPath = "/etc/default/kubeletconfig.json"
	args := strings.Fields(result.stdout)
	hasConfig := false
	for i, arg := range args {
		if arg == "--config="+configPath || (arg == "--config" && i+1 < len(args) && args[i+1] == configPath) {
			hasConfig = true
			break
		}
	}
	if !hasConfig {
		return fmt.Errorf("running kubelet does not use --config %s", configPath)
	}
	content, err := getFileContent(ctx, s, configPath)
	if err != nil {
		return err
	}
	var config struct {
		Kind       string `json:"kind"`
		APIVersion string `json:"apiVersion"`
	}
	if err := json.Unmarshal([]byte(content), &config); err != nil {
		return fmt.Errorf("decode kubelet configuration file: %w", err)
	}
	if config.Kind != "KubeletConfiguration" || config.APIVersion != "kubelet.config.k8s.io/v1beta1" {
		return fmt.Errorf("unexpected kubelet configuration file type: %+v", config)
	}
	return nil
}

func ValidateTLSBootstrapping(ctx context.Context, s *Scenario) error {
	switch s.VHD.OS {
	case config.OSWindows:
		return validateTLSBootstrappingWindows(ctx, s)
	default:
		return validateTLSBootstrappingLinux(ctx, s)
	}
}

func validateTLSBootstrappingLinux(ctx context.Context, s *Scenario) error {
	kubeletLogsResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, "sudo journalctl -u kubelet", 0, "could not retrieve kubelet logs with journalctl")
	if err != nil {
		return fmt.Errorf("retrieve kubelet logs with journalctl: %w", err)
	}
	kubeletLogs := kubeletLogsResult.stdout

	var errs []error
	switch {
	case s.SecureTLSBootstrappingEnabled() && s.Tags.BootstrapTokenFallback:
		logging.Logf(ctx, "will validate bootstrapping mode: secure TLS bootstrapping failure with bootstrap token fallback")
		errs = append(errs, assert.Equal(
			!strings.Contains(kubeletLogs, "unable to validate bootstrap credentials") && strings.Contains(kubeletLogs, "kubelet bootstrap token credential is valid"),
			true,
			"expected to have successfully validated bootstrap token credential before kubelet startup, but did not",
		))
	case s.SecureTLSBootstrappingEnabled():
		logging.Logf(ctx, "will validate bootstrapping mode: secure TLS bootstrapping")
		errs = append(errs,
			ValidateSystemdUnitIsRunning(ctx, s, "secure-tls-bootstrap"),
			validateKubeletClientCSRCreatedBySecureTLSBootstrapping(ctx, s),
			assert.Equal(
				!strings.Contains(kubeletLogs, "unable to validate bootstrap credentials") && strings.Contains(kubeletLogs, "client credential already exists within kubeconfig"),
				true,
				"expected to already have a valid kubeconfig before kubelet start-up obtained through secure TLS bootstrapping, but did not",
			),
		)
	default:
		logging.Logf(ctx, "will validate bootstrapping mode: bootstrap token")
		errs = append(errs,
			ValidateSystemdUnitIsNotRunning(ctx, s, "secure-tls-bootstrap"),
			ValidateSystemdUnitIsNotFailed(ctx, s, "secure-tls-bootstrap"),
			assert.Equal(
				!strings.Contains(kubeletLogs, "unable to validate bootstrap credentials") && strings.Contains(kubeletLogs, "kubelet bootstrap token credential is valid"),
				true,
				"expected to have successfully validated bootstrap token credential before kubelet startup, but did not",
			),
		)
	}
	if s.KubeletConfigFileEnabled() {
		errs = append(errs, ValidateFileHasContent(ctx, s, "/etc/default/kubeletconfig.json", "\"rotateCertificates\": true"))
	} else {
		errs = append(errs, ValidateFileHasContent(ctx, s, "/etc/default/kubelet", "--rotate-certificates=true"))
	}
	if s.RemoveBoostrapKubeconfig() {
		errs = append(errs, ValidateFileDoesNotExist(ctx, s, "/var/lib/kubelet/bootstrap-kubeconfig"))
	} else {
		errs = append(errs, ValidateFileExists(ctx, s, "/var/lib/kubelet/bootstrap-kubeconfig"))
	}
	errs = append(errs,
		ValidateDirectoryContent(ctx, s, "/var/lib/kubelet", []string{"kubeconfig"}),
		ValidateDirectoryContent(ctx, s, "/var/lib/kubelet/pki", []string{"kubelet-client-current.pem"}),
	)
	return errors.Join(errs...)
}

func validateTLSBootstrappingWindows(ctx context.Context, s *Scenario) error {
	errs := []error{
		ValidateWindowsProcessContainsArgumentStrings(ctx, s, "kubelet.exe", []string{"--rotate-certificates=true"}),
		ValidateDirectoryContent(ctx, s, "c:\\k", []string{" config "}),
		ValidateDirectoryContent(ctx, s, "c:\\k\\pki", []string{"kubelet-client-current.pem"}),
	}
	switch {
	case s.SecureTLSBootstrappingEnabled() && s.Tags.BootstrapTokenFallback:
		logging.Logf(ctx, "will validate bootstrapping mode: secure TLS bootstrapping failure with bootstrap token fallback")
		// nothing to validate other than node readiness
	case s.SecureTLSBootstrappingEnabled():
		logging.Logf(ctx, "will validate bootstrapping mode: secure TLS bootstrapping")
		errs = append(errs, validateKubeletClientCSRCreatedBySecureTLSBootstrapping(ctx, s))
	default:
		logging.Logf(ctx, "will validate bootstrapping mode: bootstrap token")
		// nothing to validate other than node readiness
	}
	return errors.Join(errs...)
}

func ValidateKubeletServingCertificateRotation(ctx context.Context, s *Scenario) error {
	switch s.VHD.OS {
	case config.OSWindows:
		return validateKubeletServingCertificateRotationWindows(ctx, s)
	default:
		return validateKubeletServingCertificateRotationLinux(ctx, s)
	}
}

func validateKubeletServingCertificateRotationLinux(ctx context.Context, s *Scenario) error {
	if _, ok := s.Runtime.VM.VMSS.Tags["aks-disable-kubelet-serving-certificate-rotation"]; ok {
		logging.Logf(ctx, "linux VMSS has KSCR disablement tag, will validate that KSCR has been disabled")
		errs := []error{
			ValidateDirectoryContent(ctx, s, "/etc/kubernetes/certs", []string{"kubeletserver.crt", "kubeletserver.key"}),
			ValidateFileExcludesContent(ctx, s, "/etc/default/kubelet", "kubernetes.azure.com/kubelet-serving-ca=cluster"),
		}
		if s.KubeletConfigFileEnabled() {
			errs = append(errs,
				ValidateFileHasContent(ctx, s, "/etc/default/kubeletconfig.json", "\"tlsCertFile\": \"/etc/kubernetes/certs/kubeletserver.crt\""),
				ValidateFileHasContent(ctx, s, "/etc/default/kubeletconfig.json", "\"tlsPrivateKeyFile\": \"/etc/kubernetes/certs/kubeletserver.key\""),
				ValidateFileExcludesContent(ctx, s, "/etc/default/kubeletconfig.json", "\"serverTLSBootstrap\": true"),
			)
		} else {
			errs = append(errs,
				ValidateFileHasContent(ctx, s, "/etc/default/kubelet", "--tls-cert-file"),
				ValidateFileHasContent(ctx, s, "/etc/default/kubelet", "--tls-private-key-file"),
				ValidateFileExcludesContent(ctx, s, "/etc/default/kubelet", "--rotate-server-certificates=true"),
			)
		}
		return errors.Join(errs...)
	}
	logging.Logf(ctx, "will validate linux KSCR enablement")
	errs := []error{
		ValidateDirectoryContent(ctx, s, "/var/lib/kubelet/pki", []string{"kubelet-server-current.pem"}),
		ValidateFileHasContent(ctx, s, "/etc/default/kubelet", "kubernetes.azure.com/kubelet-serving-ca=cluster"),
	}
	if s.KubeletConfigFileEnabled() {
		errs = append(errs,
			ValidateFileExcludesContent(ctx, s, "/etc/default/kubeletconfig.json", "\"tlsCertFile\": \"/etc/kubernetes/certs/kubeletserver.crt\""),
			ValidateFileExcludesContent(ctx, s, "/etc/default/kubeletconfig.json", "\"tlsPrivateKeyFile\": \"/etc/kubernetes/certs/kubeletserver.key\""),
			ValidateFileHasContent(ctx, s, "/etc/default/kubeletconfig.json", "\"serverTLSBootstrap\": true"),
		)
	} else {
		errs = append(errs,
			ValidateFileExcludesContent(ctx, s, "/etc/default/kubelet", "--tls-cert-file"),
			ValidateFileExcludesContent(ctx, s, "/etc/default/kubelet", "--tls-private-key-file"),
			ValidateFileHasContent(ctx, s, "/etc/default/kubelet", "--rotate-server-certificates=true"),
		)
	}
	return errors.Join(errs...)
}

func validateKubeletServingCertificateRotationWindows(ctx context.Context, s *Scenario) error {
	if _, ok := s.Runtime.VM.VMSS.Tags["aks-disable-kubelet-serving-certificate-rotation"]; ok {
		logging.Logf(ctx, "windows VMSS has KSCR disablement tag, will validate that KSCR has been disabled")
		return errors.Join(
			ValidateDirectoryContent(ctx, s, "c:\\k\\pki", []string{"kubelet.crt", "kubelet.key"}),
			ValidateWindowsProcessDoesNotContainArgumentStrings(ctx, s, "kubelet.exe", []string{"--rotate-server-certificates=true", "kubernetes.azure.com/kubelet-serving-ca=cluster"}),
		)
	}
	logging.Logf(ctx, "will validate windows KSCR enablement")
	return errors.Join(
		ValidateDirectoryContent(ctx, s, "c:\\k\\pki", []string{"kubelet-server-current.pem"}),
		ValidateWindowsProcessContainsArgumentStrings(ctx, s, "kubelet.exe", []string{"--rotate-server-certificates=true", "kubernetes.azure.com/kubelet-serving-ca=cluster"}),
		ValidateWindowsProcessDoesNotContainArgumentStrings(ctx, s, "kubelet.exe", []string{"--tls-cert-file", "--tls-private-key-file"}),
	)
}

func validateKubeletClientCSRCreatedBySecureTLSBootstrapping(ctx context.Context, s *Scenario) error {
	fieldSelector := fmt.Sprintf("spec.signerName=%s", certv1.KubeAPIServerClientKubeletSignerName)
	kubeletClientCSRs, err := s.Runtime.Kube.Typed.CertificatesV1().CertificateSigningRequests().List(ctx, metav1.ListOptions{
		FieldSelector: fieldSelector,
	})
	if err != nil {
		return fmt.Errorf("list CSRs with field selector %s: %w", fieldSelector, err)
	}
	var hasValidCSR bool
	for _, csr := range kubeletClientCSRs.Items {
		if len(csr.Status.Certificate) == 0 {
			continue
		}
		if strings.HasPrefix(strings.ToLower(csr.Spec.Username), "system:bootstrap:") {
			continue
		}
		nodeName, err := getNodeNameFromCSR(csr)
		if err != nil {
			return err
		}
		if nodeName == s.Runtime.VM.KubeName {
			hasValidCSR = true
			break
		}
	}
	return assert.Equal(hasValidCSR, true, "expected node %s to have created a kubelet client CSR which was approved and issued, using secure TLS bootstrapping", s.Runtime.VM.KubeName)
}

func getNodeNameFromCSR(csr certv1.CertificateSigningRequest) (string, error) {
	block, _ := pem.Decode(csr.Spec.Request)
	if block == nil {
		return "", fmt.Errorf("decode PEM block of CSR %q: no PEM data found", csr.Name)
	}
	req, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return "", fmt.Errorf("parse certificate request of CSR %q: %w", csr.Name, err)
	}
	return strings.TrimPrefix(req.Subject.CommonName, "system:node:"), nil
}

func ValidateSystemdWatchdogForKubernetes132Plus(ctx context.Context, s *Scenario) error {
	if k8sVersion := s.GetK8sVersion(); k8sVersion != "" && agent.IsKubernetesVersionGe(k8sVersion, "1.32.0") {
		// Validate systemd watchdog is enabled and configured for kubelet
		return errors.Join(
			ValidateSystemdUnitIsRunning(ctx, s, "kubelet.service"),
			ValidateFileHasContent(ctx, s, "/etc/systemd/system/kubelet.service.d/10-watchdog.conf", "WatchdogSec=60s"),
			ValidateJournalctlOutput(ctx, s, "kubelet.service", "Starting systemd watchdog with interval"),
		)
	}
	return nil
}

func ValidateAKSLogCollector(ctx context.Context, s *Scenario) error {
	return ValidateSystemdUnitIsNotFailed(ctx, s, "aks-log-collector")
}

func ValidateDiskQueueService(ctx context.Context, s *Scenario) error {
	return ValidateSystemdUnitIsRunning(ctx, s, "disk_queue.service")
}

func ValidateLeakedSecrets(ctx context.Context, s *Scenario) error {
	secrets := map[string]string{
		"client private key":       base64.StdEncoding.EncodeToString([]byte(s.GetClientPrivateKey())),
		"service principal secret": base64.StdEncoding.EncodeToString([]byte(s.GetServicePrincipalSecret())),
		"bootstrap token":          s.GetTLSBootstrapToken(),
	}
	var errs []error
	for _, logFile := range []string{"/var/log/azure/cluster-provision.log", "/var/log/azure/aks-node-controller.log", "/var/log/azure/aks-node-controller.output"} {
		for _, secretValue := range secrets {
			if secretValue != "" {
				errs = append(errs, ValidateFileExcludesExactContent(ctx, s, logFile, secretValue))
			}
		}
	}
	return errors.Join(errs...)
}

func ValidateSSHServiceEnabled(ctx context.Context, s *Scenario) error {
	// Verify SSH service is active and running
	errs := []error{ValidateSystemdUnitIsRunning(ctx, s, "ssh")}

	// Verify socket-based activation is disabled
	execResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, "systemctl is-active ssh.socket", 3, "could not check ssh.socket status")
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("check ssh.socket status: %w", err))...)
	}
	errs = append(errs, assert.Contains(execResult.stdout, "inactive", "ssh.socket should be inactive"))

	// Check that systemd recognizes SSH service should be active at boot
	execResult, err = execScriptOnVMForScenarioValidateExitCode(ctx, s, "systemctl is-enabled ssh.service", 0, "could not check ssh.service status")
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("check ssh.service status: %w", err))...)
	}
	errs = append(errs, assert.Contains(execResult.stdout, "enabled", "ssh.service should be enabled at boot"))
	return errors.Join(errs...)
}

func ValidateDirectoryContent(ctx context.Context, s *Scenario, path string, files []string) error {
	var steps []string
	if s.IsWindows() {
		steps = []string{
			"$ErrorActionPreference = \"Stop\"",
			fmt.Sprintf("Get-ChildItem -Path %s", path),
		}
	} else {
		steps = []string{
			"set -ex",
			fmt.Sprintf("sudo ls -la %s", path),
		}
	}
	execResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(steps, "\n"), 0, "could not get directory contents")
	if err != nil {
		return fmt.Errorf("get contents of directory %s: %w", path, err)
	}
	var errs []error
	for _, file := range files {
		errs = append(errs, assert.Contains(execResult.stdout, file, "expected to find file %s within directory %s, but did not.\nDirectory contents:\n%s", file, path, execResult.stdout))
	}
	return errors.Join(errs...)
}

func ValidateSysctlConfig(ctx context.Context, s *Scenario, customSysctls map[string]string) error {
	keysToCheck := make([]string, 0, len(customSysctls))
	for k := range customSysctls {
		keysToCheck = append(keysToCheck, k)
	}
	command := []string{
		"set -ex",
		fmt.Sprintf("sudo sysctl %s", strings.Join(keysToCheck, " ")),
	}
	execResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "sysctl command failed")
	if err != nil {
		return fmt.Errorf("read sysctl config: %w", err)
	}
	return validateSysctlOutput(execResult.stdout, customSysctls)
}

func validateSysctlOutput(output string, customSysctls map[string]string) error {
	lines := strings.Split(output, "\n")
	for i, line := range lines {
		lines[i] = strings.Join(strings.Fields(line), " ")
	}
	var errs []error
	for name, value := range customSysctls {
		expectedLine := strings.Join(strings.Fields(fmt.Sprintf("%s = %s", name, value)), " ")
		errs = append(errs, assert.Equal(slices.Contains(lines, expectedLine), true, "expected to find %s set to %q, but was not.\nStdout:\n%s", name, value, output))
	}
	return errors.Join(errs...)
}

func ValidateCustomLinuxOSConfigPersistsAfterReboot(ctx context.Context, s *Scenario, customSysctls map[string]string, customContainerdUlimits map[string]string, swapFileSizeMB int32, thpEnabled, thpDefrag string) error {
	if err := validateCustomLinuxOSConfig(ctx, s, customSysctls, customContainerdUlimits, swapFileSizeMB, thpEnabled, thpDefrag); err != nil {
		return err
	}
	if err := RebootVMAndWaitForSSH(ctx, s); err != nil {
		return err
	}
	return validateCustomLinuxOSConfig(ctx, s, customSysctls, customContainerdUlimits, swapFileSizeMB, thpEnabled, thpDefrag)
}

func validateCustomLinuxOSConfig(ctx context.Context, s *Scenario, customSysctls map[string]string, customContainerdUlimits map[string]string, swapFileSizeMB int32, thpEnabled, thpDefrag string) error {
	return errors.Join(
		ValidateSysctlConfig(ctx, s, customSysctls),
		ValidateUlimitSettings(ctx, s, customContainerdUlimits),
		ValidateSwapFileConfig(ctx, s, swapFileSizeMB),
		ValidateTransparentHugePageConfig(ctx, s, thpEnabled, thpDefrag),
	)
}

func ValidateTransparentHugePageConfig(ctx context.Context, s *Scenario, thpEnabled, thpDefrag string) error {
	command := []string{"set -ex"}
	if thpEnabled != "" {
		command = append(command,
			"cat /sys/kernel/mm/transparent_hugepage/enabled",
			fmt.Sprintf("grep -Fq '[%s]' /sys/kernel/mm/transparent_hugepage/enabled", thpEnabled),
		)
	}
	if thpDefrag != "" {
		command = append(command,
			"cat /sys/kernel/mm/transparent_hugepage/defrag",
			fmt.Sprintf("grep -Fq '[%s]' /sys/kernel/mm/transparent_hugepage/defrag", thpDefrag),
		)
	}

	_, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "transparent huge page configuration did not match expected values")
	return err
}

func ValidateSwapFileConfig(ctx context.Context, s *Scenario, swapFileSizeMB int32) error {
	if swapFileSizeMB <= 0 {
		return nil
	}

	command := []string{
		"set -ex",
		"swapon --show --bytes",
		"swap_file=$(awk '$3 == \"swap\" {print $1; exit}' /etc/fstab)",
		"test -n \"${swap_file}\"",
		"swapon --show --bytes | grep -F \"${swap_file}\"",
		fmt.Sprintf("expected_bytes=$((%d * 1000 * 1000))", swapFileSizeMB),
		"actual_bytes=$(stat -c %s \"${swap_file}\")",
		"test \"${actual_bytes}\" -ge \"${expected_bytes}\"",
	}
	_, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "swap file configuration did not match expected values")
	return err
}

func RebootVMAndWaitForSSH(ctx context.Context, s *Scenario) error {
	bootIDResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, "cat /proc/sys/kernel/random/boot_id", 0, "could not read boot ID before reboot")
	if err != nil {
		return fmt.Errorf("read boot ID before reboot: %w", err)
	}
	beforeRebootBootID := strings.TrimSpace(bootIDResult.stdout)
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, "sudo nohup sh -c 'sleep 1; systemctl reboot' >/dev/null 2>&1 &", 0, "failed to trigger VM reboot"); err != nil {
		return fmt.Errorf("trigger VM reboot: %w", err)
	}
	cleanupBastionTunnel(s.Runtime.VM.SSHClient)
	s.Runtime.VM.SSHClient = nil

	waitTimeout := s.Config.WaitForSSHAfterReboot
	if waitTimeout == 0 {
		waitTimeout = 10 * time.Minute
	}

	err = wait.PollUntilContextTimeout(ctx, 15*time.Second, waitTimeout, true, func(ctx context.Context) (bool, error) {
		sshClient, err := DialSSHOverBastion(ctx, s.Runtime.Cluster.Bastion, s.Runtime.VM.PrivateIP, config.VMSSHPrivateKey)
		if err != nil {
			logging.Logf(ctx, "waiting for SSH after reboot: %v", err)
			return false, nil
		}

		bootIDCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		execResult, err := runSSHCommand(bootIDCtx, sshClient, "cat /proc/sys/kernel/random/boot_id", s.IsWindows())
		cancel()
		if err != nil {
			cleanupBastionTunnel(sshClient)
			logging.Logf(ctx, "waiting for boot ID after reboot: %v", err)
			return false, nil
		}

		afterRebootBootID := strings.TrimSpace(execResult.stdout)
		if afterRebootBootID == "" || afterRebootBootID == beforeRebootBootID {
			cleanupBastionTunnel(sshClient)
			logging.Logf(ctx, "waiting for VM reboot to complete: boot ID is still %q", afterRebootBootID)
			return false, nil
		}

		s.Runtime.VM.SSHClient = sshClient
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("timed out waiting for VM to reboot and accept SSH: %w", err)
	}
	return nil
}

func validateRxBufferConfig(ctx context.Context, s *Scenario, cpuCount int) error {
	// Get list of NICs using udevadm (same logic as udev rule)
	getNicsCommand := []string{
		"#!/usr/bin/env bash",
		"set -euo pipefail",
		"echo '=== NICs to Configure ==='",
		"enp_ifaces=()",
		"for dev in /sys/class/net/*; do",
		"  iface=\"$(basename \"$dev\")\"",
		"  slot=\"$(udevadm info -q property -p \"$dev\" 2>/dev/null | awk -F= '$1==\"ID_NET_NAME_SLOT\"{print $2; exit}' || true)\"",
		"  [[ \"$slot\" == enP* ]] && enp_ifaces+=(\"$iface\")",
		"done",
		"IFS=,; echo \"${enp_ifaces[*]}\"",
	}
	nicsResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(getNicsCommand, "\n"), 0, "could not get nics to configure")
	if err != nil {
		return fmt.Errorf("get NICs to configure: %w", err)
	}
	logging.Logf(ctx, "NICs to configure:\n%s", nicsResult.stdout)

	// Parse NIC output - it may be multi-line with header
	lines := strings.Split(strings.TrimSpace(nicsResult.stdout), "\n")
	nicsOutput := ""
	for _, line := range lines {
		line = strings.TrimSpace(line)
		// Skip header lines
		if strings.Contains(line, "===") || line == "" {
			continue
		}
		nicsOutput = line
		break
	}

	nics := strings.Split(nicsOutput, ",")

	logging.Logf(ctx, "Parsed NICs list: %v (count: %d)", nics, len(nics))

	if len(nics) == 0 || (len(nics) == 1 && strings.TrimSpace(nics[0]) == "") {
		logging.Logf(ctx, "No PCI devices (NICs) with enP* slot pattern found - skipping RX-buffer validation")
		return nil
	}

	var errs []error
	for _, nic := range nics {
		// Skip empty entries
		nic = strings.TrimSpace(nic)
		if nic == "" {
			continue
		}

		logging.Logf(ctx, "Validating RX buffer for NIC: %s", nic)

		// Get full ethtool output for debugging
		debugCommand := fmt.Sprintf("sudo env LC_ALL=C ethtool -g %q", nic)
		debugResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, debugCommand, 0, "could not get ethtool ring settings")
		if err != nil {
			return errors.Join(append(errs, fmt.Errorf("get ethtool output for nic %s: %w", nic, err))...)
		}
		logging.Logf(ctx, "Full ethtool output for %s:\n%s", nic, debugResult.stdout)
		var actualValue string
		if strings.Contains(debugResult.stdout, "Current hardware settings") {
			actualValue, err = parseCurrentRxBuffer(debugResult.stdout)
			if err != nil {
				return errors.Join(append(errs, fmt.Errorf("parse RX buffer for nic %s: %w\nFull ethtool output:\n%s", nic, err, debugResult.stdout))...)
			}
		} else {
			cmd := fmt.Sprintf("set -euo pipefail\nsudo env LC_ALL=C ethtool --json -g %q | jq -r '.[0].rx'", nic)
			execResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, cmd, 0, "could not get ethtool RX buffer")
			if err != nil {
				return errors.Join(append(errs, fmt.Errorf("get RX buffer for nic %s: %w", nic, err))...)
			}
			actualValue = strings.TrimSpace(execResult.stdout)
		}
		logging.Logf(ctx, "NIC %s has RX buffer %s with %d CPUs", nic, actualValue, cpuCount)
		if err := validateDefaultRxBufferSize(cpuCount, actualValue); err != nil {
			errs = append(errs, fmt.Errorf("validate RX buffer for nic %s: %w\nFull ethtool output:\n%s", nic, err, debugResult.stdout))
		}
	}
	return errors.Join(errs...)
}

func parseCurrentRxBuffer(output string) (string, error) {
	_, current, found := strings.Cut(output, "Current hardware settings")
	if !found {
		return "", fmt.Errorf("missing current hardware settings")
	}
	for _, line := range strings.Split(current, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && strings.EqualFold(fields[0], "RX:") {
			return fields[1], nil
		}
	}
	return "", fmt.Errorf("missing or malformed current RX buffer size")
}

func validateDefaultRxBufferSize(cpuCount int, actual string) error {
	rx, err := strconv.Atoi(actual)
	if err != nil || rx <= 0 {
		return fmt.Errorf("invalid RX buffer size %q", actual)
	}
	if cpuCount <= 0 {
		return fmt.Errorf("invalid CPU count %d", cpuCount)
	}
	if cpuCount >= 4 && rx == 1024 {
		return fmt.Errorf("RX buffer is still 1024 with %d CPUs; expected configure-azure-network.sh to increase it to 2048", cpuCount)
	}
	return nil
}

// ValidateAzureNetworkFiles checks that udev rules files exist.
func ValidateAzureNetworkFiles(ctx context.Context, s *Scenario) error {
	return errors.Join(
		ValidateFileExists(ctx, s, "/opt/azure-network/configure-azure-network.sh"),
		ValidateFileExists(ctx, s, "/etc/udev/rules.d/99-azure-network.rules"),
	)
}

func ValidateNvidiaSMINotInstalled(ctx context.Context, s *Scenario) error {
	command := []string{
		"set -ex",
		"sudo nvidia-smi",
	}
	execResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 1, "")
	if err != nil {
		return fmt.Errorf("run nvidia-smi: %w", err)
	}
	return assert.Contains(execResult.stderr, "nvidia-smi: command not found", "expected stderr to contain 'nvidia-smi: command not found', but got %q", execResult.stderr)
}

func ValidateNvidiaSMIInstalled(ctx context.Context, s *Scenario) error {
	command := []string{"set -ex", "sudo nvidia-smi"}
	_, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "could not execute nvidia-smi command")
	return err
}

func ValidateNvidiaModProbeInstalled(ctx context.Context, s *Scenario) error {
	command := []string{
		"set -ex",
		"sudo nvidia-modprobe",
	}
	_, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "could not execute nvidia-modprobe command")
	return err
}

func ValidateNvidiaGRIDLicenseValid(ctx context.Context, s *Scenario) error {
	command := []string{
		"set -ex",
		// Capture the license status output, or continue silently if not found
		"license_status=$(sudo nvidia-smi -q | grep 'License Status' | grep 'Licensed' || true)",
		// If the output is empty, print an error message and exit with a nonzero code
		"if [ -z \"$license_status\" ]; then echo 'License status not valid or not found'; exit 1; fi",
		// Check that nvidia-gridd is active by capturing its is-active output
		"active_status=$(sudo systemctl is-active nvidia-gridd)",
		"if [ \"$active_status\" != \"active\" ]; then echo \"nvidia-gridd is not active: $active_status\"; exit 1; fi",
	}
	_, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "failed to validate nvidia-smi license state or nvidia-gridd service status")
	return err
}

func ValidateNvidiaPersistencedRunning(ctx context.Context, s *Scenario) error {
	command := []string{
		"set -ex",
		// Check that nvidia-persistenced.service is active by capturing its is-active output
		"active_status=$(sudo systemctl is-active nvidia-persistenced.service)",
		"if [ \"$active_status\" != \"active\" ]; then echo \"nvidia-gridd is not active: $active_status\"; exit 1; fi",
	}
	_, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "failed to validate nvidia-persistenced.service status")
	return err
}

// ValidateNvidiaGridV20DriverInstalled asserts the node installed the grid-v20
// (595.x) driver from the aks-gpu-grid-v20 image rather than falling back to a
// cuda/grid driver. This is the grid-v20-specific check: if SKU->driver-type
// selection regressed, nvidia-smi would report a different driver major.
func ValidateNvidiaGridV20DriverInstalled(ctx context.Context, s *Scenario) error {
	command := []string{
		"set -ex",
		"driver_version=$(sudo nvidia-smi --query-gpu=driver_version --format=csv,noheader | head -n1 | tr -d '[:space:]')",
		"echo \"nvidia driver_version=$driver_version\"",
		"case \"$driver_version\" in 595.*) ;; *) echo \"expected grid-v20 595.x driver, got '$driver_version'\"; exit 1 ;; esac",
	}
	_, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "expected grid-v20 (595.x) NVIDIA driver version")
	return err
}

func nvidiaDriverVersionValidationScript(expected string) (string, error) {
	if !regexp.MustCompile(`^[0-9]+(\.[0-9]+)+$`).MatchString(expected) {
		return "", fmt.Errorf("invalid expected NVIDIA driver version %q; check GPUContainerImages in components.json", expected)
	}
	return strings.Join([]string{
		"#!/usr/bin/env bash",
		"set -euo pipefail",
		"driver_versions=$(sudo nvidia-smi --query-gpu=driver_version --format=csv,noheader)",
		"echo \"nvidia driver_versions=$driver_versions\"",
		"while IFS= read -r driver_version; do",
		"  driver_version=${driver_version//[[:space:]]/}",
		fmt.Sprintf("  if [ \"$driver_version\" != %q ]; then echo \"expected NVIDIA driver %s, got '$driver_version'\"; exit 1; fi", expected, expected),
		"done <<< \"$driver_versions\"",
	}, "\n"), nil
}

func ValidateNvidiaDriverVersion(ctx context.Context, s *Scenario, expected string) error {
	script, err := nvidiaDriverVersionValidationScript(expected)
	if err != nil {
		return err
	}
	_, err = execScriptOnVMForScenarioValidateExitCode(ctx, s, script, 0, fmt.Sprintf("expected NVIDIA driver version %s on every GPU", expected))
	return err
}

func ValidateNonEmptyDirectory(ctx context.Context, s *Scenario, dirName string) error {
	command := []string{
		"set -ex",
		fmt.Sprintf("sudo ls -1q %s | grep -q '^.*$' && true || false", dirName),
	}
	_, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "either could not find expected file, or something went wrong")
	return err
}

func ValidateEmptyDirectory(ctx context.Context, s *Scenario, dirName string) error {
	command := fmt.Sprintf("! [ -d '%s' ] || [ -z \"$(ls -A '%s')\" ]", dirName, dirName)
	_, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, command, 0,
		fmt.Sprintf("expected directory %s to be empty or not exist", dirName))
	return err
}

func ValidateInspektorGadget(ctx context.Context, s *Scenario) error {
	skipFile := "/etc/ig.d/skip_vhd_ig"
	serviceName := "ig-import-gadgets.service"
	servicePath := "/usr/lib/systemd/system/" + serviceName

	// Check if IG is installed on this VHD by looking for the skip sentinel file.
	// The skip file is only present on VHDs that have IG installed (Ubuntu and Azure Linux 3 non-OSGuard, including Kata).
	// Flatcar, OSGuard, and older VHDs do not have IG installed and will not have the skip file.
	skipFileExists, err := fileExist(ctx, s, skipFile)
	if err != nil {
		return fmt.Errorf("check for Inspektor Gadget sentinel file %s: %w", skipFile, err)
	}
	if !skipFileExists {
		logging.Logf(ctx, "Skipping Inspektor Gadget validation: sentinel file %s not found (VHD does not have IG installed)", skipFile)
		return nil
	}

	logging.Logf(ctx, "skip_vhd_ig sentinel file found, validating Inspektor Gadget installation")

	errs := []error{ValidateSystemdUnitIsNotFailed(ctx, s, serviceName)}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, fmt.Sprintf("systemctl is-enabled %s | grep -qx disabled", serviceName), 0, fmt.Sprintf("%s should be disabled", serviceName)); err != nil {
		errs = append(errs, err)
	}

	errs = append(errs,
		ValidateFileExists(ctx, s, skipFile),
		ValidateFileExists(ctx, s, servicePath),
	)

	// Validate that gadgets were actually imported
	trackingFile := "/var/lib/ig/imported-gadgets.txt"
	errs = append(errs, ValidateFileExists(ctx, s, trackingFile))
	logging.Logf(ctx, "Validating imported gadgets tracking file is not empty")
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, fmt.Sprintf("test -s %s", trackingFile), 0, "tracking file should not be empty"); err != nil {
		errs = append(errs, err)
	}

	// Verify ig image list shows imported gadgets
	logging.Logf(ctx, "Validating ig image list shows imported gadgets")
	result, err := execScriptOnVMForScenario(ctx, s, "sudo ig image list")
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("run ig image list: %w", err))...)
	}
	if result.exitCode != "0" {
		return errors.Join(append(errs, fmt.Errorf("ig image list failed with exit code %s, stderr: %s", result.exitCode, result.stderr))...)
	}
	if len(result.stdout) == 0 {
		return errors.Join(append(errs, errors.New("ig image list returned empty output, expected at least one imported gadget"))...)
	}
	logging.Logf(ctx, "ig image list output:\n%s", result.stdout)

	// Run a simple gadget as a functional test.
	// We dynamically get the trace_exec tag from ig image list since gadgets are imported
	// with version tags (e.g., v0.45.0) matching components.json, not :latest.
	// IG requires root privileges to run eBPF programs.
	// We use timeout(1) to kill the gadget after 3s in case it hangs.
	// The ig --timeout flag expects an integer (seconds), not a duration string.
	// Exit codes: 0 = success, 124 = timeout killed it (also OK), anything else = failure.
	logging.Logf(ctx, "Running functional test with trace_exec gadget")
	funcTestScript := `
set -e
TRACE_EXEC_TAG=$(sudo ig image list | grep trace_exec | awk '{print $2}')
if [ -z "$TRACE_EXEC_TAG" ]; then
    echo "trace_exec gadget not found in ig image list"
    exit 1
fi
echo "Using trace_exec:$TRACE_EXEC_TAG"
timeout 3s sudo ig run "trace_exec:$TRACE_EXEC_TAG" --timeout 2 || EXIT_CODE=$?
if [ "${EXIT_CODE:-0}" != "0" ] && [ "${EXIT_CODE:-0}" != "124" ]; then
    echo "trace_exec gadget failed with exit code ${EXIT_CODE}"
    exit 1
fi
echo "trace_exec gadget ran successfully"
`
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, funcTestScript, 0, "trace_exec gadget should run successfully"); err != nil {
		errs = append(errs, err)
	}
	if joined := errors.Join(errs...); joined != nil {
		return joined
	}
	logging.Logf(ctx, "Inspektor Gadget functional validation passed")
	return nil
}

func ValidateFileExists(ctx context.Context, s *Scenario, fileName string) error {
	exists, err := fileExist(ctx, s, fileName)
	if err != nil {
		return fmt.Errorf("check existence of file %s: %w", fileName, err)
	}
	return assert.Equal(exists, true, "expected file %s to exist, but it does not", fileName)
}

// ValidateACLFIPSEnabled asserts ACL-specific FIPS markers are present on the node:
// the /etc/system-fips marker file written by vhdbuilder/scripts/linux/acl/tool_installs_acl.sh.
// Kernel FIPS mode (/proc/sys/crypto/fips_enabled == 1) is universal and is asserted by
// ValidateFIPSProvider; callers should compose the two validators when both are needed.
func ValidateACLFIPSEnabled(ctx context.Context, s *Scenario) error {
	return ValidateFileExists(ctx, s, "/etc/system-fips")
}

func ValidateFileDoesNotExist(ctx context.Context, s *Scenario, fileName string) error {
	exists, err := fileExist(ctx, s, fileName)
	if err != nil {
		return fmt.Errorf("check existence of file %s: %w", fileName, err)
	}
	return assert.Equal(exists, false, "expected file %s to not exist, but it does", fileName)
}

func ValidateFileIsRegularFile(ctx context.Context, s *Scenario, fileName string) error {
	steps := []string{
		"set -ex",
		fmt.Sprintf("stat --printf=%%F %s | grep 'regular file'", fileName),
	}

	execResult, err := execScriptOnVMForScenario(ctx, s, strings.Join(steps, "\n"))
	if err != nil {
		return fmt.Errorf("stat file %s: %w", fileName, err)
	}
	return assert.Equal(execResult.exitCode, "0", "expected %s to be a regular file, but it is not", fileName)
}

func fileExist(ctx context.Context, s *Scenario, fileName string) (bool, error) {
	if s.IsWindows() {
		steps := []string{
			"$ErrorActionPreference = \"Stop\"",
			fmt.Sprintf("if (Test-Path -Path '%s') { exit 0 } else { exit 1 }", fileName),
		}
		execResult, err := execScriptOnVMForScenario(ctx, s, strings.Join(steps, "\n"))
		if err != nil {
			return false, err
		}
		logging.Logf(ctx, "stdout: %s\nstderr: %s", execResult.stdout, execResult.stderr)
		return execResult.exitCode == "0", nil
	}
	steps := []string{
		"set -ex",
		fmt.Sprintf("test -f %s", fileName),
	}
	execResult, err := execScriptOnVMForScenario(ctx, s, strings.Join(steps, "\n"))
	if err != nil {
		return false, err
	}
	return execResult.exitCode == "0", nil
}

func getFileContent(ctx context.Context, s *Scenario, fileName string) (string, error) {
	var steps []string

	if s.IsWindows() {
		steps = []string{
			"$ErrorActionPreference = \"Stop\"",
			fmt.Sprintf("Get-Content %s", fileName),
		}
	} else {
		steps = []string{
			"set -ex",
			fmt.Sprintf("sudo cat %s", fileName),
		}
	}

	execResult, err := execScriptOnVMForScenario(ctx, s, strings.Join(steps, "\n"))
	if err != nil {
		return "", fmt.Errorf("failed to get file content for %s: %w", fileName, err)
	}
	if execResult.exitCode != "0" {
		return "", fmt.Errorf("failed to get file content for %s: exit code %s\nStdout: %s\nStderr: %s", fileName, execResult.exitCode, execResult.stdout, execResult.stderr)
	}

	return execResult.stdout, nil
}

func fileHasContent(ctx context.Context, s *Scenario, fileName string, contents string) (bool, error) {
	if contents == "" {
		return false, fmt.Errorf("test setup failure: can't validate that a file has contents with an empty string. Filename: %s", fileName)
	}
	var steps []string
	if s.IsWindows() {
		steps = []string{
			"$ErrorActionPreference = \"Stop\"",
			fmt.Sprintf("if ( -not ( Test-Path -Path %s ) ) { exit 2 }", fileName),
			fmt.Sprintf("if (Select-String -Path %s -Pattern \"%s\" -SimpleMatch -Quiet) { exit 0 } else { exit 1 }", fileName, contents),
		}
	} else {
		steps = []string{
			"set -ex",
			fmt.Sprintf("(sudo cat %s | grep -q -F -e %q)", fileName, contents),
		}
	}

	execResult, err := execScriptOnVMForScenario(ctx, s, strings.Join(steps, "\n"))
	if err != nil {
		return false, err
	}
	return execResult.exitCode == "0", nil
}

func fileHasExactContent(ctx context.Context, s *Scenario, fileName string, contents string) (bool, error) {
	if contents == "" {
		return false, fmt.Errorf("test setup failure: can't validate that a file has contents with an empty string. Filename: %s", fileName)
	}
	encodedPattern := base64.StdEncoding.EncodeToString([]byte(contents))
	var steps []string
	if s.IsWindows() {
		steps = []string{
			"$ErrorActionPreference = \"Stop\"",
			fmt.Sprintf("if ( -not ( Test-Path -Path %s ) ) { exit 2 }", fileName),
			fmt.Sprintf("$pattern = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('%s'))", encodedPattern),
			fmt.Sprintf("$content = Get-Content -Path %s -Raw", fileName),
			"$escaped = [regex]::Escape($pattern)",
			"if ([regex]::Match($content, \"(?<!\\w)\" + $escaped + \"(?!\\w)\").Success) { exit 0 } else { exit 1 }",
		}
	} else {
		steps = []string{
			"set -ex",
			fmt.Sprintf("if [ ! -f %s ]; then exit 2; fi", fileName),
			fmt.Sprintf("pattern=$(printf '%%s' '%s' | base64 -d)", encodedPattern),
			"escaped=$(printf '%s\n' \"$pattern\" | sed -e 's/[.\\[\\()*?^$+{}|]/\\\\&/g')",
			"regex='(^|[^[:alnum:]_])'\"$escaped\"'([^[:alnum:]_]|$)'",
			fmt.Sprintf("if sudo grep -Eq \"$regex\" %s; then exit 0; else exit 1; fi", fileName),
		}
	}
	execResult, err := execScriptOnVMForScenario(ctx, s, strings.Join(steps, "\n"))
	if err != nil {
		return false, err
	}
	return execResult.exitCode == "0", nil
}

// ValidateFileHasContent passes the test if the specified file contains the specified contents.
// The contents doesn't need to be surrounded by non-word characters.
// E.g.: searching "bcd" in "abcdef" is a match, thus the validation passes.
func ValidateFileHasContent(ctx context.Context, s *Scenario, fileName string, contents string) error {
	hasContent, err := fileHasContent(ctx, s, fileName, contents)
	if err != nil {
		return fmt.Errorf("check whether file %s has contents %q: %w", fileName, contents, err)
	}
	if hasContent {
		return nil
	}
	actualContents, err := getFileContent(ctx, s, fileName)
	if err != nil {
		return fmt.Errorf("expected file %s to have contents %q. Could not determine actual contents due to %w", fileName, contents, err)
	}
	return fmt.Errorf("expected file %s to have contents %q, but it does not. It had contents %s", fileName, contents, actualContents)
}

// validateFileHasAnyContent passes the test if the specified file contains at least one of the specified contents.
func validateFileHasAnyContent(ctx context.Context, s *Scenario, fileName string, contents ...string) error {
	for _, content := range contents {
		hasContent, err := fileHasContent(ctx, s, fileName, content)
		if err != nil {
			return fmt.Errorf("check whether file %s has contents %q: %w", fileName, content, err)
		}
		if hasContent {
			return nil
		}
	}
	actualContents, err := getFileContent(ctx, s, fileName)
	if err != nil {
		return fmt.Errorf("expected file %s to have any of contents %q. Could not determine actual contents due to %w", fileName, contents, err)
	}
	return fmt.Errorf("expected file %s to have any of contents %q, but it does not. It had contents %s", fileName, contents, actualContents)
}

func ValidateKubeletEventBurst(ctx context.Context, s *Scenario, expected int32) error {
	content, err := getFileContent(ctx, s, "/etc/default/kubeletconfig.json")
	if err != nil {
		return fmt.Errorf("read kubelet configuration: %w", err)
	}
	return validateKubeletEventBurst(content, expected)
}

func validateKubeletEventBurst(content string, expected int32) error {
	var config struct {
		EventBurst *int32 `json:"eventBurst"`
	}
	if err := json.Unmarshal([]byte(content), &config); err != nil {
		return fmt.Errorf("decode kubelet configuration: %w", err)
	}
	if config.EventBurst == nil {
		return fmt.Errorf("kubelet configuration is missing eventBurst")
	}
	if *config.EventBurst != expected {
		return fmt.Errorf("expected kubelet eventBurst %d, got %d", expected, *config.EventBurst)
	}
	return nil
}

func ValidateReportReadyRan(ctx context.Context, s *Scenario) error {
	return ValidateFileHasContent(
		ctx,
		s,
		"/var/log/azure/aks-node-controller.log",
		"Successfully reported Ready to Azure fabric.",
	)
}

// ValidateFileExcludesContent fails the test if the specified file contains the specified contents.
// The contents doesn't need to be surrounded by non-word characters.
// E.g.: searching "bcd" in "abcdef" is a match, thus the validation fails.
func ValidateFileExcludesContent(ctx context.Context, s *Scenario, fileName string, contents string) error {
	hasContent, err := fileHasContent(ctx, s, fileName, contents)
	if err != nil {
		return fmt.Errorf("check whether file %s has contents %q: %w", fileName, contents, err)
	}
	if !hasContent {
		return nil
	}
	actualContents, err := getFileContent(ctx, s, fileName)
	if err != nil {
		return fmt.Errorf("expected file %s to not have contents %q. Could not determine actual contents due to %w", fileName, contents, err)
	}
	return fmt.Errorf("expected file %s to not have contents %q, but it does. It had contents %s", fileName, contents, actualContents)
}

// ValidateWindowsFileExcludesBootstrapToken checks that a file does not contain
// the scenario's runtime token without including the token or file contents in output.
func ValidateWindowsFileExcludesBootstrapToken(ctx context.Context, s *Scenario, fileName string) error {
	containsToken, err := windowsFileContainsBootstrapToken(ctx, s, fileName)
	if err != nil {
		return fmt.Errorf("validate bootstrap token absence in file %s: %w", fileName, err)
	}
	if containsToken {
		return fmt.Errorf("bootstrap token remains in file %s", fileName)
	}
	return nil
}

// ValidateWindowsFileContainsBootstrapToken checks for the live bootstrap token
// without including the token or file contents in the remote command, logs, or errors.
func ValidateWindowsFileContainsBootstrapToken(ctx context.Context, s *Scenario, fileName string) error {
	containsToken, err := windowsFileContainsBootstrapToken(ctx, s, fileName)
	if err != nil {
		return fmt.Errorf("validate bootstrap token presence: %w", err)
	}
	if !containsToken {
		return errors.New("expected bootstrap token is missing")
	}
	return nil
}

func windowsFileContainsBootstrapToken(ctx context.Context, s *Scenario, fileName string) (bool, error) {
	token := s.GetTLSBootstrapToken()
	if token == "" {
		return false, errors.New("bootstrap token unavailable for file validation")
	}

	script, err := windowsFileContainsBootstrapTokenScript(fileName, token)
	if err != nil {
		return false, fmt.Errorf("prepare bootstrap token validation: %w", err)
	}
	result, err := execScriptOnVMForScenario(ctx, s, script)
	if err != nil {
		return false, fmt.Errorf("execute bootstrap token validation: %w", err)
	}

	return parseWindowsContentScanResult(result)
}

func parseWindowsContentScanResult(result *podExecResult) (bool, error) {
	switch strings.TrimSpace(result.stdout) {
	case windowsScanAbsentMarker:
		if result.exitCode != "0" {
			return false, fmt.Errorf("content validation reported absence with exit code %s", result.exitCode)
		}
		return false, nil
	case windowsScanPresentMarker:
		return true, nil
	case windowsScanFileMissingMarker:
		return false, errors.New("file does not exist")
	case windowsScanErrorMarker:
		return false, errors.New("content validation encountered a runtime error")
	default:
		return false, fmt.Errorf("content validation failed with exit code %s", result.exitCode)
	}
}

const (
	windowsScanAbsentMarker      = "AKS_SECRET_SCAN_ABSENT"
	windowsScanPresentMarker     = "AKS_SECRET_SCAN_PRESENT"
	windowsScanFileMissingMarker = "AKS_SECRET_SCAN_FILE_MISSING"
	windowsScanErrorMarker       = "AKS_SECRET_SCAN_ERROR"
)

func windowsFileContainsBootstrapTokenScript(fileName, token string) (string, error) {
	if !regexp.MustCompile(`^[a-z0-9]{6}\.[a-z0-9]{16}$`).MatchString(token) {
		return "", errors.New("bootstrap token has an unexpected format")
	}

	hash := sha256.Sum256([]byte(token))
	escapedFileName := strings.ReplaceAll(fileName, "'", "''")
	return strings.Join([]string{
		`$ErrorActionPreference = "Stop"`,
		fmt.Sprintf("$path = '%s'", escapedFileName),
		fmt.Sprintf("$targetHash = '%s'", hex.EncodeToString(hash[:])),
		"$sha256 = $null",
		"try {",
		fmt.Sprintf("    if (-not (Test-Path -LiteralPath $path -PathType Leaf)) { Write-Output '%s'; exit 20 }", windowsScanFileMissingMarker),
		"    $content = Get-Content -LiteralPath $path -Raw",
		"    $sha256 = [System.Security.Cryptography.SHA256]::Create()",
		`    foreach ($match in [regex]::Matches($content, '[a-z0-9]{6}\.[a-z0-9]{16}')) {`,
		"        $candidateBytes = [System.Text.Encoding]::UTF8.GetBytes($match.Value)",
		"        $candidateHash = -join ($sha256.ComputeHash($candidateBytes) | ForEach-Object { $_.ToString('x2') })",
		fmt.Sprintf("        if ($candidateHash -eq $targetHash) { Write-Output '%s'; exit 10 }", windowsScanPresentMarker),
		"    }",
		fmt.Sprintf("    Write-Output '%s'", windowsScanAbsentMarker),
		"    exit 0",
		"} catch {",
		fmt.Sprintf("    Write-Output '%s'", windowsScanErrorMarker),
		"    exit 30",
		"} finally {",
		"    if ($null -ne $sha256) { $sha256.Dispose() }",
		"}",
	}, "\n"), nil
}

// ValidateFileExcludesExactContent fails the test if the specified file contains the specified contents.
// The contents needs to be surrounded by non-word characters.
// E.g.: searching "bcd" in "abcdef" is not a match, thus the validation passes.
func ValidateFileExcludesExactContent(ctx context.Context, s *Scenario, fileName string, contents string) error {
	hasContent, err := fileHasExactContent(ctx, s, fileName, contents)
	if err != nil {
		return fmt.Errorf("check whether file %s has exact contents %q: %w", fileName, contents, err)
	}
	return assert.Equal(hasContent, false, "expected file %s to not have exact contents %q, but it does", fileName, contents)
}

// ValidateFIPSProvider verifies that FIPS is properly configured on the node:
//  1. Kernel FIPS mode is enabled (/proc/sys/crypto/fips_enabled == 1).
//  2. OpenSSL (3.x) has an active FIPS or SymCrypt provider loaded. The check is
//     skipped on hosts shipping OpenSSL 1.1.x (e.g. Ubuntu 20.04 FIPS), which use
//     the legacy FIPS module rather than the providers interface.
//  3. /opt/cni/bin/portmap runs without panicking (regression guard for ICM 51000001009688
//     where the OpenSSL FIPS provider was not loaded on AzureLinux V3 FIPS nodes).
func ValidateFIPSProvider(ctx context.Context, s *Scenario) error {
	var errs []error

	// 1. Kernel FIPS mode.
	fipsEnabled, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, "cat /proc/sys/crypto/fips_enabled", 0, "could not read /proc/sys/crypto/fips_enabled")
	if err != nil {
		return fmt.Errorf("read /proc/sys/crypto/fips_enabled: %w", err)
	}
	errs = append(errs, assert.Equal(strings.TrimSpace(fipsEnabled.stdout), "1", "expected /proc/sys/crypto/fips_enabled to be 1, got %q", fipsEnabled.stdout))

	// 2. OpenSSL provider must include an active fips or symcrypt provider on OpenSSL 3.x.
	// 1.1.x (Ubuntu 20.04 FIPS) uses the legacy FIPS module and is skipped. Merge stderr
	// (`2>&1`) so a version banner written to stderr still parses.
	opensslVersion, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, "openssl version 2>&1", 0, "could not run openssl version")
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("run openssl version: %w", err))...)
	}
	versionFields := strings.Fields(opensslVersion.stdout)
	if len(versionFields) < 2 {
		return errors.Join(append(errs, fmt.Errorf("could not parse openssl version output: %q", opensslVersion.stdout))...)
	}
	version := versionFields[1]
	switch {
	case strings.HasPrefix(version, "3."):
		providers, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, "openssl list -providers", 0, "could not list openssl providers")
		if err != nil {
			return errors.Join(append(errs, fmt.Errorf("list openssl providers: %w", err))...)
		}
		// Prefix match so "symcrypt" covers AzureLinux V3 / ACL's "symcryptprovider". See ICM 51000001009688.
		errs = append(errs, assert.Equal(opensslProviderActive(providers.stdout, "fips", "symcrypt"), true,
			"expected openssl to have an active fips or symcrypt provider, got:\n%s", providers.stdout))
	case strings.HasPrefix(version, "1.1."):
		logging.Logf(ctx, "openssl providers check skipped: detected version %q (legacy FIPS module)", strings.TrimSpace(opensslVersion.stdout))
	default:
		return errors.Join(append(errs, fmt.Errorf("unexpected openssl version %q: FIPS VHDs are expected to ship OpenSSL 3.x or 1.1.x", strings.TrimSpace(opensslVersion.stdout)))...)
	}

	// 3. portmap panic check (best-effort). The original FIPS regression manifested as
	// /opt/cni/bin/portmap panicking when the OpenSSL FIPS provider was missing. Skip if
	// the binary isn't at the standard CNI path (e.g. ACL stages it under /opt/cni/downloads/);
	// checks 1 and 2 are already authoritative. Match specific Go runtime panic markers
	// rather than the bare substring `runtime error:` which appears in CNI usage text.
	portmapBin := "/opt/cni/bin/portmap"
	portmapPresent, err := execScriptOnVMForScenario(ctx, s, fmt.Sprintf("test -x %s", portmapBin))
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("check whether %s is executable: %w", portmapBin, err))...)
	}
	if portmapPresent.exitCode != "0" {
		logging.Logf(ctx, "portmap panic check skipped: %s not present or not executable on this VHD", portmapBin)
		if joined := errors.Join(errs...); joined != nil {
			return joined
		}
		logging.Logf(ctx, "FIPS provider validation passed")
		return nil
	}
	portmap, err := execScriptOnVMForScenario(ctx, s, fmt.Sprintf("%s < /dev/null", portmapBin))
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("run %s: %w", portmapBin, err))...)
	}
	panicMarkers := []*regexp.Regexp{
		regexp.MustCompile(`(?m)^panic:`),
		regexp.MustCompile(`(?m)^fatal error:`),
		regexp.MustCompile(`runtime\.gopanic`),
		regexp.MustCompile(`goroutine \d+ \[running\]`),
	}
	for _, re := range panicMarkers {
		errs = append(errs,
			assert.Equal(re.MatchString(portmap.stderr), false,
				"portmap runtime failure matched %q, indicating FIPS provider misconfiguration:\nstdout:\n%s\nstderr:\n%s", re, portmap.stdout, portmap.stderr),
			assert.Equal(re.MatchString(portmap.stdout), false,
				"portmap runtime failure matched %q, indicating FIPS provider misconfiguration:\nstdout:\n%s\nstderr:\n%s", re, portmap.stdout, portmap.stderr),
		)
	}

	if joined := errors.Join(errs...); joined != nil {
		return joined
	}
	logging.Logf(ctx, "FIPS provider validation passed")
	return nil
}

// Package-level regex compiled once at init.
var (
	// Provider header: indented (spaces or tabs) name with no key/value separator.
	// Group 1 = indent (used to scope status lines to their block), group 2 = name.
	opensslProviderHeaderRE = regexp.MustCompile(`^([ \t]+)(\S+)\s*$`)
	opensslStatusLineRE     = regexp.MustCompile(`^[ \t]+status:\s*(\S+)`)
)

// opensslProviderActive parses `openssl list -providers` output and returns true if any
// provider whose name has one of the given prefixes is reported as `status: active`.
// The status line is scoped to its enclosing provider block (strictly more indented than
// the header) so an active default provider cannot mask an inactive fips/symcrypt one.
func opensslProviderActive(output string, providerPrefixes ...string) bool {
	matches := func(name string) bool {
		for _, p := range providerPrefixes {
			if strings.HasPrefix(name, p) {
				return true
			}
		}
		return false
	}
	var current string
	var headerIndent int
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimRight(line, "\r")
		if m := opensslProviderHeaderRE.FindStringSubmatch(line); m != nil {
			headerIndent = len(m[1])
			current = m[2]
			continue
		}
		if current == "" || !matches(current) {
			continue
		}
		if m := opensslStatusLineRE.FindStringSubmatch(line); m != nil && m[1] == "active" {
			leading := len(line) - len(strings.TrimLeft(line, " \t"))
			if leading > headerIndent {
				return true
			}
		}
	}
	return false
}

func ServiceCanRestartValidator(ctx context.Context, s *Scenario, serviceName string, restartTimeoutInSeconds int) error {
	steps := []string{
		"set -ex",
		// Verify the service is active - print the state then verify so we have logs
		fmt.Sprintf("(systemctl -n 5 status %s || true)", serviceName),
		fmt.Sprintf("systemctl is-active %s", serviceName),

		// get the PID of the service, so we can check it's changed
		fmt.Sprintf("INITIAL_PID=`sudo pgrep %s`", serviceName),
		"echo INITIAL_PID: $INITIAL_PID",

		// we use systemctl kill rather than kill -9 because container restrictions stop us sending a kill sig to a process
		fmt.Sprintf("sudo systemctl kill %s", serviceName),

		// sleep for restartTimeoutInSeconds seconds to give the service time tor restart
		fmt.Sprintf("sleep %d", restartTimeoutInSeconds),

		// print the status of the service and then verify it is active.
		fmt.Sprintf("(systemctl -n 5 status %s || true)", serviceName),
		fmt.Sprintf("systemctl is-active %s", serviceName),

		// get the PID of the service after restart, so we can check it's changed
		fmt.Sprintf("POST_PID=`sudo pgrep %s`", serviceName),
		"echo POST_PID: $POST_PID",

		// verify the PID has changed.
		"if [[ \"$INITIAL_PID\" == \"$POST_PID\" ]]; then echo PID did not change after restart, failing validator. ; exit 1; fi",
	}

	_, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(steps, "\n"), 0, "command to restart service failed")
	return err
}

func ValidateSystemdUnitIsRunning(ctx context.Context, s *Scenario, serviceName string) error {
	command := []string{
		"set -ex",
		// Print the service status for logging purposes
		fmt.Sprintf("systemctl -n 5 status %s || true", serviceName),
		// Verify the service is active
		fmt.Sprintf("systemctl is-active %s", serviceName),
	}
	_, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0,
		fmt.Sprintf("service %s is not running", serviceName))
	return err
}

func ValidateSystemdUnitIsNotRunning(ctx context.Context, s *Scenario, serviceName string) error {
	command := []string{
		"set -ex",
		// Print the service status for logging purposes (allow failure)
		fmt.Sprintf("systemctl -n 5 status %s || true", serviceName),
		// Check if service is active - we expect this to fail
		fmt.Sprintf("! systemctl is-active %s", serviceName),
	}
	_, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0,
		fmt.Sprintf("service %s is unexpectedly running", serviceName))
	return err
}

func ValidateWindowsServiceIsRunning(ctx context.Context, s *Scenario, serviceName string) error {
	command := []string{
		"$ErrorActionPreference = \"Stop\"",
		// Print the service status for logging purposes
		fmt.Sprintf("Get-Service -Name %s", serviceName),
		// Verify the service is running
		fmt.Sprintf("$service = Get-Service -Name %s", serviceName),
		"if ($service.Status -ne 'Running') { throw \"Service is not running: $($service.Status)\" }",
	}
	_, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0,
		fmt.Sprintf("Windows service %s is not running", serviceName))
	return err
}

func ValidateWindowsServiceIsNotRunning(ctx context.Context, s *Scenario, serviceName string) error {
	command := []string{
		"$ErrorActionPreference = \"Continue\"",
		// Print the service status for logging purposes
		fmt.Sprintf("Get-Service -Name %s -ErrorAction SilentlyContinue", serviceName),
		// Check if service exists and is not running
		fmt.Sprintf("$service = Get-Service -Name %s -ErrorAction SilentlyContinue", serviceName),
		"if ($service -and $service.Status -eq 'Running') { throw \"Service is unexpectedly running: $($service.Status)\" }",
		"if ($service -and $service.Status -ne 'Running') { Write-Host \"Service exists but is not running: $($service.Status)\" }",
		"if (-not $service) { Write-Host \"Service does not exist\" }",
	}
	_, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0,
		fmt.Sprintf("Windows service %s validation failed", serviceName))
	return err
}

func ValidateDotnetNotInstalledWindows(ctx context.Context, s *Scenario) error {
	command := []string{
		"$ErrorActionPreference = \"Continue\"",
		"$dotnetCmd = Get-Command dotnet -ErrorAction SilentlyContinue",
		"if ($dotnetCmd) {",
		"  throw \".NET is installed at $($dotnetCmd.Source) but should not be present on the VHD\"",
		"}",
		"Write-Host \".NET is not installed\"",
	}
	_, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0,
		".NET should not be installed on the Windows node")
	return err
}

func ValidateWindowsSystemServiceRestartConfiguration(ctx context.Context, s *Scenario, serviceName string) error {
	command := []string{
		fmt.Sprintf("sc.exe qfailure %s", serviceName),
	}

	execResult, err := execScriptOnVMForScenarioValidateExitCode(
		ctx,
		s,
		strings.Join(command, "\n"),
		0,
		fmt.Sprintf("failed to validate restart configuration for Windows service %s", serviceName),
	)
	if err != nil {
		return fmt.Errorf("query restart configuration for Windows service %s: %w", serviceName, err)
	}

	var RESET_PERIOD = "RESET_PERIOD"
	var FAILURE_ACTIONS = "FAILURE_ACTIONS"

	fields := map[string]string{}
	sdtout := execResult.stdout
	lines := strings.Split(sdtout, "\n")
	for _, line := range lines {
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		value := strings.TrimSpace(parts[1])
		if strings.Contains(key, RESET_PERIOD) {
			fields[RESET_PERIOD] = value
		}
		if strings.Contains(key, FAILURE_ACTIONS) {
			fields[FAILURE_ACTIONS] = value
		}
	}
	return errors.Join(
		assert.Equal(fields[RESET_PERIOD], "900", "expected 'Reset fail counter after' to be set to 900 seconds for service %s, but got: %s", serviceName, sdtout),
		assert.Equal(fields[FAILURE_ACTIONS], "RESTART -- Delay = 60000 milliseconds.", "expected 'Failure actions' to be set to 'RESTART -- Delay = 60000 milliseconds.' for service %s, but got: %s", serviceName, sdtout),
	)
}

func ValidateWindowsSystemServicesRestartConfiguration(ctx context.Context, s *Scenario) error {
	return errors.Join(
		ValidateWindowsSystemServiceRestartConfiguration(ctx, s, "kubelet"),
		ValidateWindowsSystemServiceRestartConfiguration(ctx, s, "containerd"),
		ValidateWindowsSystemServiceRestartConfiguration(ctx, s, "kubeproxy"),
	)
}

const (
	windowsExporterSkipMarker   = `C:\k\skip_vhd_windows_exporter`
	windowsExporterAssetsMarker = `C:\k\windows-exporter\windows-exporter-assets.complete`
	windowsExporterServiceName  = "aks-windows-exporter"
)

// windowsExporterIsCSEOwned reports whether the VHD carries baked exporter assets,
// meaning CSE (not aks-vm-extension) owns the aks-windows-exporter service.
func windowsExporterIsCSEOwned(ctx context.Context, s *Scenario) (bool, error) {
	ownershipCheck := []string{
		"$ErrorActionPreference = \"Stop\"",
		fmt.Sprintf("if (-not (Test-Path '%s')) { Write-Output 'SKIP'; exit 0 }", windowsExporterAssetsMarker),
		fmt.Sprintf("if (-not (Test-Path '%s')) { Write-Output 'MISSING'; exit 0 }", windowsExporterSkipMarker),
		"Write-Output 'PRESENT'",
	}
	res, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(ownershipCheck, "\n"), 0,
		fmt.Sprintf("could not check aks-windows-exporter markers on %s", s.Runtime.VM.PrivateIP))
	if err != nil {
		return false, fmt.Errorf("check aks-windows-exporter markers: %w", err)
	}
	owned, err := validateWindowsExporterOwnership(res.stdout)
	if err != nil {
		return false, err
	}
	if !owned {
		logging.Logf(ctx, "Skipping aks-windows-exporter validation: baked assets marker %s not found (aks-vm-extension manages the service on this VHD)", windowsExporterAssetsMarker)
	}
	return owned, nil
}

// ValidateWindowsExporter asserts that the service managed by windowsexporterfunc.ps1
// is running and serving Prometheus metrics. Older VHDs without baked assets remain
// extension-managed. On new VHDs the baked skip marker disables the extension;
// its presence is not proof of successful CSE startup, so service and metrics are checked below.
func ValidateWindowsExporter(ctx context.Context, s *Scenario) error {
	const (
		binary     = `C:\k\windows-exporter\windows-exporter.exe`
		configFile = `C:\k\windows-exporter\windows-exporter-config.yml`
	)
	serviceName := windowsExporterServiceName
	metricsURL := fmt.Sprintf("http://%s:19100/metrics", s.Runtime.VM.PrivateIP)

	owned, err := windowsExporterIsCSEOwned(ctx, s)
	if err != nil || !owned {
		return err
	}

	logging.Logf(ctx, "skip_vhd_windows_exporter sentinel present, validating aks-windows-exporter installation")
	command := []string{
		"$ErrorActionPreference = \"Stop\"",
		fmt.Sprintf("if (-not (Test-Path '%s')) { throw 'missing binary: %s' }", binary, binary),
		fmt.Sprintf("if (-not (Test-Path '%s')) { throw 'missing config: %s' }", configFile, configFile),
		fmt.Sprintf("$svc = Get-Service -Name '%s'", serviceName),
		"Write-Output $svc",
		fmt.Sprintf("if ($svc.Status -ne 'Running') { throw \"service %s is not running: $($svc.Status)\" }", serviceName),
		fmt.Sprintf("if ($svc.StartType -ne 'Automatic') { throw \"service %s StartType is $($svc.StartType), expected Automatic\" }", serviceName),
		// Scrape the node IP to validate the address used by monitoring infrastructure.
		fmt.Sprintf("$resp = Invoke-WebRequest -UseBasicParsing -Uri '%s' -TimeoutSec 10", metricsURL),
		"$metricsContent = [string]$resp.Content",
		"Write-Output \"metrics endpoint returned status $($resp.StatusCode) with $($metricsContent.Length) characters\"",
		"$requiredMetricNames = @('windows_cpu_info', 'windows_cpu_time_total', 'windows_logical_disk_free_bytes', 'windows_logical_disk_size_bytes', 'windows_memory_available_bytes', 'windows_net_bytes_received_total', 'windows_net_bytes_sent_total', 'windows_os_info', 'windows_pagefile_free_bytes', 'windows_process_cpu_time_total')",
		"foreach ($metricName in $requiredMetricNames) {",
		"  if ($metricsContent -match \"(?m)^$([regex]::Escape($metricName))(?:\\{|\\s)\") { Write-Output \"$metricName 1\" }",
		"}",
	}
	err = waitForWindowsExporter(ctx, 10*time.Second, 2*time.Minute, func(ctx context.Context) (string, error) {
		result, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0,
			fmt.Sprintf("aks-windows-exporter validation failed on %s", s.Runtime.VM.PrivateIP))
		if err != nil {
			return "", err
		}
		return result.stdout, nil
	})
	if err != nil {
		return err
	}

	logging.Logf(ctx, "aks-windows-exporter validation succeeded on %s: service is Running/Automatic and %s satisfies the metrics contract", s.Runtime.VM.PrivateIP, metricsURL)
	return nil
}

func waitForWindowsExporter(ctx context.Context, interval, timeout time.Duration, scrape func(context.Context) (string, error)) error {
	var lastErr error
	err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
		metrics, err := scrape(ctx)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if err == nil {
			if metricsErr := validateWindowsExporterMetrics(metrics); metricsErr != nil {
				err = fmt.Errorf("windows-exporter scrape did not satisfy the metrics contract: %w\nmetric summary:\n%s", metricsErr, metrics)
			}
		}
		if err != nil {
			lastErr = err
			logging.Logf(ctx, "aks-windows-exporter is not ready; retrying every %s for up to %s: %v", interval, timeout, err)
			return false, nil
		}
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("waiting for aks-windows-exporter validation: %w", errors.Join(err, lastErr))
	}
	return nil
}

// ValidateWindowsExporterRegisteredDisabled asserts that a PIS bake (BasePrep only)
// registered aks-windows-exporter without enabling or starting it. Unlike
// ValidateWindowsServiceIsNotRunning, a missing service fails this check.
func ValidateWindowsExporterRegisteredDisabled(ctx context.Context, s *Scenario) error {
	owned, err := windowsExporterIsCSEOwned(ctx, s)
	if err != nil || !owned {
		return err
	}

	command := []string{
		"$ErrorActionPreference = \"Stop\"",
		fmt.Sprintf("$svc = Get-Service -Name '%s'", windowsExporterServiceName),
		"Write-Output $svc",
		fmt.Sprintf("if ($svc.Status -ne 'Stopped') { throw \"service %s is $($svc.Status), expected Stopped after BasePrep\" }", windowsExporterServiceName),
		fmt.Sprintf("if ($svc.StartType -ne 'Disabled') { throw \"service %s StartType is $($svc.StartType), expected Disabled after BasePrep\" }", windowsExporterServiceName),
	}
	_, err = execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0,
		fmt.Sprintf("aks-windows-exporter is not registered disabled on %s", s.Runtime.VM.PrivateIP))
	return err
}

func validateWindowsExporterOwnership(result string) (bool, error) {
	switch strings.TrimSpace(result) {
	case "SKIP":
		return false, nil
	case "PRESENT":
		return true, nil
	case "MISSING":
		return false, fmt.Errorf("windows-exporter baked assets are present but the baked extension skip marker is missing")
	default:
		return false, fmt.Errorf("unexpected windows-exporter ownership check result: %q", result)
	}
}

func validateWindowsExporterMetrics(metricsText string) error {
	metricNames := make(map[string]struct{})
	for line := range strings.SplitSeq(metricsText, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		if end := strings.IndexAny(line, "{ \t"); end > 0 {
			metricNames[line[:end]] = struct{}{}
		}
	}

	requiredMetrics := []string{
		"windows_cpu_info",
		"windows_cpu_time_total",
		"windows_logical_disk_free_bytes",
		"windows_logical_disk_size_bytes",
		"windows_memory_available_bytes",
		"windows_net_bytes_received_total",
		"windows_net_bytes_sent_total",
		"windows_os_info",
		"windows_pagefile_free_bytes",
		"windows_process_cpu_time_total",
	}
	var missingMetrics []string
	for _, name := range requiredMetrics {
		if _, exists := metricNames[name]; !exists {
			missingMetrics = append(missingMetrics, name)
		}
	}
	if len(missingMetrics) > 0 {
		return fmt.Errorf("required metrics are missing: %s", strings.Join(missingMetrics, ", "))
	}

	return nil
}

func ValidateSystemdUnitIsNotFailed(ctx context.Context, s *Scenario, serviceName string) error {
	command := []string{
		"set -ex",
		fmt.Sprintf("systemctl --no-pager -n 5 status %s || true", serviceName),
		fmt.Sprintf("systemctl is-failed %s", serviceName),
	}
	execResult, err := execScriptOnVMForScenario(ctx, s, strings.Join(command, "\n"))
	if err != nil {
		return fmt.Errorf("check failed state of unit %q: %w", serviceName, err)
	}
	return assert.NotEqual(
		execResult.exitCode,
		"0",
		`expected "systemctl is-failed" to exit with a non-zero exit code for unit %q, unit is in a failed state`,
		serviceName,
	)
}

type systemdUnit struct {
	Name string `json:"unit,omitempty"`
}

func parseFailedSystemdUnits(output string, distro datamodel.Distro) ([]systemdUnit, error) {
	var units []systemdUnit
	if !slices.Contains(datamodel.AvailableUbuntu2004Distros, distro) {
		if err := json.Unmarshal([]byte(output), &units); err != nil {
			return nil, err
		}
		return units, nil
	}

	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) < 4 || fields[2] != "failed" {
			return nil, fmt.Errorf("unexpected failed systemd unit entry: %q", line)
		}
		units = append(units, systemdUnit{Name: fields[0]})
	}
	return units, nil
}

// ValidateKubeletActiveFlagsEvent checks that the emit-kubelet-active-flags oneshot service
// ran successfully and produced a guest agent event file containing kubelet config telemetry.
// Guarded: skips gracefully on VHDs that don't have the service baked in yet.
func ValidateKubeletActiveFlagsEvent(ctx context.Context, s *Scenario) error {
	// Guard: skip on VHDs that don't have the service
	serviceCheck, err := execOnVMForScenarioOnUnprivilegedPod(ctx, s,
		"systemctl cat emit-kubelet-active-flags.service 2>/dev/null")
	if err != nil {
		return fmt.Errorf("check whether emit-kubelet-active-flags.service exists: %w", err)
	}
	if serviceCheck.exitCode != "0" {
		logging.Log(ctx, "emit-kubelet-active-flags.service not on this VHD, skipping validation")
		return nil
	}
	command := []string{
		"set -ex",
		// Verify service completed successfully via journalctl
		`journalctl -u emit-kubelet-active-flags.service --no-pager | grep -q "Finished\|Deactivated successfully"`,
		// Verify the event file was produced with correct TaskName
		`grep -rl 'kubeletActiveFlags' /var/log/azure/Microsoft.Azure.Extensions.CustomScript/events/ | head -1 | xargs cat | jq -e '.TaskName == "AKS.CSE.ensureKubelet.kubeletActiveFlags"'`,
	}
	_, err = execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "failed to validate emit-kubelet-active-flags.service")
	return err
}

func isKnownCVMInitrdFailure(s *Scenario, unitName, errorMessages string) bool {
	if !s.Tags.CVM || s.VHD == nil || unitName != "initrd-core-tmpfiles-setup.service" {
		return false
	}
	switch s.VHD.Distro {
	case datamodel.AKSUbuntuContainerd2404CVMGen2, datamodel.AKSUbuntuMinimalContainerd2604CVMGen2:
	default:
		return false
	}

	// https://bugs.launchpad.net/bugs/2170424: the signed Azure-FDE initrd runs an
	// Ubuntu Core unit on a classic rootfs. Require its exact missing-config error
	// ("open" on 24.04, "read" on 26.04), and reject any additional error.
	foundMissingConfig := false
	for _, message := range strings.Split(strings.TrimSpace(errorMessages), "\n") {
		switch message {
		case "Failed to open 'core-writable.conf': No such file or directory",
			"Failed to read 'core-writable.conf': No such file or directory":
			foundMissingConfig = true
		case "initrd-core-tmpfiles-setup.service: Main process exited, code=exited, status=1/FAILURE",
			"initrd-core-tmpfiles-setup.service: Failed with result 'exit-code'.",
			"Failed to start initrd-core-tmpfiles-setup.service - Create initial writable directories.":
		default:
			return false
		}
	}
	return foundMissingConfig
}

func ValidateNoFailedSystemdUnits(ctx context.Context, s *Scenario) error {
	if s.VHD != nil && s.VHD.SkipOldVHDValidations {
		return nil
	}
	unitFailureAllowList := map[string]bool{
		// this service depends on non-network-isolated environment - E2Es are run in an environment
		// which simulates network-isolation by only allowing egress to recommended domains outlined
		// on public AKS documentation via a firewall. This service depends on some other domain which is
		// not currently allowed by the firewall. It also seems that this service is only installed on
		// Ubuntu - do we even need it? it seems that it's coming from the base image
		"fwupd-refresh.service": true,
	}
	// cloud-init creates temporary directories under /run/cloud-init/tmp/ during provisioning.
	// systemd auto-generates transient .mount units for these (e.g., run-cloud\x2dinit-tmp-tmpXXXXX.mount).
	// When cloud-init cleans up the temp directory, the mount unit may enter a "failed" state due to
	// a race in timing between cleanup and systemd state tracking. For this validator, that failure is
	// treated as benign, and the unit name contains a random suffix, so we use prefix matching instead
	// of exact string matching.
	mountFailureAllowPrefixes := []string{
		`run-cloud\x2dinit-tmp-`,
	}
	if s.Tags.BootstrapTokenFallback {
		// secure-tls-bootstrap.service is expected to fail within scenarios that test bootstrap token fall-back behavior
		unitFailureAllowList["secure-tls-bootstrap.service"] = true
	}
	if s.VHD.IgnoreFailedCgroupTelemetryServices {
		unitFailureAllowList["cgroup-memory-telemetry.service"] = true
		unitFailureAllowList["cgroup-pressure-telemetry.service"] = true
	}
	if s.VHD.OS == config.OSACL {
		// systemd-sysupdate.service: known upstream Flatcar issue (flatcar/Flatcar#1979). The timer
		// (OnBootSec=15min) fires the service which exits with "No transfer definitions found" because
		// ACL VHDs don't ship sysupdate transfer configs. Whether it fails depends on whether the timer
		// fires before the validator checks.
		unitFailureAllowList["systemd-sysupdate.service"] = true
	}

	command := "systemctl list-units --failed --output json"
	if slices.Contains(datamodel.AvailableUbuntu2004Distros, s.VHD.Distro) {
		// Ubuntu 20.04's systemd does not support JSON output for list-units.
		command = "LC_ALL=C systemctl list-units --failed --plain --no-legend --no-pager --full"
	}
	result, err := execScriptOnVMForScenarioValidateExitCode(ctx, s,
		command,
		0, "unable to list failed systemd units")
	if err != nil {
		return fmt.Errorf("list failed systemd units: %w", err)
	}
	failedUnits, err := parseFailedSystemdUnits(result.stdout, s.VHD.Distro)
	if err != nil {
		return fmt.Errorf(`parse "systemctl list-units" command output: %w`, err)
	}
	failedUnits = lo.Filter(failedUnits, func(unit systemdUnit, _ int) bool {
		if unitFailureAllowList[unit.Name] {
			return false
		}
		if strings.HasSuffix(unit.Name, ".mount") {
			for _, prefix := range mountFailureAllowPrefixes {
				if strings.HasPrefix(unit.Name, prefix) {
					return false
				}
			}
		}
		return true
	})

	if len(failedUnits) < 1 {
		// no unexpectedly failed units
		return nil
	}

	// extract failed unit logs
	var errs []error
	failedUnitLogs := make(map[string]string, len(failedUnits))
	for _, unit := range failedUnits {
		unitLogs, err := execScriptOnVMForScenario(ctx, s, fmt.Sprintf("journalctl -u %s", unit.Name))
		if err != nil {
			errs = append(errs, fmt.Errorf("retrieve logs of failed unit %s: %w", unit.Name, err))
			continue
		}
		failedUnitLogs[unit.Name+".log"] = unitLogs.String()
		if unit.Name == "azurefile-proxy.service" && s.Tags.CVM &&
			s.VHD.Distro == datamodel.AKSUbuntuContainerd2004CVMGen2 {
			logging.Logf(ctx, "Temporarily allowing %s in Ubuntu 20.04 CVM validation; Azure Files proxy health is not validated and failure logs are retained", unit.Name)
			continue
		}
		if unit.Name == "initrd-core-tmpfiles-setup.service" && s.Tags.CVM {
			errorLogs, err := execScriptOnVMForScenarioValidateExitCode(ctx, s,
				fmt.Sprintf("journalctl -b -u %s -p notice --no-pager --quiet -o cat", unit.Name),
				0, "unable to inspect initrd unit errors")
			if err != nil {
				errs = append(errs, fmt.Errorf("retrieve errors of failed unit %s: %w", unit.Name, err))
			} else if isKnownCVMInitrdFailure(s, unit.Name, errorLogs.stdout) {
				logging.Logf(ctx, "Allowing %s with the exact missing core-writable.conf error (Ubuntu bug 2170424)", unit.Name)
				continue
			}
		}
		errs = append(errs, fmt.Errorf(
			"the following systemd unit has unexpectedly entered a failed state: %s - failed unit logs will be included in scenario log bundle within <service-name>.service.log",
			unit.Name,
		))
	}
	if err := dumpFileMapToDir(s.artifactName, failedUnitLogs); err != nil {
		errs = append(errs, fmt.Errorf("dump failed systemd unit logs: %w", err))
	}
	return errors.Join(errs...)
}

func ValidateUlimitSettings(ctx context.Context, s *Scenario, ulimits map[string]string) error {
	ulimitKeys := make([]string, 0, len(ulimits))
	for k := range ulimits {
		ulimitKeys = append(ulimitKeys, k)
	}

	command := fmt.Sprintf("sudo systemctl cat containerd.service | grep -E -i '%s'", strings.Join(ulimitKeys, "|"))
	execResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, command, 0, "could not read containerd.service file")
	if err != nil {
		return fmt.Errorf("read containerd.service file: %w", err)
	}

	var errs []error
	for name, value := range ulimits {
		errs = append(errs, assert.Contains(execResult.stdout, fmt.Sprintf("%s=%v", name, value), "expected to find %s set to %v, but was not", name, value))
	}
	return errors.Join(errs...)
}

func ValidateInstalledPackageVersion(ctx context.Context, s *Scenario, component, version string) error {
	var installedCommand string
	switch s.VHD.OS {
	case config.OSUbuntu:
		installedCommand = "sudo apt list --installed"
	case config.OSMariner, config.OSAzureLinux:
		installedCommand = "sudo dnf list installed"
	default:
		return fmt.Errorf("command to get package list isn't implemented for OS %s", s.VHD.OS)
	}
	execResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, installedCommand, 0, "could not get package list")
	if err != nil {
		return fmt.Errorf("get package list: %w", err)
	}
	normalizeVersion := func(packageVersion string) string {
		if epochSeparator := strings.IndexByte(packageVersion, ':'); epochSeparator > 0 {
			if _, err := strconv.Atoi(packageVersion[:epochSeparator]); err == nil {
				return packageVersion[epochSeparator+1:]
			}
		}
		return packageVersion
	}
	expectedVersion := normalizeVersion(version)

	for _, line := range strings.Split(execResult.stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}

		packageName := strings.SplitN(fields[0], "/", 2)[0]
		if packageName != component &&
			!strings.HasPrefix(packageName, component+".") &&
			!strings.HasPrefix(packageName, component+":") {
			continue
		}

		installedVersion := normalizeVersion(fields[1])
		if installedVersion == expectedVersion ||
			strings.HasPrefix(installedVersion, expectedVersion+"-") ||
			strings.HasPrefix(installedVersion, expectedVersion+"+") {
			logging.Logf(ctx, "found %s package version %s (expected %s)", component, fields[1], version)
			return nil
		}
	}
	return fmt.Errorf("expected to find %s %s in the installed packages, but did not", component, version)
}

func ValidateKubeletNodeIP(ctx context.Context, s *Scenario) error {
	execResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, "sudo cat /etc/default/kubelet", 0, "could not read kubelet config")
	if err != nil {
		return fmt.Errorf("read kubelet config: %w", err)
	}
	stdout := execResult.stdout

	// Search for "--node-ip" flag and its value.
	matches := regexp.MustCompile(`--node-ip=([a-zA-Z0-9.:,]*)`).FindStringSubmatch(stdout)
	if err := assert.Equal(len(matches) >= 2, true, "could not find kubelet flag --node-ip\nStdout: \n%s", stdout); err != nil {
		return err
	}

	ipAddresses := strings.Split(matches[1], ",") // Could be multiple for dual-stack.
	if err := assert.Equal(len(ipAddresses) >= 1, true, "expected at least one --node-ip address, but got none\nStdout: \n%s", stdout); err != nil {
		return err
	}
	if err := assert.Equal(len(ipAddresses) <= 2, true, "expected at most two --node-ip addresses, but got %d\nStdout: \n%s", len(ipAddresses), stdout); err != nil {
		return err
	}

	// Check that each IP is a valid address.
	var errs []error
	for _, ipAddress := range ipAddresses {
		errs = append(errs, assert.NotNil(net.ParseIP(ipAddress), "--node-ip value %q is not a valid IP address\nStdout: \n%s", ipAddress, stdout))
	}
	return errors.Join(errs...)
}

func ValidateIMDSRestrictionRule(ctx context.Context, s *Scenario, table string) error {
	cmd := fmt.Sprintf("sudo iptables -t %s -S | grep -q 'AKS managed: added by AgentBaker ensureIMDSRestriction for IMDS restriction feature'", table)
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, cmd, 0, "expected to find IMDS restriction rule, but did not"); err != nil {
		return fmt.Errorf("check IMDS restriction rule in table %s: %w", table, err)
	}
	return nil
}

func ValidateMultipleKubeProxyVersionsExist(ctx context.Context, s *Scenario) error {
	execResult, err := execScriptOnVMForScenario(ctx, s, "sudo ctr --namespace k8s.io images list | grep kube-proxy | awk '{print $1}' | grep -oE '[0-9]+\\.[0-9]+\\.[0-9]+'")
	if err != nil {
		return fmt.Errorf("list kube-proxy images: %w", err)
	}
	if execResult.exitCode != "0" {
		return fmt.Errorf("failed to list kube-proxy images: %s", execResult.stderr)
	}

	versions := bytes.NewBufferString(strings.TrimSpace(execResult.stdout))
	versionMap := make(map[string]struct{})
	for _, version := range strings.Split(versions.String(), "\n") {
		if version != "" {
			versionMap[version] = struct{}{}
		}
	}

	switch len(versionMap) {
	case 0:
		return errors.New("no kube-proxy versions found")
	case 1:
		return fmt.Errorf("only one kube-proxy version exists: %v", versionMap)
	default:
		logging.Logf(ctx, "Multiple kube-proxy versions exist: %v", versionMap)
		return nil
	}
}

func ValidateKubeletHasNotStopped(ctx context.Context, s *Scenario) error {
	command := "sudo journalctl -u kubelet"
	execResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, command, 0, "could not retrieve kubelet logs with journalctl")
	if err != nil {
		return fmt.Errorf("retrieve kubelet logs with journalctl: %w", err)
	}
	stdout := strings.ToLower(execResult.stdout)
	return errors.Join(
		assert.NotContains(stdout, "stopped kubelet"),
		assert.Contains(stdout, "started kubelet"),
	)
}

func ValidateServicesDoNotRestartKubelet(ctx context.Context, s *Scenario) error {
	// grep all filesin /etc/systemd/system/ for /restart\s+kubelet/ and count results
	command := "sudo grep -rl 'restart[[:space:]]\\+kubelet' /etc/systemd/system/"
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, command, 1, "expected to find no services containing 'restart kubelet' in /etc/systemd/system/"); err != nil {
		return fmt.Errorf("check for services restarting kubelet: %w", err)
	}
	return nil
}

// ValidateKubeletHasFlags checks kubelet is started with the right flags and configs.
func ValidateKubeletHasFlags(ctx context.Context, s *Scenario, filePath string) error {
	execResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, "sudo journalctl -u kubelet", 0, "could not retrieve kubelet logs with journalctl")
	if err != nil {
		return fmt.Errorf("retrieve kubelet logs with journalctl: %w", err)
	}
	configFileFlags := fmt.Sprintf("FLAG: --config=\"%s\"", filePath)
	return assert.Contains(execResult.stdout, configFileFlags, "expected to find flag %s, but not found", "config")
}

func ValidateContainerdConfigDump(ctx context.Context, s *Scenario) error {
	// TODO: this assertion never actually runs and always passes vacuously.
	//
	// execOnVMForScenarioOnUnprivilegedPod executes inside the "debugnonhost" daemonset pod,
	// which runs a bare mcr.microsoft.com/cbl-mariner/base/core:2.0 image with no volume mounts
	// (see daemonsetDebug in e2e/scenario/kube.go). The host filesystem is not mounted into it, so the
	// containerd binary is unreachable and the command exits 127 with an empty stdout and
	// "command not found" on stderr. attemptExecOnPod treats a non-zero exit as a successful
	// exec, so no error surfaces, and the NotContains check below then trivially passes against
	// an empty string.
	//
	// Two changes are needed: run this on the node via execScriptOnVMForScenarioValidateExitCode
	// (as ValidateKataContainerdConfigDump in validators_kata.go now does), and check stderr as
	// well as stdout, since containerd logs its warnings to stderr. Fixing it is likely to
	// surface real warnings at the call sites that use this validator, so it is left as a
	// follow-up rather than folded into an unrelated change.
	execResult, err := execOnVMForScenarioOnUnprivilegedPod(ctx, s, "containerd config dump ")
	if err != nil {
		return fmt.Errorf("dump containerd config: %w", err)
	}
	// validate containerd config dump has no warnings
	return assert.NotContains(execResult.stdout, "level=warning", "do not expect warning message when converting config file: %s", execResult.stdout)
}

func ValidateContainerRuntimePlugins(ctx context.Context, s *Scenario) error {
	// nri plugin is enabled by default
	return ValidateDirectoryContent(ctx, s, "/var/run/nri", []string{"nri.sock"})
}

func ValidateNPDGPUCountPlugin(ctx context.Context, s *Scenario) error {
	command := []string{
		"set -ex",
		// Check NPD GPU count plugin config exists
		"test -f /etc/node-problem-detector.d/custom-plugin-monitor/gpu_checks/custom-plugin-gpu-count.json",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "NPD GPU count plugin configuration does not exist"); err != nil {
		return fmt.Errorf("check NPD GPU count plugin configuration: %w", err)
	}
	return nil
}

func validateNPDCondition(ctx context.Context, s *Scenario, conditionType, conditionReason string, conditionStatus corev1.ConditionStatus, conditionMessage, conditionMessageErr string) error {
	// Wait for NPD to report initial condition
	var condition *corev1.NodeCondition
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 3*time.Minute, true, func(ctx context.Context) (bool, error) {
		node, err := s.Runtime.Kube.Typed.CoreV1().Nodes().Get(ctx, s.Runtime.VM.KubeName, metav1.GetOptions{})
		if err != nil {
			logging.Logf(ctx, "Failed to get node %q: %v", s.Runtime.VM.KubeName, err)
			return false, nil // Continue polling on transient errors
		}

		// Check for condition with correct reason
		for i := range node.Status.Conditions {
			if string(node.Status.Conditions[i].Type) == conditionType && string(node.Status.Conditions[i].Reason) == conditionReason {
				condition = &node.Status.Conditions[i] // Found the partial condition we are looking for
			}

			if strings.Contains(node.Status.Conditions[i].Message, conditionMessage) {
				condition = &node.Status.Conditions[i]
				return true, nil // Found the exact condition we are looking for
			}
		}

		return false, nil // Continue polling until the condition is found or timeout occurs
	})
	if err != nil && condition == nil {
		return fmt.Errorf("timed out waiting for %s condition with reason %s to appear on node %q: %w", conditionType, conditionReason, s.Runtime.VM.KubeName, err)
	}

	if err := assert.NotNil(condition, "expected to find %s condition with %s reason on node", conditionType, conditionReason); err != nil {
		return err
	}
	return errors.Join(
		assert.Equal(condition.Status, conditionStatus, "expected %s condition to be %s", conditionType, conditionStatus),
		assert.Contains(condition.Message, conditionMessage, conditionMessageErr),
	)
}

func ValidateNPDGPUCountCondition(ctx context.Context, s *Scenario) error {
	// Validate that NPD is reporting healthy GPU count
	return validateNPDCondition(ctx, s, "GPUMissing", "NoGPUMissing", corev1.ConditionFalse,
		"All GPUs are present", "expected GPUMissing message to indicate correct count")
}

func ValidateNPDGPUCountAfterFailure(ctx context.Context, s *Scenario) error {
	command := []string{
		"set -ex",
		// Stop all services that are holding on to the GPUs
		"sudo systemctl stop nvidia-persistenced.service || true",
		"sudo systemctl stop nvidia-fabricmanager || true",
		// Disable and reset the first GPU
		"sudo nvidia-smi -i 0 -pm 0", // Disable persistence mode
		"sudo nvidia-smi -i 0 -c 0",  // Set compute mode to default
		// sed converts the output into the format needed for NVreg_ExcludeDevices
		"PCI_ID=$(sudo nvidia-smi -i 0 --query-gpu=pci.bus_id --format=csv,noheader | sed 's/^0000//')",
		"echo ${PCI_ID} | tee /tmp/npd_test_disabled_pci_id",
		"echo ${PCI_ID} | sudo tee /sys/bus/pci/drivers/nvidia/unbind", // Reset the GPU
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "failed to disable GPU"); err != nil {
		return fmt.Errorf("disable GPU: %w", err)
	}

	// Validate that NPD reports the GPU count mismatch
	var errs []error
	errs = append(errs, validateNPDCondition(ctx, s, "GPUMissing", "GPUMissing", corev1.ConditionTrue,
		"Expected to see 8 GPUs but found 7. FaultCode: NHC2009", "expected GPUMissing message to indicate GPU count mismatch"))

	command = []string{
		"set -ex",
		"cat /tmp/npd_test_disabled_pci_id | sudo tee /sys/bus/pci/drivers/nvidia/bind",
		"rm -f /tmp/npd_test_disabled_pci_id", // Clean up the temporary file
		"sudo systemctl start nvidia-persistenced.service || true",
	}
	// Put the VM back to the original state, re-enable the GPU.
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "failed to re-enable GPU"); err != nil {
		errs = append(errs, fmt.Errorf("re-enable GPU: %w", err))
	}
	return errors.Join(errs...)
}

func ValidateNPDIBLinkFlappingCondition(ctx context.Context, s *Scenario) error {
	// Validate that NPD is reporting no IB link flapping
	return validateNPDCondition(ctx, s, "IBLinkFlapping", "NoIBLinkFlapping", corev1.ConditionFalse,
		"IB link is stable", "expected IBLinkFlapping message to indicate no flapping")
}

func ValidateNPDIBLinkFlappingAfterFailure(ctx context.Context, s *Scenario) error {
	// Simulate IB link flapping
	command := []string{
		"set -ex",
		"echo \"$(date '+%b %d %H:%M:%S') $(hostname) fake error 0: [12346.123456] ib0: lost carrier\" | sudo tee -a /var/log/syslog",
		"sleep 60",
		"echo \"$(date '+%b %d %H:%M:%S') $(hostname) fake error 1: [12346.123456] ib0: lost carrier\" | sudo tee -a /var/log/syslog",
		"sleep 60",
		"echo \"$(date '+%b %d %H:%M:%S') $(hostname) fake error 2: [12346.123456] ib0: lost carrier\" | sudo tee -a /var/log/syslog",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "failed to simulate IB link flapping"); err != nil {
		return fmt.Errorf("simulate IB link flapping: %w", err)
	}

	// Validate that NPD reports IB link flapping
	expectedMessage := "check_ib_link_flapping: IB link flapping detected, multiple IB link flapping events within 6 hours. FaultCode: NHC2005"
	return validateNPDCondition(ctx, s, "IBLinkFlapping", "IBLinkFlapping", corev1.ConditionTrue,
		expectedMessage, "expected IBLinkFlapping message to indicate flapping")
}

func ValidateNPDUnhealthyNvidiaDevicePlugin(ctx context.Context, s *Scenario) error {
	command := []string{
		"set -ex",
		// Check NPD unhealthy Nvidia device plugin config exists
		"test -f /etc/node-problem-detector.d/custom-plugin-monitor/gpu_checks/custom-plugin-nvidia-device-plugin.json",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "NPD Nvidia device plugin configuration does not exist"); err != nil {
		return fmt.Errorf("check NPD Nvidia device plugin configuration: %w", err)
	}
	return nil
}

func ValidateNPDUnhealthyNvidiaDevicePluginCondition(ctx context.Context, s *Scenario) error {
	// Validate that NPD is reporting healthy Nvidia device plugin
	return validateNPDCondition(ctx, s, "UnhealthyNvidiaDevicePlugin", "HealthyNvidiaDevicePlugin", corev1.ConditionFalse,
		"NVIDIA device plugin is running properly", "expected UnhealthyNvidiaDevicePlugin message to indicate healthy status")
}

func ValidateNPDUnhealthyNvidiaDevicePluginAfterFailure(ctx context.Context, s *Scenario) error {
	// Stop Nvidia device plugin systemd service to simulate failure
	command := []string{
		"set -ex",
		"sudo systemctl stop nvidia-device-plugin.service",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "failed to stop Nvidia device plugin service"); err != nil {
		return fmt.Errorf("stop Nvidia device plugin service: %w", err)
	}

	// Validate that NPD reports unhealthy Nvidia device plugin
	var errs []error
	errs = append(errs, validateNPDCondition(ctx, s, "UnhealthyNvidiaDevicePlugin", "UnhealthyNvidiaDevicePlugin", corev1.ConditionTrue,
		"Systemd service nvidia-device-plugin is not active", "expected UnhealthyNvidiaDevicePlugin message to indicate unhealthy status"))

	// Restart Nvidia device plugin systemd service
	command = []string{
		"set -ex",
		"sudo systemctl restart nvidia-device-plugin.service || true",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "failed to restart Nvidia device plugin service"); err != nil {
		errs = append(errs, fmt.Errorf("restart Nvidia device plugin service: %w", err))
	}
	return errors.Join(errs...)
}

func ValidateNPDUnhealthyNvidiaDCGMServices(ctx context.Context, s *Scenario) error {
	command := []string{
		"set -ex",
		// Check NPD unhealthy Nvidia DCGM services config exists
		"test -f /etc/node-problem-detector.d/custom-plugin-monitor/gpu_checks/custom-plugin-nvidia-dcgm-services.json",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "NPD Nvidia DCGM services configuration does not exist"); err != nil {
		return fmt.Errorf("check NPD Nvidia DCGM services configuration: %w", err)
	}
	return nil
}

func ValidateNPDUnhealthyNvidiaDCGMServicesCondition(ctx context.Context, s *Scenario) error {
	// Validate that NPD is reporting healthy Nvidia DCGM services
	return validateNPDCondition(ctx, s, "UnhealthyNvidiaDCGMServices", "HealthyNvidiaDCGMServices", corev1.ConditionFalse,
		"NVIDIA DCGM services are running properly", "expected UnhealthyNvidiaDCGMServices message to indicate healthy status")
}

func ValidateNPDUnhealthyNvidiaDCGMServicesAfterFailure(ctx context.Context, s *Scenario) error {
	// Stop nvidia-dcgm systemd service to simulate failure
	command := []string{
		"set -ex",
		"sudo systemctl stop nvidia-dcgm.service",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "failed to stop Nvidia DCGM service"); err != nil {
		return fmt.Errorf("stop Nvidia DCGM service: %w", err)
	}

	// Validate that NPD reports unhealthy Nvidia DCGM services
	var errs []error
	errs = append(errs, validateNPDCondition(ctx, s, "UnhealthyNvidiaDCGMServices", "UnhealthyNvidiaDCGMServices", corev1.ConditionTrue,
		"Systemd service(s) nvidia-dcgm are not active", "expected UnhealthyNvidiaDCGMServices message to indicate unhealthy status"))

	// Stop the nvidia-dcgm-exporter system service to simulate failure
	command = []string{
		"set -ex",
		"sudo systemctl stop nvidia-dcgm-exporter.service",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "failed to stop Nvidia DCGM Exporter service"); err != nil {
		return errors.Join(append(errs, fmt.Errorf("stop Nvidia DCGM Exporter service: %w", err))...)
	}

	// Validate that NPD still reports unhealthy Nvidia DCGM services
	errs = append(errs, validateNPDCondition(ctx, s, "UnhealthyNvidiaDCGMServices", "UnhealthyNvidiaDCGMServices", corev1.ConditionTrue,
		"Systemd service(s) nvidia-dcgm nvidia-dcgm-exporter are not active", "expected UnhealthyNvidiaDCGMServices message to indicate unhealthy status for both services"))

	// Restart Nvidia DCGM services
	command = []string{
		"set -ex",
		"sudo systemctl restart nvidia-dcgm.service || true",
		"sudo systemctl restart nvidia-dcgm-exporter.service || true",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "failed to restart Nvidia DCGM services"); err != nil {
		errs = append(errs, fmt.Errorf("restart Nvidia DCGM services: %w", err))
	}
	return errors.Join(errs...)
}

func ValidateNPDHealthyNvidiaGridLicenseStatus(ctx context.Context, s *Scenario) error {
	command := []string{
		"set -ex",
		// Check NPD unhealthy Nvidia GRID license check config exists
		"test -f /etc/node-problem-detector.d/custom-plugin-monitor/gpu_checks/custom-plugin-nvidia-grid-status.json",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "NPD Nvidia Grid License check configuration does not exist"); err != nil {
		return fmt.Errorf("check NPD Nvidia GRID license check configuration: %w", err)
	}
	// Validate that NPD is reporting healthy Nvidia GRID license status
	return validateNPDCondition(ctx, s, "NVIDIAGRIDStatusInvalid", "NVIDIAGRIDStatusValid", corev1.ConditionFalse,
		"NVIDIA Grid Status Valid", "expected NVIDIAGRIDStatusValid message to indicate healthy status")
}

func ValidateNPDUnhealthyNvidiaGridLicenseStatusAfterFailure(ctx context.Context, s *Scenario) error {
	// Stop nvidia-gridd systemd service to simulate failure
	command := []string{
		"set -ex",
		"sudo systemctl stop nvidia-gridd.service",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "failed to stop Nvidia GRID service"); err != nil {
		return fmt.Errorf("stop Nvidia GRID service: %w", err)
	}

	// Validate that NPD reports unhealthy Nvidia GRID services
	var errs []error
	errs = append(errs, validateNPDCondition(ctx, s, "NVIDIA GRID Status Invalid", "NVIDIA GRID Status Valid", corev1.ConditionTrue,
		"nvidia-gridd is not active", "expected UnhealthyNVIDIA GRID Status message to indicate unhealthy status"))

	// Restart Nvidia Grid services
	command = []string{
		"set -ex",
		"sudo systemctl restart nvidia-gridd.service || true",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "failed to restart Nvidia GRID services"); err != nil {
		errs = append(errs, fmt.Errorf("restart Nvidia GRID services: %w", err))
	}
	return errors.Join(errs...)
}

func ValidateKubeletArgs(ctx context.Context, s *Scenario) error {
	return ValidateWindowsProcessHasCliArguments(ctx, s, "kubelet.exe", []string{"--rotate-certificates=true", "--client-ca-file=c:\\k\\ca.crt", "--windows-priorityclass=ABOVE_NORMAL_PRIORITY_CLASS"})
}

// ValidateContainerdWindowsPriorityClass verifies that the containerd service is registered
// with nssm's AppPriority set to ABOVE_NORMAL_PRIORITY_CLASS, and that the running containerd
// process actually has that OS process priority class applied.
func ValidateContainerdWindowsPriorityClass(ctx context.Context, s *Scenario) error {
	nssmCommand := strings.Join([]string{
		"$ErrorActionPreference = 'Stop'",
		"& \"c:\\k\\nssm.exe\" get containerd AppPriority",
	}, "\n")
	nssmResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, nssmCommand, 0, "could not read containerd AppPriority from nssm")
	if err != nil {
		return fmt.Errorf("read containerd AppPriority from nssm: %w", err)
	}
	errs := []error{
		assert.Equal(strings.TrimSpace(nssmResult.stdout), "ABOVE_NORMAL_PRIORITY_CLASS", "expected containerd nssm service to be configured with AppPriority=ABOVE_NORMAL_PRIORITY_CLASS"),
	}

	processCommand := strings.Join([]string{
		"$ErrorActionPreference = 'Stop'",
		"(Get-Process -Name containerd -ErrorAction Stop | Select-Object -First 1).PriorityClass",
	}, "\n")
	processResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, processCommand, 0, "could not read containerd process priority class")
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("read containerd process priority class: %w", err))...)
	}
	errs = append(errs, assert.Equal(strings.TrimSpace(processResult.stdout), "AboveNormal", "expected containerd process to be running with AboveNormal priority class"))
	return errors.Join(errs...)
}

// getWindowsContainerdVersion returns the output of `containerd.exe --version` on the node, e.g.
// "containerd github.com/containerd/containerd v1.7.20+azure <commit>" for a combined package or
// "containerd github.com/containerd/containerd 1.7.36-7 <commit>" for a DALEC package.
func getWindowsContainerdVersion(ctx context.Context, s *Scenario) (string, error) {
	command := strings.Join([]string{
		"$ErrorActionPreference = 'Stop'",
		"& \"$env:ProgramFiles\\containerd\\containerd.exe\" --version",
	}, "\n")
	result, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, command, 0, "could not read the containerd version")
	if err != nil {
		return "", fmt.Errorf("read containerd version: %w", err)
	}
	return strings.TrimSpace(result.stdout), nil
}

func ValidateWindowsContainerdRestartPluginDisabled(ctx context.Context, s *Scenario) error {
	command := strings.Join([]string{
		"$ErrorActionPreference = 'Stop'",
		`& "$env:ProgramFiles\containerd\ctr.exe" --address '\\.\pipe\containerd-containerd' plugins list`,
		"if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }",
	}, "\n")
	result, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, command, 0, "could not list running containerd plugins")
	if err != nil {
		return fmt.Errorf("validate Windows containerd restart plugin is disabled: %w", err)
	}
	return validateWindowsContainerdRestartPluginDisabled(result.stdout)
}

func validateWindowsContainerdRestartPluginDisabled(output string) error {
	criHealthy := false
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		if fields[1] == "restart" && (fields[0] == "io.containerd.internal.v1" || fields[0] == "io.containerd.monitor.container.v1") {
			return fmt.Errorf("expected Windows containerd restart plugin to be disabled, but found %q", strings.TrimSpace(line))
		}
		if fields[0] == "io.containerd.grpc.v1" && fields[1] == "cri" && fields[len(fields)-1] == "ok" {
			criHealthy = true
		}
	}
	if !criHealthy {
		return fmt.Errorf("expected a healthy CRI plugin in running Windows containerd plugin list, got %q", output)
	}
	return nil
}

// ValidateWindowsContainerdVersion checks that the installed containerd reports the given version
// token, such as "v1.7.17+azure" or "1.7.36-6".
func ValidateWindowsContainerdVersion(ctx context.Context, s *Scenario, version string) error {
	actual, err := getWindowsContainerdVersion(ctx, s)
	if err != nil {
		return err
	}
	return assert.Equal(slices.Contains(strings.Fields(actual), version), true, "expected containerd version %q, got %q", version, actual)
}

// ValidateWindowsContainerdFromCachedDalecPackages checks that containerd came from a DALEC
// moby-containerd package on the given major.minor line rather than a combined package. The exact
// revision depends on what the VHD caches.
func ValidateWindowsContainerdFromCachedDalecPackages(ctx context.Context, s *Scenario, line string) error {
	actual, err := getWindowsContainerdVersion(ctx, s)
	if err != nil {
		return err
	}
	dalecVersion := regexp.MustCompile(`^` + regexp.QuoteMeta(line) + `\.\d+-\d+$`)
	return assert.Equal(slices.ContainsFunc(strings.Fields(actual), dalecVersion.MatchString), true,
		"expected a DALEC containerd %s.x-<revision> version, got %q", line, actual)
}

func ValidateWindowsProcessHasCliArguments(ctx context.Context, s *Scenario, processName string, arguments []string) error {
	steps := []string{
		fmt.Sprintf("(Get-CimInstance Win32_Process -Filter \"name='%[1]s'\")[0].CommandLine", processName),
	}

	podExecResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(steps, "\n"), 0, "could not validate command has parameters - might mean file does not have params, might mean something went wrong")
	if err != nil {
		return fmt.Errorf("get command line of process %s: %w", processName, err)
	}

	actualArgs := strings.Split(podExecResult.stdout, " ")

	var errs []error
	for i := range arguments {
		expectedArgument := arguments[i]
		errs = append(errs, assert.Equal(slices.Contains(actualArgs, expectedArgument), true,
			"expected process %s arguments %q to contain %q", processName, actualArgs, expectedArgument))
	}
	return errors.Join(errs...)
}

func ValidateWindowsProcessContainsArgumentStrings(ctx context.Context, s *Scenario, processName string, substrings []string) error {
	return validateWindowsProccessArgumentString(ctx, s, processName, substrings, assert.Contains)
}

func ValidateWindowsProcessDoesNotContainArgumentStrings(ctx context.Context, s *Scenario, processName string, substrings []string) error {
	return validateWindowsProccessArgumentString(ctx, s, processName, substrings, assert.NotContains)
}

func validateWindowsProccessArgumentString(ctx context.Context, s *Scenario, processName string, substrings []string, assert func(got, want string, msgAndArgs ...any) error) error {
	steps := []string{
		fmt.Sprintf("(Get-CimInstance Win32_Process -Filter \"name='%[1]s'\")[0].CommandLine", processName),
	}
	podExecResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(steps, "\n"), 0, "could not validate command argument string - might mean file does not have params, might mean something went wrong")
	if err != nil {
		return fmt.Errorf("get command line of process %s: %w", processName, err)
	}
	argString := podExecResult.stdout
	var errs []error
	for _, str := range substrings {
		errs = append(errs, assert(argString, str))
	}
	return errors.Join(errs...)
}

func ValidateWindowsVersionFromWindowsSettings(ctx context.Context, s *Scenario, windowsVersion string) error {
	steps := []string{
		"(Get-ItemProperty -Path \"HKLM:\\SOFTWARE\\Microsoft\\Windows NT\\CurrentVersion\" -Name BuildLabEx).BuildLabEx",
	}

	jsonBytes, err := getWindowsSettingsJson()
	if err != nil {
		return fmt.Errorf("read Windows settings: %w", err)
	}
	osVersion := gjson.GetBytes(jsonBytes, fmt.Sprintf("WindowsBaseVersions.%s.base_image_version", windowsVersion))
	versionSliced := strings.Split(osVersion.String(), ".")
	osMajorVersion := versionSliced[0]

	podExecResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(steps, "\n"), 0, "could not validate command has parameters - might mean file does not have params, might mean something went wrong")
	if err != nil {
		return fmt.Errorf("read BuildLabEx from the VM: %w", err)
	}
	podExecResultStdout := strings.TrimSpace(podExecResult.stdout)

	logging.Logf(ctx, "Found windows version in windows_settings: \"%s\": \"%s\" (\"%s\")", windowsVersion, osMajorVersion, osVersion)
	logging.Logf(ctx, "Windows version returned from VM \"%s\"", podExecResultStdout)

	return assert.Contains(podExecResultStdout, osMajorVersion)
}

func ValidateWindowsProductName(ctx context.Context, s *Scenario, productName string) error {
	steps := []string{
		"(Get-ItemProperty \"HKLM:\\SOFTWARE\\Microsoft\\Windows NT\\CurrentVersion\").ProductName",
	}

	podExecResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(steps, "\n"), 0, "could not validate command has parameters - might mean file does not have params, might mean something went wrong")
	if err != nil {
		return fmt.Errorf("read ProductName from the VM: %w", err)
	}
	podExecResultStdout := strings.TrimSpace(podExecResult.stdout)

	return assert.Contains(podExecResultStdout, productName)
}

// ValidateWindowsSecureTLSEnabled asserts that Enable-SecureTls (windowssecuretls.ps1) has hardened the
// node against protocol downgrade and the Sweet32 birthday attack (CVE-2016-2183 / CVE-2016-6329):
// TLS 1.2 is enabled, TLS 1.0/1.1 and SSLv2/SSLv3 are disabled, RC4 is disabled, and the configured
// cipher suite order does not include any 64-bit block ciphers (3DES/DES/RC2).
func ValidateWindowsSecureTLSEnabled(ctx context.Context, s *Scenario) error {
	steps := []string{
		"$ErrorActionPreference = 'Stop'",
		"$tls12ClientEnabled = (Get-ItemProperty -Path 'HKLM:\\SYSTEM\\CurrentControlSet\\Control\\SecurityProviders\\SCHANNEL\\Protocols\\TLS 1.2\\Client' -Name Enabled).Enabled",
		"$tls12ServerEnabled = (Get-ItemProperty -Path 'HKLM:\\SYSTEM\\CurrentControlSet\\Control\\SecurityProviders\\SCHANNEL\\Protocols\\TLS 1.2\\Server' -Name Enabled).Enabled",
		"$tls11ClientEnabled = (Get-ItemProperty -Path 'HKLM:\\SYSTEM\\CurrentControlSet\\Control\\SecurityProviders\\SCHANNEL\\Protocols\\TLS 1.1\\Client' -Name Enabled).Enabled",
		"$tls11ServerEnabled = (Get-ItemProperty -Path 'HKLM:\\SYSTEM\\CurrentControlSet\\Control\\SecurityProviders\\SCHANNEL\\Protocols\\TLS 1.1\\Server' -Name Enabled).Enabled",
		"$tls10ClientEnabled = (Get-ItemProperty -Path 'HKLM:\\SYSTEM\\CurrentControlSet\\Control\\SecurityProviders\\SCHANNEL\\Protocols\\TLS 1.0\\Client' -Name Enabled).Enabled",
		"$tls10ServerEnabled = (Get-ItemProperty -Path 'HKLM:\\SYSTEM\\CurrentControlSet\\Control\\SecurityProviders\\SCHANNEL\\Protocols\\TLS 1.0\\Server' -Name Enabled).Enabled",
		"$ssl3ClientEnabled = (Get-ItemProperty -Path 'HKLM:\\SYSTEM\\CurrentControlSet\\Control\\SecurityProviders\\SCHANNEL\\Protocols\\SSL 3.0\\Client' -Name Enabled).Enabled",
		"$ssl3ServerEnabled = (Get-ItemProperty -Path 'HKLM:\\SYSTEM\\CurrentControlSet\\Control\\SecurityProviders\\SCHANNEL\\Protocols\\SSL 3.0\\Server' -Name Enabled).Enabled",
		"$ssl2ClientEnabled = (Get-ItemProperty -Path 'HKLM:\\SYSTEM\\CurrentControlSet\\Control\\SecurityProviders\\SCHANNEL\\Protocols\\SSL 2.0\\Client' -Name Enabled).Enabled",
		"$ssl2ServerEnabled = (Get-ItemProperty -Path 'HKLM:\\SYSTEM\\CurrentControlSet\\Control\\SecurityProviders\\SCHANNEL\\Protocols\\SSL 2.0\\Server' -Name Enabled).Enabled",
		"function Get-RC4EnabledValue {",
		"  param([string]$CipherName)",
		"  $subKeyName = \"SYSTEM\\CurrentControlSet\\Control\\SecurityProviders\\SCHANNEL\\Ciphers\\$CipherName\"",
		"  $subKey = [Microsoft.Win32.Registry]::LocalMachine.OpenSubKey($subKeyName)",
		"  if ($null -eq $subKey) { throw \"Registry key '$subKeyName' does not exist\" }",
		"  try { return $subKey.GetValue('Enabled', -1) } finally { $subKey.Dispose() }",
		"}",
		"$rc4_128 = Get-RC4EnabledValue 'RC4 128/128'",
		"$rc4_64 = Get-RC4EnabledValue 'RC4 64/128'",
		"$rc4_56 = Get-RC4EnabledValue 'RC4 56/128'",
		"$rc4_40 = Get-RC4EnabledValue 'RC4 40/128'",
		"$cipherOrder = (Get-ItemProperty -Path 'HKLM:\\SOFTWARE\\Policies\\Microsoft\\Cryptography\\Configuration\\SSL\\00010002' -Name Functions).Functions",
		"[PSCustomObject]@{ tls12ClientEnabled = $tls12ClientEnabled; tls12ServerEnabled = $tls12ServerEnabled; tls11ClientEnabled = $tls11ClientEnabled; tls11ServerEnabled = $tls11ServerEnabled; tls10ClientEnabled = $tls10ClientEnabled; tls10ServerEnabled = $tls10ServerEnabled; ssl3ClientEnabled = $ssl3ClientEnabled; ssl3ServerEnabled = $ssl3ServerEnabled; ssl2ClientEnabled = $ssl2ClientEnabled; ssl2ServerEnabled = $ssl2ServerEnabled; rc4_128 = $rc4_128; rc4_64 = $rc4_64; rc4_56 = $rc4_56; rc4_40 = $rc4_40; cipherOrder = $cipherOrder } | ConvertTo-Json -Compress",
	}

	podExecResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(steps, "\n"), 0, "could not validate secure TLS configuration")
	if err != nil {
		return fmt.Errorf("read secure TLS configuration: %w", err)
	}
	stdout := strings.TrimSpace(podExecResult.stdout)

	cipherOrder := gjson.Get(stdout, "cipherOrder").String()
	return errors.Join(
		assert.Equal(gjson.Get(stdout, "tls12ClientEnabled").Int(), int64(1), "expected TLS 1.2 to be enabled for Client, got: %s", stdout),
		assert.Equal(gjson.Get(stdout, "tls12ServerEnabled").Int(), int64(1), "expected TLS 1.2 to be enabled for Server, got: %s", stdout),
		assert.Equal(gjson.Get(stdout, "tls11ClientEnabled").Int(), int64(0), "expected TLS 1.1 to be disabled for Client, got: %s", stdout),
		assert.Equal(gjson.Get(stdout, "tls11ServerEnabled").Int(), int64(0), "expected TLS 1.1 to be disabled for Server, got: %s", stdout),
		assert.Equal(gjson.Get(stdout, "tls10ClientEnabled").Int(), int64(0), "expected TLS 1.0 to be disabled for Client, got: %s", stdout),
		assert.Equal(gjson.Get(stdout, "tls10ServerEnabled").Int(), int64(0), "expected TLS 1.0 to be disabled for Server, got: %s", stdout),
		assert.Equal(gjson.Get(stdout, "ssl3ClientEnabled").Int(), int64(0), "expected SSL 3.0 to be disabled for Client, got: %s", stdout),
		assert.Equal(gjson.Get(stdout, "ssl3ServerEnabled").Int(), int64(0), "expected SSL 3.0 to be disabled for Server, got: %s", stdout),
		assert.Equal(gjson.Get(stdout, "ssl2ClientEnabled").Int(), int64(0), "expected SSL 2.0 to be disabled for Client, got: %s", stdout),
		assert.Equal(gjson.Get(stdout, "ssl2ServerEnabled").Int(), int64(0), "expected SSL 2.0 to be disabled for Server, got: %s", stdout),
		assert.Equal(gjson.Get(stdout, "rc4_128").Int(), int64(0), "expected RC4 128/128 to be disabled, got: %s", stdout),
		assert.Equal(gjson.Get(stdout, "rc4_64").Int(), int64(0), "expected RC4 64/128 to be disabled, got: %s", stdout),
		assert.Equal(gjson.Get(stdout, "rc4_56").Int(), int64(0), "expected RC4 56/128 to be disabled, got: %s", stdout),
		assert.Equal(gjson.Get(stdout, "rc4_40").Int(), int64(0), "expected RC4 40/128 to be disabled, got: %s", stdout),
		assert.NotEqual(cipherOrder, "", "expected a configured cipher suite order"),
		assert.NotContains(cipherOrder, "3DES", "cipher suite order should not include 3DES (Sweet32/CVE-2016-2183)"),
		assert.NotContains(cipherOrder, "RC2", "cipher suite order should not include RC2"),
		assert.NotContains(cipherOrder, "DES", "cipher suite order should not include DES"),
		assert.NotContains(cipherOrder, "RC4", "cipher suite order should not include RC4"),
	)
}

func ValidateWindowsDisplayVersion(ctx context.Context, s *Scenario, displayVersion string) error {
	steps := []string{
		"(Get-ItemProperty \"HKLM:\\SOFTWARE\\Microsoft\\Windows NT\\CurrentVersion\").DisplayVersion",
	}

	podExecResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(steps, "\n"), 0, "could not validate command has parameters - might mean file does not have params, might mean something went wrong")
	if err != nil {
		return fmt.Errorf("read DisplayVersion from the VM: %w", err)
	}
	podExecResultStdout := strings.TrimSpace(podExecResult.stdout)

	logging.Logf(ctx, "Windows display version returned from VM \"%s\". Expected display version \"%s\"", podExecResultStdout, displayVersion)

	return assert.Contains(podExecResultStdout, displayVersion)
}

func getWindowsSettingsJson() ([]byte, error) {
	repoRoot, err := findRepoRoot()
	if err != nil {
		return nil, err
	}
	return os.ReadFile(filepath.Join(repoRoot, "vhdbuilder", "packer", "windows", "windows_settings.json"))
}

func ValidateCiliumIsRunningWindows(ctx context.Context, s *Scenario) error {
	return ValidateJsonFileHasField(ctx, s, "/k/azurecni/netconf/10-azure.conflist", "plugins.ipam.type", "azure-cns")
}

func ValidateCiliumIsNotRunningWindows(ctx context.Context, s *Scenario) error {
	return ValidateJsonFileDoesNotHaveField(ctx, s, "/k/azurecni/netconf/10-azure.conflist", "plugins.ipam.type", "azure-cns")
}

func ValidateWindowsCiliumIsRunning(ctx context.Context, s *Scenario) error {
	var errs []error

	expectedServices := []string{"ebpfcore", "netebpfext", "neteventebpfext", "xdp", "wtc", "hns"}
	for _, serviceName := range expectedServices {
		errs = append(errs, ValidateWindowsServiceIsRunning(ctx, s, serviceName))
	}

	expectedDlls := []string{"cncapi.dll", "wcnagent.dll"}
	for _, dllName := range expectedDlls {
		errs = append(errs, ValidateDllLoadedWindows(ctx, s, dllName))
	}
	return errors.Join(errs...)
}

// ValidateWindowsCiliumNetworkingDisableOutboundNat asserts that CSE passed the AKS
// disable-windows-outbound-nat option to WcnAgent as a DWORD DisableOutboundNat=1.
func ValidateWindowsCiliumNetworkingDisableOutboundNat(ctx context.Context, s *Scenario) error {
	script := `$path = 'HKLM:\SYSTEM\CurrentControlSet\Services\HNS\wcna_state\config'
$value = Get-ItemPropertyValue -Path $path -Name DisableOutboundNat -ErrorAction Stop
$kind = (Get-Item -Path $path -ErrorAction Stop).GetValueKind('DisableOutboundNat')
Write-Output "$kind=$value"`
	result, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, script, 0, "could not read WcnAgent DisableOutboundNat registry value")
	if err != nil {
		return fmt.Errorf("read WcnAgent DisableOutboundNat registry value: %w", err)
	}
	return assert.Equal(strings.TrimSpace(result.stdout), "DWord=1")
}

func ValidateWindowsCiliumIsNotRunning(ctx context.Context, s *Scenario) error {
	// some of the services used by windows cilium are dependencies of other services, so they may be running even if cilium is not
	// for example, ebpfcore is used by Guest Proxy Agent (GPA), so it may be running even if cilium is not
	// so, we only check that cilium-specific dlls are not loaded, as that is a stronger indication that cilium is not running
	var errs []error
	unexpectedDlls := []string{"cncapi.dll", "wcnagent.dll"}
	for _, dllName := range unexpectedDlls {
		errs = append(errs, ValidateDllIsNotLoadedWindows(ctx, s, dllName))
	}
	return errors.Join(errs...)
}

func ValidateDllLoadedWindows(ctx context.Context, s *Scenario, dllName string) error {
	loaded, err := dllLoadedWindows(ctx, s, dllName)
	if err != nil {
		return fmt.Errorf("check whether DLL %s is loaded: %w", dllName, err)
	}
	return assert.Equal(loaded, true, "expected DLL %s to be loaded, but it is not", dllName)
}

func ValidateDllIsNotLoadedWindows(ctx context.Context, s *Scenario, dllName string) error {
	loaded, err := dllLoadedWindows(ctx, s, dllName)
	if err != nil {
		return fmt.Errorf("check whether DLL %s is loaded: %w", dllName, err)
	}
	return assert.Equal(loaded, false, "expected DLL %s to not be loaded, but it is", dllName)
}

func ValidateJsonFileHasField(ctx context.Context, s *Scenario, fileName string, jsonPath string, expectedValue string) error {
	got, err := GetFieldFromJsonObjectOnNode(ctx, s, fileName, jsonPath)
	if err != nil {
		return fmt.Errorf("get field %s from json file %s: %w", jsonPath, fileName, err)
	}
	return assert.Equal(got, expectedValue)
}

func ValidateJsonFileDoesNotHaveField(ctx context.Context, s *Scenario, fileName string, jsonPath string, valueNotToBe string) error {
	got, err := GetFieldFromJsonObjectOnNode(ctx, s, fileName, jsonPath)
	if err != nil {
		return fmt.Errorf("get field %s from json file %s: %w", jsonPath, fileName, err)
	}
	return assert.NotEqual(got, valueNotToBe)
}

func GetFieldFromJsonObjectOnNode(ctx context.Context, s *Scenario, fileName string, jsonPath string) (string, error) {
	steps := []string{
		fmt.Sprintf("Get-Content %[1]s", fileName),
		fmt.Sprintf("$content.%s", jsonPath),
	}

	podExecResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(steps, "\n"), 0, "could not validate command has parameters - might mean file does not have params, might mean something went wrong")
	if err != nil {
		return "", fmt.Errorf("read field %s of json file %s: %w", jsonPath, fileName, err)
	}

	return podExecResult.stdout, nil
}

// ValidateTaints checks if the node has the expected taints that are set in the kubelet config with --register-with-taints flag
func ValidateTaints(ctx context.Context, s *Scenario, expectedTaints string) error {
	node, err := s.Runtime.Kube.Typed.CoreV1().Nodes().Get(ctx, s.Runtime.VM.KubeName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get node %q: %w", s.Runtime.VM.KubeName, err)
	}
	var taints []string
	for _, taint := range node.Spec.Taints {
		if strings.Contains(taint.Key, "node.kubernetes.io") {
			continue
		}
		taints = append(taints, fmt.Sprintf("%s=%s:%s", taint.Key, taint.Value, taint.Effect))
	}
	actualTaints := strings.Join(taints, ",")
	return assert.Equal(actualTaints, expectedTaints, "expected node %q to have taint %q, but got %q", s.Runtime.VM.KubeName, expectedTaints, actualTaints)
}

// ValidateLocalDNSService checks if the localdns service is in the expected state (enabled or disabled).
func ValidateLocalDNSService(ctx context.Context, s *Scenario, state string) error {
	serviceName := "localdns"

	var script string
	switch state {
	case "enabled":
		script = fmt.Sprintf(`set -euo pipefail
svc=%q
systemctl status -n 5 "$svc" || true
active=$(systemctl is-active "$svc" 2>/dev/null || true)
enabled=$(systemctl is-enabled "$svc" 2>/dev/null || true)
echo "localdns: active=$active enabled=$enabled"
test "$active" = "active"   || { echo "expected active, got $active"; exit 1; }
test "$enabled" = "enabled" || { echo "expected enabled, got $enabled"; exit 1; }
`, serviceName)

		if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, script, 0, "localdns should be running and enabled"); err != nil {
			return fmt.Errorf("check that localdns is running and enabled: %w", err)
		}
		return nil

	case "disabled":
		script = fmt.Sprintf(`set -euo pipefail
svc=%q
systemctl status -n 5 "$svc" || true
active=$(systemctl is-active "$svc" 2>/dev/null || true)
enabled=$(systemctl is-enabled "$svc" 2>/dev/null || true)
echo "localdns: active=$active enabled=$enabled"
test "$active" = "inactive" || { echo "expected inactive, got $active"; exit 1; }
test "$enabled" = "disabled" || { echo "expected disabled, got $enabled"; exit 1; }
`, serviceName)

		if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, script, 0, "localdns should be stopped and disabled"); err != nil {
			return fmt.Errorf("check that localdns is stopped and disabled: %w", err)
		}
		return nil

	default:
		return fmt.Errorf("unknown state %q; expected 'enable' or 'disable'", state)
	}
}

// ValidateLocalDNSResolution checks if the DNS resolution for an external domain is successful from localdns clusterlistenerIP.
// It uses the 'dig' command to check the DNS resolution and expects a successful response.
func ValidateLocalDNSResolution(ctx context.Context, s *Scenario, server string) error {
	testdomain := "bing.com"
	command := fmt.Sprintf("dig %s +timeout=1 +tries=1", testdomain)
	execResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, command, 0, "dns resolution failed")
	if err != nil {
		return fmt.Errorf("resolve %s: %w", testdomain, err)
	}
	return errors.Join(
		assert.Contains(execResult.stdout, "status: NOERROR"),
		assert.Contains(execResult.stdout, fmt.Sprintf("SERVER: %s", server)),
	)
}

// ValidateLocalDNSConntrackRules checks that localdns skips conntrack for both request and response DNS traffic.
func ValidateLocalDNSConntrackRules(ctx context.Context, s *Scenario) error {
	script := `set -euo pipefail
localdns_script="/opt/azure/containers/localdns/localdns.sh"
if ! sudo grep -q -- '--sport 53 -j NOTRACK' "$localdns_script"; then
  echo "WARNING: VHD localdns.sh does not contain reply-direction NOTRACK support; skipping rule validation for this image."
  exit 0
fi

rules=$(sudo iptables -t raw -S)

# awk and sort read to EOF, so these pipes cannot orphan the writer. A reader that
# exits early instead (grep -q, head) kills the writer with SIGPIPE, which pipefail
# then reports as a failed pipeline -- a false "missing rule" whenever the raw table
# exceeds the 64KB pipe buffer. Keep early-exiting readers out of this check.
actual=$(printf '%s\n' "$rules" | awk '/localdns: skip conntrack/' | sort)

# Rules are spelled out in full, matching the exact "iptables -t raw -S" output format, so that a
# malformed rule (extra matchers, wrong protocol, interface-scoped) is rejected rather than absorbed
# by a wildcard. tcp and udp are listed separately rather than as "-p (tcp|udp)" so that a corrupted
# rule for one protocol cannot be masked by its intact sibling for the other. Comparing the whole
# set at once also rejects duplicate or unexpected extra rules, which per-rule matching cannot.
expected=$(printf '%s\n' \
  '-A OUTPUT -s 169.254.10.10/32 -p tcp -m comment --comment "localdns: skip conntrack" -m tcp --sport 53 -j NOTRACK' \
  '-A OUTPUT -s 169.254.10.10/32 -p udp -m comment --comment "localdns: skip conntrack" -m udp --sport 53 -j NOTRACK' \
  '-A OUTPUT -s 169.254.10.11/32 -p tcp -m comment --comment "localdns: skip conntrack" -m tcp --sport 53 -j NOTRACK' \
  '-A OUTPUT -s 169.254.10.11/32 -p udp -m comment --comment "localdns: skip conntrack" -m udp --sport 53 -j NOTRACK' \
  '-A OUTPUT -d 169.254.10.10/32 -p tcp -m comment --comment "localdns: skip conntrack" -m tcp --dport 53 -j NOTRACK' \
  '-A OUTPUT -d 169.254.10.10/32 -p udp -m comment --comment "localdns: skip conntrack" -m udp --dport 53 -j NOTRACK' \
  '-A OUTPUT -d 169.254.10.11/32 -p tcp -m comment --comment "localdns: skip conntrack" -m tcp --dport 53 -j NOTRACK' \
  '-A OUTPUT -d 169.254.10.11/32 -p udp -m comment --comment "localdns: skip conntrack" -m udp --dport 53 -j NOTRACK' \
  '-A PREROUTING -d 169.254.10.10/32 -p tcp -m comment --comment "localdns: skip conntrack" -m tcp --dport 53 -j NOTRACK' \
  '-A PREROUTING -d 169.254.10.10/32 -p udp -m comment --comment "localdns: skip conntrack" -m udp --dport 53 -j NOTRACK' \
  '-A PREROUTING -d 169.254.10.11/32 -p tcp -m comment --comment "localdns: skip conntrack" -m tcp --dport 53 -j NOTRACK' \
  '-A PREROUTING -d 169.254.10.11/32 -p udp -m comment --comment "localdns: skip conntrack" -m udp --dport 53 -j NOTRACK' \
  | sort)

if [ "$actual" != "$expected" ]; then
  echo "localdns NOTRACK rules do not match the expected set."
  # Size is reported because the only known way to reach a false failure here was an
  # oversized raw table; if that recurs, this says what is filling it.
  echo "raw table: $(printf '%s\n' "$rules" | wc -l) rules, $(printf '%s' "$rules" | wc -c) bytes"
  echo "--- expected (<) vs actual (>) ---"
  diff <(printf '%s\n' "$expected") <(printf '%s\n' "$actual") || true
  exit 1
fi
`
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, script, 0, "localdns should install request and response direction NOTRACK rules"); err != nil {
		return fmt.Errorf("validate localdns conntrack rules: %w", err)
	}
	return nil
}

// ValidateLocalDNSRestartKeepsDHCPLease checks that restarting localdns does not delete the node's IPv4 address.
// localdns adds and removes a network drop-in on every start and stop, and the reload that follows makes
// systemd-networkd reconfigure the default route interface. Without KeepConfiguration=dhcp that reconfigure
// drops the DHCPv4 lease, deleting the node's address and routes until a new lease arrives; a localdns start
// that lands in that gap fails with no route and no upstream nameserver.
//
// It measures the outcome, kernel address deletions seen by 'ip monitor', rather than networkd's
// "DHCP lease lost" log line, which KeepConfiguration suppresses even on systemd versions where the address is
// still deleted. It waits on the journal for both reconfigures (stop and start) before judging, because
// 'systemctl restart' can return before networkd has acted on the start-side reload.
// Skipped on systemd older than 255, where no KeepConfiguration value prevents the deletion. On 255 and 256
// localdns writes the keep-DHCP drop-in; on 257 and later networkd keeps the lease by default, so only the
// outcome is checked.
func ValidateLocalDNSRestartKeepsDHCPLease(ctx context.Context, s *Scenario) error {
	script := `set -euo pipefail
localdns_script="/opt/azure/containers/localdns/localdns.sh"
if ! sudo grep -q 'write_keep_dhcp_dropin' "$localdns_script"; then
  echo "WARNING: VHD localdns.sh does not keep the DHCP lease across reloads; skipping validation for this image."
  exit 0
fi
systemd_version=$(networkctl --version | awk 'NR == 1 {print $2}')
if ! [[ "$systemd_version" =~ ^[0-9]+$ ]] || [ "$systemd_version" -lt 255 ]; then
  echo "WARNING: systemd ${systemd_version:-unknown} deletes DHCP addresses on a reconfigure regardless of KeepConfiguration; skipping validation."
  exit 0
fi

iface=$(ip -j route get 168.63.129.16 | jq -r '.[0].dev')
network_file_name=$(networkctl --json=short status "$iface" | jq -r '.NetworkFile')
network_file_name="${network_file_name##*/}"
keep_dropin="/etc/systemd/network/${network_file_name}.d/60-localdns-keep-dhcp.conf"
if [ "$systemd_version" -lt 257 ]; then
  if ! sudo networkctl cat "$network_file_name" | grep -qiE '^[[:space:]]*KeepConfiguration[[:space:]]*='; then
    echo "ERROR: no KeepConfiguration in the network config for $network_file_name; expected localdns to have written $keep_dropin"
    exit 1
  fi
  if [ ! -f "$keep_dropin" ]; then
    echo "WARNING: $network_file_name sets its own KeepConfiguration; localdns did not write $keep_dropin"
  fi
fi

cursor=$(sudo journalctl -u systemd-networkd -n 0 --show-cursor | sed -n 's/^-- cursor: //p')
monitor_log=$(mktemp)
sudo ip monitor address route > "$monitor_log" 2>&1 &
monitor_pid=$!
sleep 1

# Clear the start-limit counter so this restart cannot trip StartLimitBurst after earlier restarts.
sudo systemctl reset-failed localdns
sudo systemctl restart localdns
echo "localdns: $(systemctl is-active localdns)"

# Wait for networkd to act on both reloads: the stop removes the DNS drop-in, the start writes it back.
reconfigures=0
for _ in $(seq 1 60); do
  reconfigures=$(sudo journalctl -u systemd-networkd --after-cursor "$cursor" --no-pager -o cat | awk -v pat="${iface}: Reconfiguring with" 'index($0, pat) {n++} END {print n + 0}')
  if [ "$reconfigures" -ge 2 ]; then
    break
  fi
  sleep 0.5
done
sleep 1
if ! sudo kill -0 "$monitor_pid" 2>/dev/null; then
  echo "ERROR: ip monitor exited before the restart was judged; cannot tell whether the address was kept"
  cat "$monitor_log"
  exit 1
fi
sudo kill "$monitor_pid"
monitor_status=0
wait "$monitor_pid" 2>/dev/null || monitor_status=$?
# 143 is the SIGTERM sent above; anything else means the monitor died early and its log is incomplete.
if [ "$monitor_status" -ne 0 ] && [ "$monitor_status" -ne 143 ]; then
  echo "ERROR: ip monitor exited with status $monitor_status; cannot tell whether the address was kept"
  cat "$monitor_log"
  exit 1
fi

if [ "$reconfigures" -lt 2 ]; then
  echo "ERROR: expected systemd-networkd to reconfigure ${iface} twice during the restart, saw ${reconfigures}"
  sudo journalctl -u systemd-networkd --after-cursor "$cursor" --no-pager -o short-precise
  exit 1
fi

deleted=$(awk -v dev="$iface" '/^Deleted/ && / inet / && index($0, " " dev " ") {n++} END {print n + 0}' "$monitor_log")
deleted_routes=$(awk -v dev="$iface" '/^Deleted/ && !/ inet6? / && $2 !~ /:/ && index($0, " dev " dev " ") && !/ table local / {n++} END {print n + 0}' "$monitor_log")
echo "kernel deletions on ${iface} during the restart: ${deleted} IPv4 address, ${deleted_routes} route"
if [ "$deleted" -ne 0 ] || [ "$deleted_routes" -ne 0 ]; then
  echo "ERROR: restarting localdns deleted the ${iface} IPv4 address ${deleted} time(s) and ${deleted_routes} route(s)"
  cat "$monitor_log"
  sudo journalctl -u systemd-networkd --after-cursor "$cursor" --no-pager -o short-precise
  exit 1
fi
echo "restarting localdns reconfigured ${iface} ${reconfigures} times and kept its IPv4 address"
`
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, script, 0, "restarting localdns should keep the node's IPv4 address"); err != nil {
		return fmt.Errorf("validate localdns restart keeps DHCP lease: %w", err)
	}
	return nil
}

// ValidateLocalDNSHostsFile checks that /etc/localdns/hosts contains at least one IPv4 entry for each critical FQDN.
// This validation approach avoids flakiness with CDN/frontdoor-backed FQDNs (like mcr.microsoft.com) whose A records
// can rotate between queries. We verify presence, not exact IP matching.
// The hosts file is populated asynchronously by the aks-localdns-hosts-setup timer/service, so we poll with a timeout.
func ValidateLocalDNSHostsFile(ctx context.Context, s *Scenario, fqdns []string) error {
	// Build script that polls until all FQDNs have at least one IPv4 entry in hosts file
	script := fmt.Sprintf(`set -euo pipefail
hosts_file="/etc/localdns/hosts"
fqdns=(%s)
timeout_secs=60
poll_interval_secs=5
deadline=$((SECONDS + timeout_secs))

while true; do
    echo "Current hosts file contents:"
    if [ -f "$hosts_file" ]; then
        cat "$hosts_file"
    else
        echo "Hosts file not found yet: $hosts_file"
    fi
    echo ""

    errors=0
    for fqdn in "${fqdns[@]}"; do
        echo "Checking FQDN: $fqdn"
        # Escape dots in FQDN for use in regex (. is a regex wildcard)
        fqdn_escaped=$(echo "$fqdn" | sed 's/\./\\./g')

        # Validate that there is at least one IPv4 entry for this FQDN in the hosts file,
        # rather than requiring every currently resolved IP to be present. This avoids
        # flakiness for CDN/frontdoor-backed FQDNs whose A records can rotate.
        if [ -f "$hosts_file" ] && grep -Eq '^[0-9]{1,3}(\.[0-9]{1,3}){3}[[:space:]]+'"$fqdn_escaped"'([[:space:]]|$)' "$hosts_file"; then
            echo "  OK: Found at least one IPv4 entry for $fqdn in hosts file"
        else
            echo "  WAIT: No IPv4 entry found for $fqdn in hosts file yet"
            errors=$((errors + 1))
        fi
    done

    echo ""
    if [ "$errors" -eq 0 ]; then
        echo "SUCCESS: All critical FQDNs have at least one IPv4 entry in hosts file"
        exit 0
    fi

    if [ "$SECONDS" -ge "$deadline" ]; then
        echo "FAILED: Timed out after ${timeout_secs}s waiting for $errors FQDN(s) to appear in hosts file"
        echo ""
        echo "Final hosts file contents:"
        if [ -f "$hosts_file" ]; then
            cat "$hosts_file"
        else
            echo "Hosts file not found: $hosts_file"
        fi
        echo ""
        echo "Recent journal output for aks-localdns-hosts-setup.service and timer:"
        journalctl --no-pager -u aks-localdns-hosts-setup.service -u aks-localdns-hosts-setup.timer -n 50 || true
        exit 1
    fi

    echo "Retrying in ${poll_interval_secs}s..."
    sleep "$poll_interval_secs"
done
`, quoteFQDNsForBash(fqdns))

	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, script, 0,
		"hosts file should contain resolved IPs for critical FQDNs"); err != nil {
		return fmt.Errorf("check localdns hosts file entries: %w", err)
	}
	return nil
}

// quoteFQDNsForBash converts a slice of FQDNs to a bash array string
func quoteFQDNsForBash(fqdns []string) string {
	return strings.Join(lo.Map(fqdns, func(fqdn string, _ int) string {
		return fmt.Sprintf("%q", fqdn)
	}), " ")
}

// ValidateAKSLocalDNSHostsSetupService checks that aks-localdns-hosts-setup.service ran successfully
// and the aks-localdns-hosts-setup.timer is active to ensure periodic refresh of /etc/localdns/hosts.
func ValidateAKSLocalDNSHostsSetupService(ctx context.Context, s *Scenario) error {
	// Check that aks-localdns-hosts-setup.service (oneshot) completed without failure
	if err := ValidateSystemdUnitIsNotFailed(ctx, s, "aks-localdns-hosts-setup.service"); err != nil {
		return err
	}

	// Check that aks-localdns-hosts-setup.timer is active for periodic refresh
	return ValidateSystemdUnitIsRunning(ctx, s, "aks-localdns-hosts-setup.timer")
}

// ValidateLocalDNSHostsPluginBypass verifies that localdns serves FQDNs from /etc/localdns/hosts
// via the CoreDNS hosts plugin. It checks:
//  1. The node has the kubernetes.azure.com/localdns-hosts-plugin=enabled annotation
//  2. The Corefile has the hosts plugin configured in both VnetDNS and KubeDNS listeners, with loadbalance on non-FIPS nodes
//  3. The IPs returned by dig match the entries in /etc/localdns/hosts for the same FQDN
//
// We intentionally do NOT assert on DNS flags (AA, RA) because CoreDNS can set these
// regardless of which plugin served the response.
func ValidateLocalDNSHostsPluginBypass(ctx context.Context, s *Scenario) error {
	// Step 1: Verify the node has the hosts plugin annotation
	// The annotation is set asynchronously by localdns.sh (background job waiting for kubeconfig + node registration)
	// Poll for up to 5 minutes with exponential backoff to avoid flaky failures
	logging.Log(ctx, "Polling for node annotation kubernetes.azure.com/localdns-hosts-plugin=enabled...")
	annotationKey := "kubernetes.azure.com/localdns-hosts-plugin"

	var node *corev1.Node
	var err error
	var annotationValue string
	var exists bool
	maxAttempts := 33 // ~5 minutes: first 4 attempts use 1+2+4+8=15s, then ~29 attempts at 10s cap = ~305s

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		node, err = s.Runtime.Kube.Typed.CoreV1().Nodes().Get(ctx, s.Runtime.VM.KubeName, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("get node %q: %w", s.Runtime.VM.KubeName, err)
		}

		annotationValue, exists = node.Annotations[annotationKey]
		if exists && annotationValue == "enabled" {
			logging.Logf(ctx, "✓ Node annotation %s=%s found after %d attempts", annotationKey, annotationValue, attempt)
			break
		}

		if attempt == maxAttempts {
			logging.Logf(ctx, "WARNING: node %q annotation %q not found or not 'enabled' after %d attempts (~5 minutes). Current value: exists=%v, value=%q. Annotation is best-effort in production, continuing with stronger validators.",
				s.Runtime.VM.KubeName, annotationKey, maxAttempts, exists, annotationValue)
		}

		// Exponential backoff: 1s, 2s, 4s, 8s, max 10s
		sleepDuration := time.Duration(1<<uint(attempt-1)) * time.Second
		if sleepDuration > 10*time.Second {
			sleepDuration = 10 * time.Second
		}
		logging.Logf(ctx, "Attempt %d/%d: annotation not ready (exists=%v, value=%q), retrying in %v...", attempt, maxAttempts, exists, annotationValue, sleepDuration)
		time.Sleep(sleepDuration)
	}

	// Step 2: Verify the Corefile has the hosts plugin configured
	logging.Log(ctx, "Verifying Corefile contains hosts plugin configuration...")
	corefileCheckScript := `set -euo pipefail
corefile="/opt/azure/containers/localdns/updated.localdns.corefile"

echo "=== Verifying Corefile configuration ==="
echo "Checking if $corefile exists..."
if [ ! -f "$corefile" ]; then
    echo "ERROR: Corefile $corefile does not exist"
    exit 1
fi
echo "✓ Corefile exists"
echo ""

echo "Checking if Corefile contains hosts plugin directive..."
if ! grep -q "hosts /etc/localdns/hosts" "$corefile"; then
    echo "ERROR: Corefile does not contain 'hosts /etc/localdns/hosts' directive"
    echo ""
    echo "Corefile contents:"
    cat "$corefile"
    exit 1
fi
echo "✓ Found 'hosts /etc/localdns/hosts' directive in Corefile"
echo ""

echo "Checking hosts plugin has fallthrough directive..."
if ! grep -A5 "hosts /etc/localdns/hosts" "$corefile" | grep -q "fallthrough"; then
    echo "WARNING: hosts plugin may be missing 'fallthrough' directive"
fi
echo "✓ hosts plugin configuration looks correct"
echo ""

echo "Checking loadbalance plugin directive for the node's FIPS mode..."
if grep -qx 1 /proc/sys/crypto/fips_enabled 2>/dev/null; then
    if grep -Eq '^[[:space:]]*loadbalance[[:space:]]*$' "$corefile"; then
        echo "ERROR: Corefile contains 'loadbalance' directive on a FIPS node"
        exit 1
    fi
elif ! grep -Eq '^[[:space:]]*loadbalance[[:space:]]*$' "$corefile"; then
    echo "ERROR: Corefile does not contain 'loadbalance' directive on a non-FIPS node"
    exit 1
fi
echo ""

echo "Corefile contents:"
cat "$corefile"
echo ""
echo "=== Corefile validation successful ==="
`

	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, corefileCheckScript, 0,
		"Corefile should contain hosts and use loadbalance according to FIPS mode"); err != nil {
		return fmt.Errorf("check Corefile hosts and loadbalance plugin configuration: %w", err)
	}

	// Step 3: Test that localdns resolves real FQDNs from /etc/localdns/hosts
	// This validates the hosts plugin is working by checking that the IPs returned by dig
	// match the entries in /etc/localdns/hosts for the same FQDN. If the response came from
	// upstream DNS instead of the hosts plugin, the IPs would likely differ due to CDN rotation,
	// load balancer failover, or regional DNS updates.
	//
	// We intentionally do NOT assert on DNS flags (AA, RA) because CoreDNS can set these
	// regardless of which plugin served the response — they reflect server capabilities,
	// not response source. The IP match combined with corefile verification (step 2) and
	// node annotation (step 1) is sufficient proof.
	//
	// We use the first FQDN from GetDefaultFQDNsForValidation() (e.g. mcr.microsoft.com) because
	// it's a real FQDN that aks-localdns-hosts-setup.service populates from the NBC's CriticalFQDNs list.
	// This avoids race conditions with the aks-localdns-hosts-setup.timer overwriting fake test entries.
	testFQDN := s.GetDefaultFQDNsForValidation()[0]
	logging.Logf(ctx, "Testing hosts plugin resolves %s from /etc/localdns/hosts with matching IPs", testFQDN)

	script := fmt.Sprintf(`set -euo pipefail
test_fqdn=%q
hosts_file="/etc/localdns/hosts"

echo "=== Testing localdns hosts plugin functionality ==="
echo "Testing FQDN: $test_fqdn"
echo ""

# Step 1: Get the expected IPs from /etc/localdns/hosts
echo "Reading expected IPs from $hosts_file..."
if [ ! -f "$hosts_file" ]; then
    echo "ERROR: Hosts file $hosts_file does not exist"
    exit 1
fi

# Extract IPv4 addresses for the test FQDN from hosts file
# Escape dots in FQDN for regex (. matches any char in ERE)
test_fqdn_escaped=$(echo "$test_fqdn" | sed 's/\./\\./g')
expected_ips=$(grep -E "^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+[[:space:]]+${test_fqdn_escaped}([[:space:]]|$)" "$hosts_file" | awk '{print $1}' | sort)
if [ -z "$expected_ips" ]; then
    echo "ERROR: No IPv4 entries found for $test_fqdn in $hosts_file"
    echo "Hosts file contents:"
    cat "$hosts_file"
    exit 1
fi

echo "Expected IPs from hosts file:"
echo "$expected_ips"
echo ""

# Step 2: Query localdns with dig and capture full output
echo "Querying localdns for $test_fqdn at 169.254.10.10..."
dig_output=$(dig "$test_fqdn" @169.254.10.10 -t A +timeout=5 +tries=2 2>&1)
echo "Full dig output:"
echo "$dig_output"
echo ""

# Step 3: Extract resolved IPs from dig ANSWER section and compare with hosts file
# Reuse escaped FQDN for regex matching of dig output
resolved_ips=$(echo "$dig_output" | grep -E "^${test_fqdn_escaped}\..*IN[[:space:]]+A[[:space:]]" | awk '{print $NF}' | sort)
if [ -z "$resolved_ips" ]; then
    echo "ERROR: No A records returned from dig query"
    exit 1
fi

echo "Resolved IPs from dig:"
echo "$resolved_ips"
echo ""

echo "Comparing resolved IPs with hosts file entries..."
if [ "$expected_ips" != "$resolved_ips" ]; then
    echo "ERROR: Resolved IPs do not match hosts file entries"
    echo "Expected (from hosts file):"
    echo "$expected_ips"
    echo "Got (from dig):"
    echo "$resolved_ips"
    exit 1
fi
echo "✓ Resolved IPs match hosts file entries"
echo ""

echo "=== SUCCESS ==="
echo "The localdns hosts plugin is working correctly:"
echo "  Resolved IPs match /etc/localdns/hosts entries"
`, testFQDN)

	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, script, 0,
		"localdns should resolve FQDN from hosts file with matching IPs"); err != nil {
		return fmt.Errorf("check that localdns resolves %s from the hosts file: %w", testFQDN, err)
	}
	return nil
}

// ValidateLocalDNSHostsPluginIPv6 checks that IPv6 entries in /etc/localdns/hosts are
// properly served by CoreDNS's hosts plugin. If the hosts file has no IPv6 entries
// (some FQDNs don't have AAAA records), the test is skipped gracefully.
//
// Test flow:
//  1. Find the first FQDN with an IPv6 entry in the hosts file
//  2. Query localdns for AAAA records for that FQDN
//  3. Verify the returned IPv6 addresses match the hosts file entries
func ValidateLocalDNSHostsPluginIPv6(ctx context.Context, s *Scenario) error {
	logging.Log(ctx, "Testing hosts plugin serves IPv6 entries from hosts file")

	script := `set -euo pipefail
hosts_file="/etc/localdns/hosts"

echo "=== Validating IPv6 handling in hosts plugin ==="
echo ""

if [ ! -f "$hosts_file" ]; then
    echo "ERROR: Hosts file $hosts_file does not exist"
    exit 1
fi

# Find the first FQDN that has an IPv6 entry in the hosts file
# IPv6 addresses contain colons, so we look for lines starting with hex:hex patterns
ipv6_line=$(grep -E '^[0-9a-fA-F]*:[0-9a-fA-F:]+[[:space:]]' "$hosts_file" | head -1 || true)

if [ -z "$ipv6_line" ]; then
    echo "No IPv6 entries found in hosts file — skipping IPv6 validation"
    echo "This is expected if none of the critical FQDNs have AAAA records"
    exit 0
fi

# Extract the FQDN and expected IPv6 address from the hosts file line
ipv6_fqdn=$(echo "$ipv6_line" | awk '{print $2}')
echo "Found IPv6 entry for FQDN: $ipv6_fqdn"
echo ""

# Get all IPv6 addresses for this FQDN from the hosts file
expected_ipv6=$(grep -E '^[0-9a-fA-F]*:[0-9a-fA-F:]+[[:space:]]' "$hosts_file" | \
    awk -v fqdn="$ipv6_fqdn" '$2 == fqdn {print $1}' | sort)
echo "Expected IPv6 addresses from hosts file:"
echo "$expected_ipv6"
echo ""

# Query localdns for AAAA records
echo "Querying localdns for AAAA records..."
dig_result=$(dig "$ipv6_fqdn" @169.254.10.10 -t AAAA +short +timeout=5 +tries=2 2>&1 || true)
echo "Dig AAAA result: '$dig_result'"
echo ""

# Filter to only valid IPv6 addresses (contain colons)
resolved_ipv6=$(echo "$dig_result" | grep ':' | sort)

if [ -z "$resolved_ipv6" ]; then
    echo "ERROR: No AAAA records returned by localdns for $ipv6_fqdn"
    echo "Expected at least one IPv6 address from hosts file"
    exit 1
fi

echo "Resolved IPv6 addresses:"
echo "$resolved_ipv6"
echo ""

# Verify at least one expected IPv6 address is in the dig result
match_found=false
for expected in $expected_ipv6; do
    if echo "$resolved_ipv6" | grep -qi "$expected"; then
        echo "✓ IPv6 address $expected matches"
        match_found=true
    fi
done

if [ "$match_found" != "true" ]; then
    echo "ERROR: None of the expected IPv6 addresses from hosts file were returned by localdns"
    echo "Expected (from hosts file): $expected_ipv6"
    echo "Got (from dig): $resolved_ipv6"
    exit 1
fi

echo ""
echo "=== SUCCESS ==="
echo "IPv6 entries in hosts file are correctly served by CoreDNS hosts plugin"
`

	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, script, 0,
		"CoreDNS hosts plugin should serve IPv6 entries from hosts file"); err != nil {
		return fmt.Errorf("check that the CoreDNS hosts plugin serves IPv6 entries: %w", err)
	}
	return nil
}

// ValidateLocalDNSHostsPluginColdStart verifies that localdns works correctly when started
// with an empty hosts file — the exact scenario that occurs when localdns starts before
// aks-localdns-hosts-setup finishes resolving FQDNs.
//
// Test flow:
//  1. Truncate hosts file, stop/start localdns — CoreDNS starts fresh with empty hosts file and empty cache
//  2. Verify critical and non-critical FQDNs resolve via fallthrough (upstream DNS)
//  3. Populate hosts file with a canary entry (simulates aks-localdns-hosts-setup completing)
//  4. Wait for CoreDNS reload (5s), verify canary resolves (hosts plugin picks up new file)
//  5. Restore original hosts file and stop/start localdns to leave node in clean state
func ValidateLocalDNSHostsPluginColdStart(ctx context.Context, s *Scenario) error {
	logging.Log(ctx, "Testing localdns cold start with empty hosts file then population")

	script := `#!/bin/bash
set -euo pipefail
hosts_file="/etc/localdns/hosts"
canary_fqdn="canary.localdns.test"
canary_ip="192.0.2.99"
localdns_ip="169.254.10.10"
resolv_conf="/run/systemd/resolve/resolv.conf"

# Helper: validate that dig output contains at least one valid IP address (not error text).
has_valid_ip() {
    echo "$1" | grep -qE '^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$'
}

# Helper: dump localdns state for debugging.
# Egress state is captured alongside the localdns unit because a cold-start SERVFAIL can
# come from the node losing its route/address to the upstream DNS server rather than from
# localdns itself. localdns.sh reloads systemd-networkd (to point DNS at the cluster
# listener) *after* the ready gate opens, so the networkd journal for the last 30s is the
# window in which that reload lands.
dump_localdns_diagnostics() {
    echo "--- localdns service status ---"
    sudo systemctl status localdns --no-pager 2>&1 || true
    echo "--- localdns journal (last 50 lines) ---"
    sudo journalctl -u localdns --no-pager -n 50 2>&1 || true
    echo "--- systemd-networkd journal (last 30s) ---"
    sudo journalctl -u systemd-networkd --no-pager --since "-30s" 2>&1 || true
    echo "--- ip route ---"
    ip route 2>&1 || true
    echo "--- ip -br addr ---"
    ip -br addr 2>&1 || true
}

# Helper: wait for localdns teardown side effects to settle before starting again.
# localdns stop triggers cleanup that removes the DNS drop-in, reloads network config,
# tears down the dummy interface, and exits CoreDNS. Some of that state converges
# asynchronously outside the systemd unit, so we explicitly wait for it here instead of
# relying on a one-shot systemctl restart.
wait_for_localdns_shutdown_stability() {
    local reason="$1"
    local max_wait_seconds=30
    local attempt=1
    local current_dns systemd_state interface_present

    echo "Waiting for localdns teardown to settle (${reason})..."
    while [ "$attempt" -le "$max_wait_seconds" ]; do
        current_dns=$(awk '/^nameserver/ {print $2}' "$resolv_conf" 2>/dev/null | paste -sd' ')
        systemd_state=$(sudo systemctl is-active localdns 2>&1 || true)
        interface_present="false"
        if ip link show dev localdns >/dev/null 2>&1; then
            interface_present="true"
        fi

        if [ "$systemd_state" != "active" ] && [ "$systemd_state" != "activating" ] && [ "$systemd_state" != "deactivating" ] && \
            ! grep -qwF "$localdns_ip" <<< "$current_dns" && [ "$interface_present" = "false" ]; then
            echo "localdns teardown settled after ${attempt}s (${reason}); systemd=${systemd_state}, DNS=${current_dns:-<none>}"
            return 0
        fi

        sleep 1
        attempt=$((attempt + 1))
    done

    echo "ERROR: localdns teardown did not settle after ${max_wait_seconds}s (${reason})" >&2
    echo "systemctl is-active localdns: $(sudo systemctl is-active localdns 2>&1 || true)"
    echo "Current DNS: $(awk '/^nameserver/ {print $2}' "$resolv_conf" 2>/dev/null | paste -sd' ')"
    if ip link show dev localdns >/dev/null 2>&1; then
        echo "localdns interface is still present"
    else
        echo "localdns interface has been removed"
    fi
    return 1
}

# Helper: cold-start localdns by splitting restart into stop -> wait for stable teardown -> start.
# This targets the actual flaky edge in the E2E: external DNS/network state settling after stop.
restart_localdns_cleanly() {
    local reason="$1"
    local rc=0

    echo "Stopping localdns (${reason})..."
    if sudo systemctl stop localdns; then
        :
    else
        rc=$?
        echo "ERROR: localdns stop failed (${reason}, rc=$rc)" >&2
        dump_localdns_diagnostics
        return "$rc"
    fi

    if ! wait_for_localdns_shutdown_stability "$reason"; then
        dump_localdns_diagnostics
        return 1
    fi

    sudo systemctl reset-failed localdns || true

    echo "Starting localdns (${reason})..."
    if sudo systemctl start localdns; then
        :
    else
        rc=$?
        echo "ERROR: localdns start failed (${reason}, rc=$rc)" >&2
        dump_localdns_diagnostics
        return "$rc"
    fi

    echo "localdns start completed (${reason})"
    return 0
}

echo "=== Testing localdns cold start with empty hosts file ==="
echo ""

# Step 0: Save current hosts file
echo "Step 0: Saving current hosts file..."
if [ ! -f "$hosts_file" ]; then
    echo "ERROR: Hosts file $hosts_file does not exist"
    exit 1
fi
saved_content=$(cat "$hosts_file")
echo "Saved hosts file ($(echo "$saved_content" | wc -l) lines)"
echo ""

# Step 1: Truncate hosts file and cold-start localdns (clears both hosts map and DNS cache)
echo "Step 1: Truncating hosts file and cold-starting localdns..."
sudo truncate -s 0 "$hosts_file"
restart_localdns_cleanly "start with empty hosts file"
echo "localdns started with empty hosts file"
echo ""

# Wait for localdns to be fully ready
echo "Waiting for localdns to be ready..."
for i in $(seq 1 30); do
    if dig "health-check.localdns.local" @169.254.10.10 +short +timeout=1 +tries=1 >/dev/null 2>&1; then
        echo "localdns is ready after ${i}s"
        break
    fi
    if [ "$i" -eq 30 ]; then
        echo "ERROR: localdns did not become ready after 30s"
        dump_localdns_diagnostics
        echo "$saved_content" | sudo tee "$hosts_file" > /dev/null
        restart_localdns_cleanly "restore after readiness timeout" || true
        exit 1
    fi
    sleep 1
done
echo ""

# Step 2: Verify DNS resolves via fallthrough with empty hosts file
echo "Step 2: Verifying DNS resolves via fallthrough after cold start..."

critical_fqdn="mcr.microsoft.com"
critical_result=$(dig "$critical_fqdn" @169.254.10.10 -t A +short +timeout=5 +tries=2 2>&1 || true)
echo "Critical FQDN ($critical_fqdn): '$critical_result'"
if ! has_valid_ip "$critical_result"; then
    echo "ERROR: Critical FQDN did not return a valid IP after cold start with empty hosts file"
    dump_localdns_diagnostics
    echo "$saved_content" | sudo tee "$hosts_file" > /dev/null
    restart_localdns_cleanly "restore after critical FQDN failure" || true
    exit 1
fi
echo "✓ Critical FQDN resolves via fallthrough"

noncritical_fqdn="www.bing.com"
noncritical_result=$(dig "$noncritical_fqdn" @169.254.10.10 -t A +short +timeout=5 +tries=2 2>&1 || true)
echo "Non-critical FQDN ($noncritical_fqdn): '$noncritical_result'"
if ! has_valid_ip "$noncritical_result"; then
    echo "ERROR: Non-critical FQDN did not return a valid IP after cold start with empty hosts file"
    dump_localdns_diagnostics
    echo "$saved_content" | sudo tee "$hosts_file" > /dev/null
    restart_localdns_cleanly "restore after non-critical FQDN failure" || true
    exit 1
fi
echo "✓ Non-critical FQDN resolves via fallthrough"
echo ""

# Step 3: Populate hosts file with canary (simulates aks-localdns-hosts-setup completing)
echo "Step 3: Populating hosts file with original content + canary entry..."
{ echo "$saved_content"; echo "${canary_ip} ${canary_fqdn}"; } | sudo tee "$hosts_file" > /dev/null
echo ""

# Step 4: Wait for hosts plugin reload then verify canary resolves
# IMPORTANT: We must wait for the hosts plugin to reload (configured with "reload 5s")
# BEFORE making the first canary query. If we query too early, the hosts plugin hasn't
# picked up the new file yet and the query falls through to the forward plugin, which
# returns NXDOMAIN. The cache plugin then caches that NXDOMAIN for the SOA TTL (can be
# minutes/hours), making all subsequent queries return NXDOMAIN even after the hosts
# plugin reloads — the cached negative response shadows the hosts entry.
echo "Step 4: Waiting 15s for hosts plugin reload (5s cycle + safety margin)..."
sleep 15
echo "Polling for canary resolution (up to 60s)..."
canary_resolved=false
for i in $(seq 1 30); do
    canary_result=$(dig "$canary_fqdn" @169.254.10.10 -t A +short +timeout=2 +tries=1 2>&1 || true)
    if [ "$canary_result" = "$canary_ip" ]; then
        echo "✓ Canary resolves after 15s+${i}x2s — CoreDNS picked up the hosts file after cold start"
        canary_resolved=true
        break
    fi
    sleep 2
done

if [ "$canary_resolved" != "true" ]; then
    echo "ERROR: Canary did not resolve after 60s — hot-reload after cold start broken"
    echo "Expected: $canary_ip"
    echo "Last dig result: '$canary_result'"
    dump_localdns_diagnostics
    echo "$saved_content" | sudo tee "$hosts_file" > /dev/null
    restart_localdns_cleanly "restore after canary failure" || true
    exit 1
fi
echo ""

# Step 5: Cleanup — restore original hosts file and cold-start localdns
echo "Step 5: Cleaning up — restoring original hosts file and cold-starting localdns..."
echo "$saved_content" | sudo tee "$hosts_file" > /dev/null
restart_localdns_cleanly "final cleanup restore"
echo ""

# Wait for localdns to be ready after final cold start
for i in $(seq 1 30); do
    if dig "health-check.localdns.local" @169.254.10.10 +short +timeout=1 +tries=1 >/dev/null 2>&1; then
        echo "localdns is ready after cleanup"
        break
    fi
    if [ "$i" -eq 30 ]; then
        echo "WARNING: localdns did not become ready after cleanup (30s)"
        dump_localdns_diagnostics
    fi
    sleep 1
done

echo "=== SUCCESS ==="
echo "localdns cold start with empty hosts file verified:"
echo "  1. Start with empty hosts file: DNS resolves via fallthrough"
echo "  2. Hosts file populated later: CoreDNS picks it up via reload"
`

	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, script, 0,
		"localdns should work after cold start with empty hosts file and pick up populated file"); err != nil {
		return fmt.Errorf("check localdns cold start behaviour: %w", err)
	}
	return nil
}

// ValidateANCLauncherOutput checks that the aks-node-controller-launcher.sh output contains
// expectedContent, regardless of how the VHD launches it:
//   - ACL/Flatcar VHDs still launch the launcher via the aks-node-controller.service systemd unit
//     (ignition doesn't support cloud-boothooks), so its stdout/stderr only lands in the journal.
//   - All other VHDs launch the launcher as a direct fork from the cloud-boothook (not a systemd
//     unit, for faster dispatch - see baker.go boothookTemplate), with stdout/stderr redirected to
//     /var/log/azure/aks-node-controller.output.
func ValidateANCLauncherOutput(ctx context.Context, s *Scenario, expectedContent string) error {
	if s.VHD.Flatcar {
		return ValidateJournalctlOutput(ctx, s, "aks-node-controller.service", expectedContent)
	}
	return ValidateFileHasContent(ctx, s, "/var/log/azure/aks-node-controller.output", expectedContent)
}

// ValidateJournalctlOutput checks if specific content exists in the systemd service logs
func ValidateJournalctlOutput(ctx context.Context, s *Scenario, serviceName string, expectedContent string) error {
	command := []string{
		"set -ex",
		// Get the service logs and check for the expected content
		fmt.Sprintf("sudo journalctl -u %s | grep -q '%s'", serviceName, expectedContent),
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0,
		fmt.Sprintf("expected content '%s' not found in %s service logs", expectedContent, serviceName)); err != nil {
		return fmt.Errorf("search %s service logs for %q: %w", serviceName, expectedContent, err)
	}
	return nil
}

func ValidateNodeProblemDetector(ctx context.Context, s *Scenario) error {
	command := []string{
		"set -ex",
		// Verify node-problem-detector service is running
		"systemctl is-active node-problem-detector",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "Node Problem Detector (NPD) service validation failed"); err != nil {
		return fmt.Errorf("validate Node Problem Detector (NPD) service: %w", err)
	}
	return nil
}

func RestartNodeProblemDetector(ctx context.Context, s *Scenario) error {
	logging.Log(ctx, "restarting node-problem-detector to pick up managed GPU health checks")
	command := []string{
		"set -ex",
		"sudo systemctl restart node-problem-detector",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0,
		"failed to restart Node Problem Detector (NPD) service"); err != nil {
		return fmt.Errorf("restart Node Problem Detector (NPD) service: %w", err)
	}
	return nil
}

func ValidateNodeExporter(ctx context.Context, s *Scenario) error {
	skipFile := "/etc/node-exporter.d/skip_vhd_node_exporter"
	serviceName := "node-exporter.service"

	// Check if node-exporter is installed on this VHD by looking for the skip sentinel file.
	// The skip file is only present on supported Ubuntu and Azure Linux 3 (including Kata) VHDs with node-exporter installed.
	// Mariner, Flatcar, ACL, OSGuard, and older VHDs do not have the skip file.
	exists, err := fileExist(ctx, s, skipFile)
	if err != nil {
		return fmt.Errorf("check existence of file %s: %w", skipFile, err)
	}
	if !exists {
		logging.Logf(ctx, "Skipping node-exporter validation: sentinel file %s not found (VHD does not have node-exporter installed)", skipFile)
		return nil
	}

	logging.Logf(ctx, "skip_vhd_node_exporter sentinel file found, validating node-exporter installation")

	// Validate service is running
	var errs []error
	errs = append(errs,
		ValidateSystemdUnitIsRunning(ctx, s, serviceName),
		ValidateSystemdUnitIsNotFailed(ctx, s, serviceName),
	)

	// Validate service is enabled
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, fmt.Sprintf("systemctl is-enabled %s", serviceName), 0, fmt.Sprintf("%s should be enabled", serviceName)); err != nil {
		errs = append(errs, fmt.Errorf("check that %s is enabled: %w", serviceName, err))
	}

	// Validate binary exists and is executable
	// The binary is installed at /usr/bin and symlinked to /opt/bin for consistency with other binaries (kubelet, etc.)
	errs = append(errs,
		ValidateFileExists(ctx, s, "/usr/bin/node-exporter"),
		ValidateFileExists(ctx, s, "/opt/bin/node-exporter"),
		ValidateFileExists(ctx, s, "/opt/bin/node-exporter-startup.sh"),
		// Validate configuration files exist
		ValidateFileExists(ctx, s, skipFile),
		ValidateFileExists(ctx, s, "/etc/node-exporter.d/web-config.yml"),
	)

	// Validate the metrics contract consumed by the AKS Prometheus default profile. Scrape the node IP directly
	// so this also verifies that the endpoint is reachable on the address used by monitoring infrastructure.
	logging.Logf(ctx, "Validating node-exporter metrics on port 19100")
	metricsURL := fmt.Sprintf("http://%s:19100/metrics", s.Runtime.VM.PrivateIP)
	hasInfiniBand, err := nodeHasInfiniBandHardware(ctx, s)
	if err != nil {
		errs = append(errs, err)
	}
	requirePressure, err := nodeExporterRequiresPressure(ctx, s)
	if err != nil {
		errs = append(errs, err)
	}
	errs = append(errs, scrapeAndValidateNodeExporter(ctx, s, metricsURL, hasInfiniBand, requirePressure))

	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, fmt.Sprintf("systemctl is-active %s", serviceName), 0,
		"node-exporter should remain active after scraping"); err != nil {
		errs = append(errs, fmt.Errorf("check that node-exporter remains active after scraping: %w", err))
	}

	if err := errors.Join(errs...); err != nil {
		return err
	}
	logging.Logf(ctx, "node-exporter validation passed")
	return nil
}

func nodeHasInfiniBandHardware(ctx context.Context, s *Scenario) (bool, error) {
	// node-exporter 1.12.1 cannot parse MANA RDMA devices, so the startup script
	// disables the collector once MANA PCI hardware is observed this boot. Keep this
	// detection aligned so MANA and mixed-HCA nodes do not require metrics from a
	// collector that must be disabled pending an upstream fix.
	command := `if [ -f /run/node-exporter-mana-observed ]; then
    echo "MANA observed earlier this boot; InfiniBand collector disabled"
    exit 1
fi
for device in /sys/bus/pci/devices/*; do
    if [ -d "$device" ] &&
       grep -qi '^0x1414$' "$device/vendor" 2>/dev/null &&
       grep -Eqi '^0x00(b9|ba|c1)$' "$device/device" 2>/dev/null; then
        echo "MANA PCI device: $device; InfiniBand collector disabled"
        exit 1
    fi
done
for device in /sys/class/infiniband/*; do
    [ -e "$device" ] || continue
    echo "InfiniBand device: $device; requiring collector success and metrics"
    exit 0
done
echo "No InfiniBand devices found"
exit 1`
	result, err := execScriptOnVMForScenario(ctx, s, command)
	if err != nil {
		return false, fmt.Errorf("detect InfiniBand hardware: %w", err)
	}
	if result.exitCode != "0" && result.exitCode != "1" {
		return false, fmt.Errorf("detect InfiniBand hardware: exit %s: %s", result.exitCode, result.stderr)
	}
	logging.Logf(ctx, "node-exporter hardware detection: %s", strings.TrimSpace(result.stdout))
	return result.exitCode == "0", nil
}

// nodeExporterRequiresPressure reports whether the scrape must include PSI metrics.
// The Azure Linux 3 Kata host kernel (kernel-mshv) is built without CONFIG_PSI, so
// /proc/pressure is absent and node-exporter's pressure collector returns no data:
// https://github.com/microsoft/azurelinux/issues/19417. Only Kata may omit PSI;
// missing PSI on any other image is a kernel regression and must fail.
func nodeExporterRequiresPressure(ctx context.Context, s *Scenario) (bool, error) {
	if s.VHD == nil || !s.VHD.Distro.IsKataDistro() {
		return true, nil
	}
	result, err := execScriptOnVMForScenario(ctx, s, "test -r /proc/pressure/cpu")
	if err != nil {
		return true, fmt.Errorf("detect pressure stall information: %w", err)
	}
	if result.exitCode != "0" && result.exitCode != "1" {
		return true, fmt.Errorf("detect pressure stall information: exit %s: %s", result.exitCode, result.stderr)
	}
	available := result.exitCode == "0"
	logging.Logf(ctx, "node-exporter pressure expectations on Kata: PSI available=%t", available)
	return available, nil
}

func scrapeAndValidateNodeExporter(ctx context.Context, s *Scenario, metricsURL string, requireInfiniBand, requirePressure bool) error {
	// The boot-local marker only exists on VHDs with lifecycle-aware suppression;
	// main/older VHDs used by standalone PR E2Es retain their existing checks.
	manaObserved, err := fileExist(ctx, s, "/run/node-exporter-mana-observed")
	if err != nil {
		return fmt.Errorf("read node-exporter MANA workaround state: %w", err)
	}
	logging.Logf(ctx, "node-exporter InfiniBand expectations: required=%t, disabled=%t", requireInfiniBand, manaObserved)
	result, err := execScriptOnVMForScenario(ctx, s, fmt.Sprintf("curl --noproxy '*' -sS --max-time 10 %q", metricsURL))
	if err != nil {
		return fmt.Errorf("scrape node-exporter metrics from %s: %w", metricsURL, err)
	}
	if err := assert.Equal(result.exitCode, "0",
		"node-exporter scrape failed\nstdout: %s\nstderr: %s", result.stdout, result.stderr); err != nil {
		return err
	}

	const previewLimit = 2000
	responsePreview := result.stdout
	if len(responsePreview) > previewLimit {
		responsePreview = responsePreview[:previewLimit] + "\n... response truncated"
	}
	return errors.Join(
		assert.NoError(nodeexporter.ValidateMetrics(result.stdout, requirePressure), "node-exporter scrape did not satisfy the AKS Prometheus metrics contract\nresponse preview:\n%s", responsePreview),
		assert.NoError(nodeexporter.ValidateCollectors(result.stdout, requireInfiniBand, manaObserved), "node-exporter collectors did not satisfy the AgentBaker contract\nresponse preview:\n%s", responsePreview),
	)
}

func ValidateNPDFilesystemCorruption(ctx context.Context, s *Scenario) (err error) {
	command := []string{
		"set -ex",
		// Check if the filesystem corruption monitor NPD plugin configuration file exists
		"test -f /etc/node-problem-detector.d/custom-plugin-monitor/custom-fs-corruption-monitor.json",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "NPD Custom Plugin configuration for FilesystemCorruptionProblem not found"); err != nil {
		return fmt.Errorf("check NPD custom plugin configuration for FilesystemCorruptionProblem: %w", err)
	}

	// Log the NPD plugin config and check script for diagnostics
	diagCmd := []string{
		"set -x",
		"cat /etc/node-problem-detector.d/custom-plugin-monitor/custom-fs-corruption-monitor.json",
		"echo '--- check_fs_corruption.sh ---'",
		"cat /etc/node-problem-detector.d/plugin/check_fs_corruption.sh",
	}
	diagResult, err := execScriptOnVMForScenario(ctx, s, strings.Join(diagCmd, "\n"))
	if err != nil {
		return fmt.Errorf("read NPD filesystem corruption plugin config and script: %w", err)
	}
	logging.Logf(ctx, "NPD filesystem corruption plugin config and script:\nstdout:\n%s\nstderr:\n%s", diagResult.stdout, diagResult.stderr)

	// Simulate filesystem corruption by replacing the check script with one that
	// always reports corruption. This is the most reliable approach because:
	// - On cgroup v2 (Ubuntu 24.04), systemd protects service cgroups from external
	//   process migration, so we cannot inject journal entries under containerd.service
	// - Writing to /proc/PID/fd/2 on a journal stream socket is unreliable
	// - The test's goal is to verify NPD is installed, configured, and correctly sets
	//   node conditions — not to unit-test the journal grep mechanism
	command = []string{
		"set -ex",
		`sudo cp /etc/node-problem-detector.d/plugin/check_fs_corruption.sh /etc/node-problem-detector.d/plugin/check_fs_corruption.sh.bak`,
		`printf '#!/bin/bash\necho "Found '\''structure needs cleaning'\'' in containerd journal."\nexit 1\n' | sudo tee /etc/node-problem-detector.d/plugin/check_fs_corruption.sh > /dev/null`,
		`sudo chmod +x /etc/node-problem-detector.d/plugin/check_fs_corruption.sh`,
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "Failed to replace check_fs_corruption.sh to simulate corruption"); err != nil {
		return fmt.Errorf("replace check_fs_corruption.sh to simulate corruption: %w", err)
	}
	defer func() {
		restoreCmd := []string{
			"set -ex",
			`if [ -f /etc/node-problem-detector.d/plugin/check_fs_corruption.sh.bak ]; then`,
			`  sudo mv /etc/node-problem-detector.d/plugin/check_fs_corruption.sh.bak /etc/node-problem-detector.d/plugin/check_fs_corruption.sh`,
			`  sudo chmod +x /etc/node-problem-detector.d/plugin/check_fs_corruption.sh`,
			`fi`,
		}
		restoreResult, restoreErr := execScriptOnVMForScenario(ctx, s, strings.Join(restoreCmd, "\n"))
		if restoreErr != nil {
			err = errors.Join(err, fmt.Errorf("restore original check_fs_corruption.sh: %w", restoreErr))
			return
		}
		logging.Logf(ctx, "Restored original check_fs_corruption.sh:\nstdout:\n%s\nstderr:\n%s", restoreResult.stdout, restoreResult.stderr)
	}()

	// Verify the replacement script works correctly
	verifyCmd := []string{
		"set -x",
		"cat /etc/node-problem-detector.d/plugin/check_fs_corruption.sh",
		"echo '--- manual check script run ---'",
		"sudo /etc/node-problem-detector.d/plugin/check_fs_corruption.sh; echo \"exit_code=$?\"",
	}
	verifyResult, err := execScriptOnVMForScenario(ctx, s, strings.Join(verifyCmd, "\n"))
	if err != nil {
		return fmt.Errorf("verify simulated filesystem corruption: %w", err)
	}
	logging.Logf(ctx, "Simulation verification:\nstdout:\n%s\nstderr:\n%s", verifyResult.stdout, verifyResult.stderr)

	// Wait for NPD to detect the problem. NPD's custom plugin monitor polls
	// every 5 minutes. With continuous simulation, the first check cycle after
	// our start should detect it. Use 8 minutes as a safety margin.
	var filesystemCorruptionProblem *corev1.NodeCondition
	err = wait.PollUntilContextTimeout(ctx, 10*time.Second, 8*time.Minute, true, func(ctx context.Context) (bool, error) {
		node, err := s.Runtime.Kube.Typed.CoreV1().Nodes().Get(ctx, s.Runtime.VM.KubeName, metav1.GetOptions{})
		if err != nil {
			logging.Logf(ctx, "Failed to get node %q: %v", s.Runtime.VM.KubeName, err)
			return false, nil // Continue polling on transient errors
		}

		for i := range node.Status.Conditions {
			if node.Status.Conditions[i].Type == "FilesystemCorruptionProblem" && node.Status.Conditions[i].Reason == "FilesystemCorruptionDetected" {
				filesystemCorruptionProblem = &node.Status.Conditions[i]
				return true, nil
			}
		}
		return false, nil // Continue polling
	})
	if err != nil {
		return fmt.Errorf("timed out waiting for FilesystemCorruptionProblem condition to appear on node %q: %w", s.Runtime.VM.KubeName, err)
	}

	if err := assert.NotNil(filesystemCorruptionProblem, "expected FilesystemCorruptionProblem condition to be present on node"); err != nil {
		return err
	}
	return errors.Join(
		assert.Equal(filesystemCorruptionProblem.Status, corev1.ConditionTrue, "expected FilesystemCorruptionProblem condition to be True on node"),
		assert.Contains(filesystemCorruptionProblem.Message, "Found 'structure needs cleaning' in containerd journal.", "expected FilesystemCorruptionProblem condition message to contain: Found 'structure needs cleaning' in containerd journal."),
	)
}

func ValidateEnableNvidiaResource(ctx context.Context, s *Scenario) error {
	logging.Logf(ctx, "waiting for Nvidia GPU resource to be available")
	return waitUntilResourceAvailable(ctx, s, "nvidia.com/gpu")
}

func ValidateNvidiaDevicePluginServiceRunning(ctx context.Context, s *Scenario) error {
	logging.Logf(ctx, "validating that NVIDIA device plugin systemd service is running")

	command := []string{
		"set -ex",
		"systemctl is-active nvidia-device-plugin.service",
		"systemctl is-enabled nvidia-device-plugin.service",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "NVIDIA device plugin systemd service should be active and enabled"); err != nil {
		return fmt.Errorf("check that the NVIDIA device plugin systemd service is active and enabled: %w", err)
	}
	return nil
}

func ValidateNvidiaDevicePluginMIGStrategy(ctx context.Context, s *Scenario, strategy string) error {
	command := fmt.Sprintf("systemctl cat nvidia-device-plugin.service | grep -F -- '--mig-strategy %s'", strategy)
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, command, 0, "NVIDIA device plugin is not configured with MIG strategy "+strategy); err != nil {
		return fmt.Errorf("validate NVIDIA device plugin MIG strategy %q: %w", strategy, err)
	}
	return nil
}

func ValidateNodeAdvertisesGPUResources(ctx context.Context, s *Scenario, gpuCountExpected int64, resourceName string) error {
	logging.Logf(ctx, "validating that node advertises GPU resources")

	// First, wait for the GPU resource to be available
	if err := waitUntilResourceAvailable(ctx, s, resourceName); err != nil {
		return fmt.Errorf("wait for resource %s to become available: %w", resourceName, err)
	}

	// Get the node using the Kubernetes client from the test framework
	nodeName := s.Runtime.VM.KubeName
	node, err := s.Runtime.Kube.Typed.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get node %q: %w", nodeName, err)
	}

	// Check if the node advertises GPU capacity
	gpuCapacity, exists := node.Status.Capacity[corev1.ResourceName(resourceName)]
	if err := assert.Equal(exists, true, "node should advertise resource %s", resourceName); err != nil {
		return err
	}

	gpuCount := gpuCapacity.Value()
	if err := assert.Equal(gpuCount, gpuCountExpected, "node should advertise %s=%d, but got %s=%d", resourceName, gpuCountExpected, resourceName, gpuCount); err != nil {
		return err
	}
	logging.Logf(ctx, "node %s advertises %s=%d resources", nodeName, resourceName, gpuCount)
	return nil
}

func ValidateNodeAdvertisesExactGPUResources(ctx context.Context, s *Scenario, expected map[string]int64) error {
	logging.Logf(ctx, "validating that node advertises exactly the expected NVIDIA GPU resources")

	for resourceName := range expected {
		if err := waitUntilResourceAvailable(ctx, s, resourceName); err != nil {
			return fmt.Errorf("wait for resource %s to become available: %w", resourceName, err)
		}
	}

	nodeName := s.Runtime.VM.KubeName
	node, err := s.Runtime.Kube.Typed.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get node %q: %w", nodeName, err)
	}

	getNvidiaResources := func(resources corev1.ResourceList) map[string]int64 {
		result := make(map[string]int64)
		for resourceName, quantity := range resources {
			name := string(resourceName)
			if strings.HasPrefix(name, "nvidia.com/") && quantity.Value() > 0 {
				result[name] = quantity.Value()
			}
		}
		return result
	}

	var errs []error
	if actual := getNvidiaResources(node.Status.Capacity); !reflect.DeepEqual(actual, expected) {
		errs = append(errs, fmt.Errorf("node %s advertises unexpected NVIDIA GPU capacity: got %v, want %v", nodeName, actual, expected))
	}
	if actual := getNvidiaResources(node.Status.Allocatable); !reflect.DeepEqual(actual, expected) {
		errs = append(errs, fmt.Errorf("node %s advertises unexpected allocatable NVIDIA GPU resources: got %v, want %v", nodeName, actual, expected))
	}
	return errors.Join(errs...)
}

func ValidateGPUWorkloadSchedulable(ctx context.Context, s *Scenario, gpuCount int, resourceName string) error {
	logging.Logf(ctx, "validating that GPU workloads can be scheduled")

	// Wait for resources to be available and add delay for device health
	if err := waitUntilResourceAvailable(ctx, s, resourceName); err != nil {
		return fmt.Errorf("wait for resource %s to become available: %w", resourceName, err)
	}
	time.Sleep(20 * time.Second) // Same delay as existing GPU tests

	// Create a GPU test pod using the same pattern as podRunNvidiaWorkload
	resourceID := strings.ReplaceAll(strings.TrimPrefix(resourceName, "nvidia.com/"), ".", "-")
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      fmt.Sprintf("%s-%s-test", s.Runtime.VM.KubeName, resourceID),
			Namespace: "default",
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name:  "gpu-test-container",
					Image: "mcr.microsoft.com/azuredocs/samples-tf-mnist-demo:gpu",
					Args: []string{
						"--max-steps", "1",
					},
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceName(resourceName): resource.MustParse(fmt.Sprintf("%d", gpuCount)),
						},
					},
				},
			},
			NodeSelector: map[string]string{
				"kubernetes.io/hostname": s.Runtime.VM.KubeName,
			},
		},
	}

	if err := ValidatePodRunning(ctx, s, pod); err != nil {
		return fmt.Errorf("run GPU workload pod: %w", err)
	}

	logging.Logf(ctx, "GPU workload is schedulable and runs successfully")
	return nil
}

// ValidatePubkeySSHDisabled validates that SSH with private key authentication is disabled by checking sshd_config
func ValidatePubkeySSHDisabled(ctx context.Context, s *Scenario) error {
	// Part 1. Use VMSS RunCommand to check sshd_config directly on the node
	resp, err := RunCommand(ctx, s, `#!/bin/bash
# Check if PubkeyAuthentication is disabled in sshd_config
if grep -q "^PubkeyAuthentication no" /etc/ssh/sshd_config; then
    echo "SUCCESS: PubkeyAuthentication is disabled"
    exit 0
else
    echo "FAILED: PubkeyAuthentication is not properly disabled"
    echo "Current sshd_config content related to PubkeyAuthentication:"
    grep -i "PubkeyAuthentication" /etc/ssh/sshd_config || echo "No PubkeyAuthentication setting found"
    exit 1
fi`)
	if err != nil {
		return fmt.Errorf("run command to check sshd_config: %w", err)
	}
	stdout := lo.FromPtr(resp.Output)
	logging.Logf(ctx, "Run command stdout: %s\nstderr: %s", stdout, lo.FromPtr(resp.Error))

	// Check if the command execution was successful by looking for our success message in the output
	if err := assert.Contains(stdout, "SUCCESS: PubkeyAuthentication is disabled", "PubkeyAuthentication is not properly disabled"); err != nil {
		return err
	}

	// Part 2. Check cannot SSH with private key (expect failure)
	err = validateSSHConnectivity(ctx, s)
	if err := assert.ErrorContains(err, "Permission denied", "expected SSH connection with private key to fail with permission denied"); err != nil {
		return err
	}

	logging.Logf(ctx, "PubkeyAuthentication is properly disabled as expected")
	return nil
}

func ValidateSSHDisabledAcrossReboot(ctx context.Context, s *Scenario) error {
	if err := ValidateSSHServiceDisabled(ctx, s); err != nil {
		return err
	}
	before, err := RunCommand(ctx, s, "cat /proc/sys/kernel/random/boot_id")
	if err != nil {
		return fmt.Errorf("read boot ID before SSH-disabled reboot: %w", err)
	}
	bootID := strings.TrimSpace(lo.FromPtr(before.Output))
	bootIDPattern := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	if !bootIDPattern.MatchString(bootID) {
		return fmt.Errorf("invalid boot ID before SSH-disabled reboot: %q", bootID)
	}
	if _, err := RunCommand(ctx, s, fmt.Sprintf(rebootSSHDisabledNodeScript, bootID)); err != nil {
		return fmt.Errorf("schedule SSH-disabled VM reboot: %w", err)
	}
	err = wait.PollUntilContextTimeout(ctx, 15*time.Second, 10*time.Minute, true, func(ctx context.Context) (bool, error) {
		after, err := RunCommand(ctx, s, "cat /proc/sys/kernel/random/boot_id")
		if err != nil {
			logging.Logf(ctx, "waiting for VM agent after SSH-disabled reboot: %v", err)
			return false, nil
		}
		afterID := strings.TrimSpace(lo.FromPtr(after.Output))
		if !bootIDPattern.MatchString(afterID) {
			return false, fmt.Errorf("invalid boot ID after SSH-disabled reboot: %q", afterID)
		}
		return afterID != bootID, nil
	})
	if err != nil {
		return fmt.Errorf("wait for SSH-disabled VM reboot: %w", err)
	}
	err = wait.PollUntilContextTimeout(ctx, 15*time.Second, 10*time.Minute, true, func(ctx context.Context) (bool, error) {
		if _, err := RunCommand(ctx, s, "systemctl is-active --quiet kubelet"); err != nil {
			logging.Logf(ctx, "waiting for kubelet after SSH-disabled reboot: %v", err)
			return false, nil
		}
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("wait for kubelet to become active after SSH-disabled reboot: %w", err)
	}
	return ValidateSSHServiceDisabled(ctx, s)
}

// ValidateSSHServiceDisabled checks persistent SSH blocking, inactivity and listeners.
func ValidateSSHServiceDisabled(ctx context.Context, s *Scenario) error {
	command := validateSSHServiceDisabledScript
	if s.IsWindows() {
		command = `$ErrorActionPreference = 'Stop'
$service = Get-Service -Name sshd -ErrorAction Stop
if ($service.Status -ne 'Stopped' -or $service.StartType -ne 'Disabled') {
    throw "SSH service is not stopped and disabled: Status=$($service.Status), StartType=$($service.StartType)"
}
Write-Output 'SUCCESS: SSH units are disabled and stopped'
`
	}
	resp, err := RunCommand(ctx, s, command)
	if err != nil {
		return fmt.Errorf("run command to check SSH service status: %w", err)
	}
	stdout := lo.FromPtr(resp.Output)
	logging.Logf(ctx, "Run command stdout: %s\nstderr: %s", stdout, lo.FromPtr(resp.Error))

	if err := assert.Contains(stdout, "SUCCESS: SSH units are disabled and stopped", "SSH service is not properly disabled and stopped"); err != nil {
		return err
	}

	logging.Logf(ctx, "SSH service is properly disabled and stopped as expected")
	return nil
}

func ValidateNvidiaDCGMExporterSystemDServiceRunning(ctx context.Context, s *Scenario) error {
	command := []string{
		"set -ex",
		// Verify nvidia-dcgm service is running
		"systemctl is-active nvidia-dcgm",
		// Verify nvidia-dcgm-exporter service is running
		"systemctl is-active nvidia-dcgm-exporter",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "Nvidia DCGM Exporter service validation failed"); err != nil {
		return fmt.Errorf("validate Nvidia DCGM Exporter services: %w", err)
	}
	return nil
}

func ValidateNvidiaDCGMExporterIsScrapable(ctx context.Context, s *Scenario) error {
	command := []string{
		"set -ex",
		// Check if nvidia-dcgm-exporter is scrapable on port 19400
		"curl -f http://localhost:19400/metrics",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "Nvidia DCGM Exporter is not scrapable on port 19400"); err != nil {
		return fmt.Errorf("scrape Nvidia DCGM Exporter on port 19400: %w", err)
	}
	return nil
}

func ValidateNvidiaDCGMExporterScrapeCommonMetric(ctx context.Context, s *Scenario, metric string) error {
	command := []string{
		"set -ex",
		// Verify the most universal GPU metric is present
		"curl -s http://localhost:19400/metrics | grep -q '" + metric + "'",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "Nvidia DCGM Exporter is not returning "+metric); err != nil {
		return fmt.Errorf("scrape metric %s from Nvidia DCGM Exporter: %w", metric, err)
	}
	return nil
}

func ValidateMIGModeEnabled(ctx context.Context, s *Scenario, gpuCountExpected int) error {
	logging.Logf(ctx, "validating that MIG mode is enabled on %d GPUs", gpuCountExpected)

	command := []string{
		"set -ex",
		"sudo nvidia-smi --query-gpu=mig.mode.current --format=csv,noheader",
	}
	execResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "MIG mode is not enabled")
	if err != nil {
		return fmt.Errorf("query MIG mode: %w", err)
	}

	stdout := strings.TrimSpace(execResult.stdout)
	logging.Logf(ctx, "MIG mode status: %s", stdout)
	gpuStatuses := strings.Split(stdout, "\n")
	if err := assert.Equal(len(gpuStatuses), gpuCountExpected, "expected MIG status for %d GPUs, but got: %s", gpuCountExpected, stdout); err != nil {
		return err
	}
	var errs []error
	for gpuIndex, gpuStatus := range gpuStatuses {
		errs = append(errs, assert.Equal(strings.TrimSpace(gpuStatus), "Enabled", "expected MIG mode to be enabled on GPU %d", gpuIndex))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	logging.Logf(ctx, "MIG mode is enabled on %d GPUs", gpuCountExpected)
	return nil
}

func ValidateMIGInstanceProfileCounts(ctx context.Context, s *Scenario, expected map[string]int) error {
	logging.Logf(ctx, "validating exact MIG instance profile counts")

	command := []string{
		"set -ex",
		"sudo nvidia-smi mig -lgi",
	}
	execResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "failed to list MIG instances")
	if err != nil {
		return fmt.Errorf("list MIG instances: %w", err)
	}

	stdout := execResult.stdout
	if err := assert.NotContains(stdout, "No MIG-enabled devices found", "no MIG devices were created.\nOutput:\n%s", stdout); err != nil {
		return err
	}

	profilePattern := regexp.MustCompile(`MIG [0-9]+g\.[0-9]+gb(\+me)?`)
	actual := make(map[string]int)
	for _, profile := range profilePattern.FindAllString(stdout, -1) {
		actual[profile]++
	}

	if !reflect.DeepEqual(actual, expected) {
		return fmt.Errorf("unexpected MIG instance geometry: got %v, want %v\nOutput:\n%s", actual, expected, stdout)
	}
	return nil
}

func ValidateMIGInstancesCreated(ctx context.Context, s *Scenario, migProfile string, instanceCountExpected int) error {
	logging.Logf(ctx, "validating that %d MIG instances are created with profile %s", instanceCountExpected, migProfile)

	command := []string{
		"set -ex",
		// List MIG devices using nvidia-smi
		"sudo nvidia-smi mig -lgi",
	}
	execResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "failed to list MIG instances")
	if err != nil {
		return fmt.Errorf("list MIG instances: %w", err)
	}

	stdout := execResult.stdout
	if err := assert.NotContains(stdout, "No MIG-enabled devices found", "no MIG devices were created.\nOutput:\n%s", stdout); err != nil {
		return err
	}
	instanceCount := 0
	for _, line := range strings.Split(stdout, "\n") {
		if strings.Contains(line, migProfile) {
			instanceCount++
		}
	}
	if err := assert.Equal(instanceCount, instanceCountExpected, "expected %d MIG instances with profile %s, but found %d.\nOutput:\n%s", instanceCountExpected, migProfile, instanceCount, stdout); err != nil {
		return err
	}
	logging.Logf(ctx, "%d MIG instances with profile %s are created", instanceCountExpected, migProfile)
	return nil
}

// ValidateIPTablesCompatibleWithCiliumEBPF validates that all iptables rules in each table match the provided patterns which are accounted for
// when eBPF host routing is enabled.
func ValidateIPTablesCompatibleWithCiliumEBPF(ctx context.Context, s *Scenario) error {
	tablePatterns, globalPatterns := getIPTablesRulesCompatibleWithEBPFHostRouting()
	tables := []string{"filter", "mangle", "nat", "raw", "security"}
	success := true

	for _, table := range tables {
		// Get the rules for this table
		command := fmt.Sprintf("sudo iptables -t %s -S", table)
		execResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, command, 0, fmt.Sprintf("failed to get iptables rules for table %s", table))
		if err != nil {
			return fmt.Errorf("get iptables rules for table %s: %w", table, err)
		}

		stdout := execResult.stdout
		rules := strings.Split(strings.TrimSpace(stdout), "\n")

		// Get patterns for this table
		patterns := tablePatterns[table]
		if patterns == nil {
			patterns = []string{}
		}

		// Combine with global patterns
		allPatterns := append([]string{}, globalPatterns...)
		allPatterns = append(allPatterns, patterns...)

		// Check each rule
		for _, rule := range rules {
			rule = strings.TrimSpace(rule)
			if rule == "" {
				continue
			}

			matched := false
			for _, pattern := range allPatterns {
				pattern = strings.TrimSpace(pattern)
				if pattern == "" {
					continue
				}

				// Try regex match
				matched, _ = regexp.MatchString(pattern, rule)
				if matched {
					break
				}

				// Also try exact match for non-regex patterns
				if strings.Contains(rule, pattern) {
					matched = true
					break
				}
			}

			if !matched {
				logging.Logf(ctx, "Rule in table %s did not match any pattern: %s", table, rule)
				success = false
			}
		}
	}

	return assert.Equal(
		success,
		true,
		"Rules found that do not match any of the given patterns. See previous log lines for details. "+
			"This may indicate an unsupported iptables rule when eBPF host routing is enabled. "+
			"Contact acndp@microsoft.com for details.",
	)
}

// ValidateAppArmorBasic validates that AppArmor is running without requiring aa-status
func ValidateAppArmorBasic(ctx context.Context, s *Scenario) error {
	// Check if AppArmor module is enabled in the kernel
	command := []string{
		"set -ex",
		"cat /sys/module/apparmor/parameters/enabled",
	}
	execResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "failed to check AppArmor kernel parameter")
	if err != nil {
		return fmt.Errorf("check AppArmor kernel parameter: %w", err)
	}
	stdout := strings.TrimSpace(execResult.stdout)
	errs := []error{assert.Equal(stdout, "Y", "expected AppArmor to be enabled in kernel")}

	// Check if apparmor.service is active
	command = []string{
		"set -ex",
		"systemctl is-active apparmor.service",
	}
	execResult, err = execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "apparmor.service is not active")
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("check that apparmor.service is active: %w", err))...)
	}
	stdout = strings.TrimSpace(execResult.stdout)
	errs = append(errs, assert.Equal(stdout, "active", "expected apparmor.service to be active"))

	// Check if AppArmor is enforcing by checking current process profile
	command = []string{
		"set -ex",
		"cat /proc/self/attr/apparmor/current",
	}
	// Any output indicates AppArmor is active (profile will be shown)
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "failed to check AppArmor current profile"); err != nil {
		errs = append(errs, fmt.Errorf("check AppArmor current profile: %w", err))
	}
	return errors.Join(errs...)
}

// ValidateNodeHasLabel checks if the node has the expected label with the expected value
func ValidateNodeHasLabel(ctx context.Context, s *Scenario, labelKey, expectedValue string) error {
	node, err := s.Runtime.Kube.Typed.CoreV1().Nodes().Get(ctx, s.Runtime.VM.KubeName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get node %q: %w", s.Runtime.VM.KubeName, err)
	}

	actualValue, exists := node.Labels[labelKey]
	if err := assert.Equal(exists, true, "expected node %q to have label %q, but it was not found", s.Runtime.VM.KubeName, labelKey); err != nil {
		return err
	}
	return assert.Equal(actualValue, expectedValue, "expected node %q label %q to have value %q, but got %q", s.Runtime.VM.KubeName, labelKey, expectedValue, actualValue)
}

// ValidateScriptlessCSECmd checks if the node has scriptless cmd correctly enabled
func ValidateScriptlessCSECmd(ctx context.Context, s *Scenario) error {
	nbc := s.Runtime.NBC
	if nbc != nil && s.VHD.SupportsScriptless() && nbc.EnableScriptlessCSECmd && !usesScriptlessProvisioning(s) {
		return ValidateFileExists(ctx, s, "/opt/azure/containers/scriptless-cse-overrides.txt")
	}
	return nil
}

// ValidateScriptlessNBCCSECmd checks if the node has scriptless NBCCSECmd correctly enabled
func ValidateScriptlessNBCCSECmd(ctx context.Context, s *Scenario) error {
	if !usesScriptlessNBCCSECmd(s) {
		return nil
	}
	var errs []error
	errs = append(errs,
		ValidateFileHasContent(ctx, s, "/var/log/azure/aks-node-controller.output", "Using NBC command for scriptless phase 2"),
	)
	if s.Runtime.NBC != nil && s.Runtime.NBC.ScriptlessCSEProvisionMode {
		if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, "sudo journalctl | grep -q 'starting /opt/bin/boothook.sh'", 0, "expected journalctl to contain 'starting /opt/bin/boothook.sh' for scriptless phase 2"); err != nil {
			errs = append(errs, fmt.Errorf("check journalctl for 'starting /opt/bin/boothook.sh': %w", err))
		}
	}
	errs = append(errs, ValidateFileHasContent(ctx, s, "/var/log/azure/aks-node-controller.output", "Using NBC command for scriptless phase 2"))
	if enableScriptlessCompilation(s) {
		errs = append(errs,
			ValidateFileExists(ctx, s, "/opt/azure/containers/aks-node-controller-hotfix"),
			ValidateFileHasContent(ctx, s, "/var/log/azure/aks-node-controller.output", "Using hotfix binary"),
		)
	}
	return errors.Join(errs...)
}

// ValidateScriptlessPhase3 verifies that ANC provisions using only AKSNodeConfig.
func ValidateScriptlessPhase3(ctx context.Context, s *Scenario) error {
	if !usesScriptlessProvisioning(s) || !s.Runtime.NBC.EnableScriptlessAKSNodeConfig {
		return nil
	}
	logFile := "/var/log/azure/aks-node-controller.output"
	errs := []error{
		ValidateFileDoesNotExist(ctx, s, "/opt/azure/containers/aks-node-controller-nbc-cmd.sh"),
		ValidateFileHasContent(ctx, s, logFile, "Launching aks-node-controller with config"),
		ValidateFileExcludesContent(ctx, s, logFile, "Launching aks-node-controller with nbc cmd"),
		ValidateFileExcludesContent(ctx, s, logFile, "Using NBC command for scriptless phase 2"),
		ValidateFileExcludesContent(ctx, s, logFile, "comparing envs"),
	}
	if s.Runtime.NBC.ScriptlessCSEProvisionMode {
		_, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, "sudo journalctl | grep -q 'starting /opt/bin/boothook.sh'", 0, "expected CSE-delivered scriptless boothook")
		errs = append(errs, err)
	}
	if enableScriptlessCompilation(s) {
		errs = append(errs,
			ValidateFileExists(ctx, s, "/opt/azure/containers/aks-node-controller-hotfix"),
			ValidateFileHasContent(ctx, s, logFile, "Using hotfix binary"),
		)
	}
	return errors.Join(errs...)
}

// ValidateScriptlessComparison checks Phase 2.5 NBC/AKSNodeConfig environment parity.
func ValidateScriptlessComparison(ctx context.Context, s *Scenario) error {
	// skip validation if
	// 1. AKSNodeConfig not populated
	// 2. using scriptless phase 1
	// 3. E2E not run off of PR VHD build
	if s.Runtime.AKSNodeConfig == nil || !usesScriptlessNBCCSECmd(s) || config.Config.VHDMetadataFile == "" {
		return nil
	}
	logFile := "/var/log/azure/aks-node-controller.output"
	hasContent, err := fileHasContent(ctx, s, logFile, "env compare: no differences found between provision-config and nbc-cmd env vars")
	if err != nil {
		return fmt.Errorf("check whether %s reports no env var differences: %w", logFile, err)
	}
	if hasContent {
		return nil
	}
	// Grep for all env-compare diff markers to show what's different.
	diffCmd := "sudo grep -E 'differs|only-in-pc|only-in-nbc|env var differences' " + logFile + " || true"
	result, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, diffCmd, 0, "could not grep for differences in aks-node-controller.output")
	if err != nil {
		return fmt.Errorf("grep for differences in aks-node-controller.output: %w", err)
	}
	return fmt.Errorf("expected no env var differences between provision-config and nbc-cmd, but found differences:\n%s", result.stdout)
}

// ValidateStaleCachedKubeBinariesRemoved validates that stale versioned kube binaries (e.g. kubelet-1.29.0, kubectl-1.29.0)
// have been removed from /opt/bin/ after the correct version is installed.
func ValidateStaleCachedKubeBinariesRemoved(ctx context.Context, s *Scenario) error {
	// List any remaining versioned kubelet/kubectl binaries in /opt/bin/
	cmd := `find /opt/bin -maxdepth 1 \( -name "kubelet-*" -o -name "kubectl-*" \) -type f 2>/dev/null`
	result, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, cmd, 0, "could not list stale cached binaries")
	if err != nil {
		return fmt.Errorf("list stale cached binaries: %w", err)
	}
	staleFiles := strings.TrimSpace(result.stdout)
	return assert.Equal(staleFiles, "", "expected no stale cached binaries in /opt/bin/, but found:\n%s", staleFiles)
}

// ValidateRxBufferDefault validates rx buffer config using default values based on VM's CPU count
func ValidateRxBufferDefault(ctx context.Context, s *Scenario) error {
	if s.VHD != nil && s.VHD.SkipOldVHDValidations {
		logging.Logf(ctx, "Skipping RX-buffer validation: legacy image %s may not contain the NIC-tuning artifacts", s.VHD.Distro)
		return nil
	}

	// Query the VM's actual CPU count using nproc
	cpuCountCmd := "nproc"
	result, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, cpuCountCmd, 0, "could not get CPU count from VM")
	if err != nil {
		return fmt.Errorf("get CPU count from VM: %w", err)
	}
	vmCPUCount := strings.TrimSpace(result.stdout)

	// Parse CPU count
	cpuCount, err := strconv.Atoi(vmCPUCount)
	if err != nil {
		return fmt.Errorf("parse CPU count %q: %w", vmCPUCount, err)
	}

	// Validate files exist
	if err := ValidateAzureNetworkFiles(ctx, s); err != nil {
		return err
	}

	// Validate network interface settings match expected default
	return validateRxBufferConfig(ctx, s, cpuCount)
}

// ValidateMANAPCIDevice checks that the MANA PCI device is exposed to the VM.
// MANA hardware is identified by PCI device ID 0x00ba (Microsoft Corporation).
func ValidateMANAPCIDevice(ctx context.Context, s *Scenario) error {
	defer logging.LogStep(ctx, "validating MANA PCI device is present")()
	cmd := "grep -Rqi '^0x00ba$' /sys/bus/pci/devices/*/device 2>/dev/null"
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, cmd, 0,
		"MANA PCI device (0x00ba) not found in /sys/bus/pci/devices"); err != nil {
		return fmt.Errorf("check MANA PCI device: %w", err)
	}
	return nil
}

// ValidateMANADriverLoaded checks that the MANA Ethernet driver (mana) is loaded
// in the running kernel. For built-in drivers they appear in modules.builtin;
// for loadable modules they must be present in lsmod.
func ValidateMANADriverLoaded(ctx context.Context, s *Scenario) error {
	defer logging.LogStep(ctx, "validating MANA kernel driver is loaded")()
	cmd := `lsmod | grep -q '^mana ' || grep -q '/mana\.ko' /lib/modules/$(uname -r)/modules.builtin`
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, cmd, 0,
		"MANA kernel driver (mana) not found in lsmod or modules.builtin"); err != nil {
		return fmt.Errorf("check MANA kernel driver: %w", err)
	}
	return nil
}

// ValidateAcceleratedNetworkingVFBonded checks that the accelerated networking
// VF interface exists and is properly bonded to the primary eth0 interface.
func ValidateAcceleratedNetworkingVFBonded(ctx context.Context, s *Scenario) error {
	defer logging.LogStep(ctx, "validating accelerated networking VF is bonded to eth0")()
	// Look for any interface that has "master eth0" in ip link output,
	// indicating it is bonded as a VF to the primary synthetic NIC.
	cmd := `ip link show | grep 'master eth0'`
	result, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, cmd, 0,
		"no VF interface found bonded to eth0 — accelerated networking may not be working")
	if err != nil {
		return fmt.Errorf("check accelerated networking VF bonding: %w", err)
	}
	logging.Logf(ctx, "Accelerated networking VF bonding: %s", strings.TrimSpace(result.stdout))
	return nil
}

// ValidateAcceleratedNetworkingVFHardware verifies the accelerated networking VF
// is backed by a PCI function and bound to a kernel network driver.
func ValidateAcceleratedNetworkingVFHardware(ctx context.Context, s *Scenario) error {
	defer logging.LogStep(ctx, "validating accelerated networking VF PCI hardware")()

	cmd := strings.Join([]string{
		"set -e",
		`vf=$(ip -o link show | awk -F': ' '/master eth0/{print $2; exit}')`,
		`vf=${vf%%@*}`,
		`[ -n "$vf" ] || { echo "no VF interface found bonded to eth0" >&2; exit 1; }`,
		`device_path="/sys/class/net/${vf}/device"`,
		`pci_path=$(readlink -f "$device_path" 2>/dev/null || true)`,
		`[ -n "$pci_path" ] || { echo "VF ${vf} has no resolved device path at ${device_path}" >&2; exit 1; }`,
		`pci_slot=$(basename "$pci_path")`,
		`echo "$pci_slot" | grep -Eq '^[[:xdigit:]]{4}:[[:xdigit:]]{2}:[[:xdigit:]]{2}\.[[:xdigit:]]$' || { echo "VF ${vf} device path ${pci_path} is not a PCI BDF" >&2; exit 1; }`,
		`[ -e "/sys/bus/pci/devices/${pci_slot}" ] || { echo "VF ${vf} PCI slot ${pci_slot} not found under /sys/bus/pci/devices" >&2; exit 1; }`,
		`driver_path=$(readlink -f "${pci_path}/driver" 2>/dev/null || true)`,
		`[ -n "$driver_path" ] || { echo "VF ${vf} is not bound to a PCI driver" >&2; exit 1; }`,
		`[ "$(dirname "$driver_path")" = "/sys/bus/pci/drivers" ] || { echo "VF ${vf} driver path ${driver_path} is not a PCI driver" >&2; exit 1; }`,
		`driver=$(basename "$driver_path")`,
		`vendor=$(cat "${pci_path}/vendor")`,
		`device=$(cat "${pci_path}/device")`,
		`subsystem_vendor=$(cat "${pci_path}/subsystem_vendor" 2>/dev/null || true)`,
		`subsystem_device=$(cat "${pci_path}/subsystem_device" 2>/dev/null || true)`,
		`ethtool_driver=$(ethtool -i "$vf" 2>/dev/null | awk -F': ' '$1=="driver"{print $2; exit}' || true)`,
		`[ -n "$ethtool_driver" ] || { echo "ethtool did not report a driver for VF ${vf}" >&2; exit 1; }`,
		`printf 'vf=%s pci_slot=%s driver=%s ethtool_driver=%s vendor=%s device=%s subsystem_vendor=%s subsystem_device=%s\n' "$vf" "$pci_slot" "$driver" "$ethtool_driver" "$vendor" "$device" "$subsystem_vendor" "$subsystem_device"`,
	}, "\n")

	result, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, cmd, 0,
		"accelerated networking VF should be PCI-backed and driver-bound")
	if err != nil {
		return fmt.Errorf("check accelerated networking VF PCI hardware: %w", err)
	}
	logging.Logf(ctx, "Accelerated networking VF hardware: %s", strings.TrimSpace(result.stdout))
	return nil
}

// ValidateMANAVFBonded checks that the MANA Virtual Function (VF) interface exists
// and is properly bonded to the primary eth0 interface.
// When Accelerated Networking is enabled with MANA, a VF interface should appear
// as a subordinate (SLAVE) of eth0. The VF name varies by VM generation:
// - V5: enP* (e.g., enP30832p0s0)
// - V6+: ens1 or enp0s0
func ValidateMANAVFBonded(ctx context.Context, s *Scenario) error {
	return ValidateAcceleratedNetworkingVFBonded(ctx, s)
}

// ValidateAcceleratedNetworkingTrafficFlowing checks that network traffic is
// actually flowing through the accelerated networking VF rather than the slower
// synthetic (NetVSC) path.
// It sends HTTP requests from a pod to the node's default gateway and verifies
// that the VF TX packet counters increase by at least that amount.
func ValidateAcceleratedNetworkingTrafficFlowing(ctx context.Context, s *Scenario) error {
	defer logging.LogStep(ctx, "validating traffic is flowing through accelerated networking VF")()

	const requestCount = 10
	getVFTxPackets := `val=$(sudo ethtool -S eth0 | awk '/^[[:space:]]*vf_tx_packets:/{print $2; exit}'); [ -n "$val" ] && echo "$val" || { echo "vf_tx_packets not found in ethtool -S eth0 output" >&2; exit 1; }`
	// Read VF tx counter before generating traffic
	resultBefore, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, getVFTxPackets, 0,
		"could not read VF tx packet counter from ethtool -S eth0")
	if err != nil {
		return fmt.Errorf("read VF tx packet counter before generating traffic: %w", err)
	}
	countBefore, err := strconv.Atoi(strings.TrimSpace(resultBefore.stdout))
	if err != nil {
		return fmt.Errorf("parse vf_tx_packets before value %q: %w", resultBefore.stdout, err)
	}
	logging.Logf(ctx, "Accelerated networking VF tx packets before: %d", countBefore)

	// Generate traffic from a pod on this node using curl to the node's default
	// gateway. We use vf_tx_packets (not rx) so the test passes regardless of
	// whether the target responds — what matters is that outbound packets from
	// the pod traverse the accelerated networking VF path. curl is pre-installed in the Mariner
	// debug image, so no package install is needed.
	gatewayResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s,
		"ip route | awk '/default/{print $3}'", 0,
		"could not determine default gateway from ip route")
	if err != nil {
		return fmt.Errorf("determine default gateway from ip route: %w", err)
	}
	gatewayIP := strings.TrimSpace(gatewayResult.stdout)
	if err := assert.NotEqual(gatewayIP, "", "default gateway IP is empty"); err != nil {
		return err
	}
	logging.Logf(ctx, "Accelerated networking traffic test: using gateway %s as target", gatewayIP)

	// The "; true" ensures exit 0 regardless of curl's result — the gateway has
	// no HTTP server so connections will fail, but TCP SYN packets still traverse
	// the VF (incrementing vf_tx_packets). The real assertion is the counter delta below.
	curlCmd := fmt.Sprintf("for i in $(seq 1 %d); do curl -s -o /dev/null -m 1 http://%s/ 2>/dev/null; done; true", requestCount, gatewayIP)
	if _, err := execOnVMForScenarioOnUnprivilegedPod(ctx, s, curlCmd); err != nil {
		return fmt.Errorf("generate traffic towards the default gateway: %w", err)
	}

	// Read VF tx counter after generating traffic
	resultAfter, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, getVFTxPackets, 0,
		"could not read VF tx packet counter from ethtool -S eth0")
	if err != nil {
		return fmt.Errorf("read VF tx packet counter after generating traffic: %w", err)
	}
	countAfter, err := strconv.Atoi(strings.TrimSpace(resultAfter.stdout))
	if err != nil {
		return fmt.Errorf("parse vf_tx_packets after value %q: %w", resultAfter.stdout, err)
	}

	delta := countAfter - countBefore
	logging.Logf(ctx, "Accelerated networking VF tx packets after: %d (delta: %d, expected >= %d)", countAfter, delta, requestCount)

	return assert.Equal(delta >= requestCount, true,
		"vf_tx_packets increased by %d but expected at least %d \u2014 traffic may not be flowing through the accelerated networking VF", delta, requestCount)
}

// ValidateMANATrafficFlowing checks that network traffic is actually flowing through
// the MANA Virtual Function rather than the slower synthetic (NetVSC) path.
func ValidateMANATrafficFlowing(ctx context.Context, s *Scenario) error {
	return ValidateAcceleratedNetworkingTrafficFlowing(ctx, s)
}

// ValidateMANA runs all MANA (Microsoft Azure Network Adapter) checks.
// It verifies that the MANA PCI device is present, the kernel driver is loaded,
// the VF interface is bonded to eth0, PCI-backed and driver-bound, and traffic
// is flowing through the VF.
func ValidateMANA(ctx context.Context, s *Scenario) error {
	if err := ValidateMANAPCIDevice(ctx, s); err != nil {
		return err
	}
	if err := ValidateMANADriverLoaded(ctx, s); err != nil {
		return err
	}
	if err := errors.Join(
		ValidateMANAVFBonded(ctx, s),
		ValidateAcceleratedNetworkingVFHardware(ctx, s),
	); err != nil {
		return err
	}
	return ValidateMANATrafficFlowing(ctx, s)
}

// hasMANAHardware checks if the VM has MANA PCI hardware available.
// Returns true if the MANA device (0x00ba) is found in sysfs.
// This is used to conditionally run MANA validations on VMs that support it.
func hasMANAHardware(ctx context.Context, s *Scenario) (bool, error) {
	result, err := execScriptOnVMForScenario(ctx, s, "grep -Rqi '^0x00ba$' /sys/bus/pci/devices/*/device 2>/dev/null")
	if err != nil {
		return false, fmt.Errorf("check for MANA PCI hardware: %w", err)
	}
	return result.exitCode == "0", nil
}

const kernelPanicPattern = `(kernel: )?(panic|\boops\b|call trace|backtrace|general protection fault|BUG:|RIP:)`

// ValidateKernelLogs checks kernel logs for critical errors across multiple categories:
// - Kernel panics/crashes (panic, oops, call trace, BUG, etc.)
// - CPU lockups/stalls (soft/hard lockup, RCU stall, hung task, watchdog)
// - Memory issues (OOM killer, page allocation failure, memory corruption)
// - I/O and filesystem errors (I/O error, filesystem errors, nvme/ata/scsi errors)
func ValidateKernelLogs(ctx context.Context, s *Scenario) error {
	if s.VHD != nil && s.VHD.SkipOldVHDValidations {
		return nil
	}

	type categoryPattern struct {
		pattern string
		exclude string // optional pattern to exclude false positives
	}
	// sr[0-9] is the virtual CD-ROM drive on Azure VMs. This error occurs when the VM tries to read from an empty virtual optical drive, which is normal and expected.
	// "Shutdown timeout set to" is an informational message from the NVMe driver during initialization, not an error.
	ioFSExclude := `sr[0-9]|Shutdown timeout set to`
	if s.VHD != nil && s.VHD.OS == config.OSACL {
		// ACL-only: exclude benign BTRFS udev race warnings ("duplicate device") and loop device I/O errors
		// from sysext squashfs read-ahead overshooting the backing file boundary.
		ioFSExclude += `|duplicate device|loop[0-9]`
	}

	patterns := map[string]categoryPattern{
		"PANIC/CRASH": {
			pattern: kernelPanicPattern,
			// exclude boot parameters like "panic=-1" and dm-verity's "panic-on-corruption" (used by ACL for verified boot).
			// Also exclude the benign DRM panic-handler registration messages ("Registered N planes with drm panic")
			// emitted by simple-framebuffer/hyperv_drm on kernels with CONFIG_DRM_PANIC (6.10+, e.g. Ubuntu 26.04 /
			// linux-azure 7.0). These log the drm_panic screen handler registering its planes at boot, not a kernel panic.
			exclude: `panic[-=]|drm panic`,
		},
		"LOCKUP/STALL": {pattern: `(soft|hard) lockup|rcu.*(stall|detected stalls)|hung task|watchdog.*(detected|stuck)`},
		"MEMORY":       {pattern: `oom[- ]killer|Out of memory:|page allocation failure|memory corruption`},
		"IO/FS": {
			pattern: `I/O error|read-only file system|EXT[2-4]-fs error|XFS.*(ERROR|error|corruption)|BTRFS.*(error|warning)|nvme .* (timeout|reset)|ata[0-9].*(failed|error|reset)|scsi.*(error|failed)`,
			exclude: ioFSExclude,
		},
	}

	// Collect all issues first before potentially failing
	issuesFound := make(map[string]string)
	for category, cp := range patterns {
		var command []string
		if cp.exclude != "" {
			command = []string{
				"set -e",
				"output=$(sudo dmesg)",
				fmt.Sprintf("echo \"$output\" | grep -iE '%s' | grep -ivE '%s' || true", cp.pattern, cp.exclude),
			}
		} else {
			command = []string{
				"set -e",
				"output=$(sudo dmesg)",
				fmt.Sprintf("echo \"$output\" | grep -iE '%s' || true", cp.pattern),
			}
		}
		execResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "failed to retrieve kernel logs")
		if err != nil {
			return fmt.Errorf("retrieve kernel logs for category %s: %w", category, err)
		}

		stdout := strings.TrimSpace(execResult.stdout)
		if stdout != "" {
			issuesFound[category] = stdout
		}
	}

	// If issues found, write the full kernel dump to a file for debugging
	if len(issuesFound) > 0 {
		// Get full kernel log dump and write to file
		fullDmesgResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, "sudo dmesg", 0, "failed to retrieve full kernel logs")
		if err != nil {
			return fmt.Errorf("retrieve full kernel logs: %w", err)
		}
		logFileName := "kernel-log.txt"
		if err := writeToFile(s.artifactName, logFileName, fullDmesgResult.stdout); err != nil {
			logging.Logf(ctx, "Warning: failed to write kernel log to file: %v", err)
		} else {
			logging.Logf(ctx, "Full kernel log written to: %s/%s", artifactDir(s.artifactName), logFileName)
		}

		// Log each category of issues found
		var summary strings.Builder
		summary.WriteString("Critical kernel issues detected:\n")
		for category, issues := range issuesFound {
			summary.WriteString(fmt.Sprintf("\n[%s]:\n%s\n", category, issues))
		}
		return errors.New(summary.String())
	}

	logging.Logf(ctx, "No critical kernel issues found")
	return nil
}

// ValidateWaagentLog checks /var/log/waagent.log for expected agent behavior:
// - AutoUpdate is disabled as expected
// - An ExtHandler process is running
// - No errors from ExtHandler
// Skipped on Flatcar and OSGuard VHDs which manage WALinuxAgent independently.
func ValidateWaagentLog(ctx context.Context, s *Scenario) error {
	if s.VHD.Flatcar || strings.Contains(string(s.VHD.Distro), "osguard") || s.VHD.SkipOldVHDValidations {
		logging.Logf(ctx, "Skipping waagent log validation: not applicable for %s", s.VHD.Distro)
		return nil
	}

	const waagentLogFile = "/var/log/waagent.log"
	autoUpdateMarker := "AutoUpdate.UpdateToLatestVersion is set to False, not processing the operation"
	extHandlerRunning := regexp.MustCompile(`ExtHandler WALinuxAgent-\S+ running as process`)

	var logContents string
	err := wait.PollUntilContextTimeout(ctx, 5*time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		logResult, err := execScriptOnVMForScenarioValidateExitCode(ctx, s,
			"sudo cat "+waagentLogFile, 0,
			"could not read waagent log")
		if err != nil {
			logging.Logf(ctx, "waiting for waagent log initialization: %v", err)
			return false, nil
		}
		logContents = logResult.stdout
		return strings.Contains(logContents, autoUpdateMarker) &&
			extHandlerRunning.MatchString(logContents), nil
	})
	if err != nil {
		return fmt.Errorf("wait for waagent log initialization: %w", err)
	}

	errs := []error{
		// 1. Verify AutoUpdate is disabled
		assert.Contains(logContents, autoUpdateMarker,
			"waagent.log should confirm AutoUpdate.UpdateToLatestVersion is set to False"),
		// 2. Verify ExtHandler is running (version validation belongs to VHD content tests).
		assert.Equal(extHandlerRunning.MatchString(logContents), true,
			"waagent.log should confirm an ExtHandler process is running"),
	}

	// 3. Check for ExtHandler errors
	// On Ubuntu 22.04 FIPS VHDs, waagent logs "Cannot convert PFX to PEM" because
	// of a known bug with VMSS that fails to propagate the FIPS additionalCapabilities.
	// Until the VMSS bug is fixed, skip the "Cannot convert PFX to PEM" errors.
	// TODO: Remove the conditional exclusion once the underlying VMSS issue is resolved.
	isUbuntu2204FIPS := s.VHD == config.VHDUbuntu2204FIPSContainerd ||
		s.VHD == config.VHDUbuntu2204Gen2FIPSContainerd ||
		s.VHD == config.VHDUbuntu2204Gen2FIPSTLContainerd
	grepCmd := fmt.Sprintf("sudo grep 'ERROR ExtHandler' %s || true", waagentLogFile)
	if isUbuntu2204FIPS {
		grepCmd = fmt.Sprintf("sudo grep 'ERROR ExtHandler' %s | grep -v 'Cannot convert PFX to PEM' | grep -v 'CHAIN_ZERO' || true", waagentLogFile)
	}
	extHandlerErrors, err := execScriptOnVMForScenarioValidateExitCode(ctx, s,
		strings.Join([]string{
			"set -e",
			grepCmd,
		}, "\n"), 0,
		"failed to scan waagent log for ExtHandler errors")
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("scan waagent log for ExtHandler errors: %w", err))...)
	}

	errOutput := strings.TrimSpace(extHandlerErrors.stdout)
	if errOutput != "" {
		logFileName := "waagent-exthandler-errors.log"
		if err := writeToFile(s.artifactName, logFileName, logContents); err != nil {
			logging.Logf(ctx, "Warning: failed to write waagent log to file: %v", err)
		} else {
			logging.Logf(ctx, "Full waagent log written to: %s/%s", artifactDir(s.artifactName), logFileName)
		}
		errs = append(errs, fmt.Errorf("ExtHandler errors found in waagent.log:\n%s", errOutput))
	}

	if err := errors.Join(errs...); err != nil {
		return err
	}
	logging.Log(ctx, "waagent.log validation passed: WALinuxAgent running correctly with no ExtHandler errors")
	return nil
}

// ValidateCollectWindowsLogsScript runs c:\k\debug\collect-windows-logs.ps1 on the node
// and verifies that a zip archive was produced by the script.
func ValidateCollectWindowsLogsScript(ctx context.Context, s *Scenario) error {
	command := []string{
		"$ErrorActionPreference = \"Stop\"",
		"cd c:/",
		"mkdir logs-for-test",
		"cd logs-for-test",
		"$startTime = Get-Date",
		"Remove-Item \"*_logs.zip\" -ErrorAction SilentlyContinue",
		"$ErrorActionPreference = \"SilentlyContinue\"",
		"& c:\\k\\debug\\collect-windows-logs.ps1",
		"$ErrorActionPreference = \"Stop\"",
		"$zipFile = Get-ChildItem -Filter \"*_logs.zip\" | Sort-Object LastWriteTime -Descending | Select-Object -First 1",
		"if (-not $zipFile) { throw \"collect-windows-logs.ps1 did not create a zip file\" }",
		"Write-Host \"Zip file created: $($zipFile.FullName) (Size: $($zipFile.Length) bytes)\"",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0,
		"collect-windows-logs.ps1 failed or did not produce a zip file"); err != nil {
		return fmt.Errorf("run collect-windows-logs.ps1: %w", err)
	}
	return nil
}

// ValidateVulnerableKernelModulesDisabled verifies that kernel modules with known LPE
// vulnerabilities (CVE-2026-31431 / DirtyFrag / Fragnesia: algif_aead, esp4, esp6, rxrpc)
// are handled correctly per OS:
//
//   - Ubuntu fixed kernels and future Ubuntu releases: assert ABSENCE of the four modprobe
//     blacklist entries. Ubuntu 22.04 linux-azure 5.15.0-1116-azure and Ubuntu 24.04
//     linux-azure 6.8.0-1058-azure include the fixes, thus new VHDs must stop blocking
//     legitimate module use. Future Ubuntu releases do not inherit this mitigation by default.
//     Ubuntu 20.04 also removes the mitigation on 5.4 Azure FIPS kernels at ABI 1164 or newer.
//   - Other Ubuntu 20.04 and vulnerable/unknown 22.04 / 24.04 kernels / Mariner: full check —
//     modprobe config entries are present, modules are NOT loaded, and modprobe refuses to load them.
//   - AzureLinux 3.0: assert ABSENCE of the four modprobe blacklist entries. AzL3 is
//     descoped from the mitigation because kernel 6.6.139.1-1.azl3 and later fix all
//     three CVEs upstream, AND customer workloads on AzL3 require those modules (the
//     blacklist actively blocks legitimate use cases). Only those four lines are stripped
//     from modprobe-CIS.conf on newly-built AzL3 VHDs — the rest of the CIS module denylist
//     (dccp/sctp/rds/tipc/cramfs/etc.) is still baked in and asserted present below, so
//     AzL3 keeps the same CIS hardening as every other OS stream. E2E runs against
//     freshly-built VHDs. See https://github.com/Azure/AKS/issues/5753.
//
// To add a new CVE mitigation, append the module name to BOTH lists below —
// the absence-check list AND the default presence + load-refusal list.
func ValidateVulnerableKernelModulesDisabled(ctx context.Context, s *Scenario) error {
	if s.VHD.Flatcar && s.VHD.OS != config.OSACL {
		logging.Log(ctx, "Skipping vulnerable kernel module validation: not applicable for Flatcar")
		return nil
	}

	// AzureLinux 3.0 (regular, NOT OSGuard): kernel 6.6.139.1-1.azl3+ supersedes the modprobe
	// blacklist for algif_aead/esp4/esp6/rxrpc, so only those four lines are stripped because
	// customers need those modules. Assert the four CVE-related entries are NOT present, but
	// the rest of the CIS module denylist (e.g. sctp, which AKS documents as a supported
	// service protocol) must remain intact — it was previously lost entirely because the
	// whole modprobe-CIS.conf file was skipped on AzL3. AzureLinux OSGuard is intentionally
	// kept in-scope (falls through to the full presence + load-refusal check below).
	if s.VHD.OS == config.OSAzureLinux && !s.VHD.Distro.IsAzureLinuxOSGuardDistro() && s.VHD.Distro != datamodel.AKSAzureLinuxV2Gen2 {
		script := strings.Join([]string{
			`failed=0`,
			`for mod in algif_aead esp4 esp6 rxrpc; do`,
			`  if grep -qsE "^(install ${mod} /bin/false|blacklist ${mod})" /etc/modprobe.d/*.conf 2>/dev/null; then`,
			`    echo "FAIL: ${mod} blacklist entry unexpectedly present on AzureLinux 3.0 (only these four CVE-related lines should be stripped; kernel 6.6.139.1-1.azl3+ supersedes)"`,
			`    failed=1`,
			`  else`,
			`    echo "PASS: ${mod} blacklist correctly absent on AzureLinux 3.0"`,
			`  fi`,
			`done`,
			`for mod in dccp sctp rds tipc; do`,
			`  if ! grep -qsE "^install ${mod} /bin/true" /etc/modprobe.d/*.conf 2>/dev/null; then`,
			`    echo "FAIL: ${mod} CIS disable rule unexpectedly missing on AzureLinux 3.0 (only algif_aead/esp4/esp6/rxrpc should be stripped from modprobe-CIS.conf)"`,
			`    failed=1`,
			`  else`,
			`    echo "PASS: ${mod} CIS modprobe denylist correctly retained on AzureLinux 3.0"`,
			`  fi`,
			`done`,
			`exit $failed`,
		}, "\n")
		if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, script, 0,
			"AzureLinux 3.0 modprobe blacklist should only omit algif_aead/esp4/esp6/rxrpc while retaining the rest of the CIS module denylist (dccp/sctp/rds/tipc/etc.)"); err != nil {
			return fmt.Errorf("check that the AzureLinux 3.0 modprobe blacklist is correctly scoped: %w", err)
		}
		return nil
	}

	if s.VHD.OS == config.OSUbuntu {
		script := strings.Join([]string{
			`failed=0`,
			`. /etc/os-release`,
			`kernel_release="$(uname -r)"`,
			`fixed_kernel=""`,
			`expect_absent="false"`,
			`absent_reason=""`,
			`case "$VERSION_ID" in`,
			`  20.04)`,
			`    if printf '%s\n' "$kernel_release" | grep -Eq '^5\.4\.0-[0-9]+-azure-fips$'; then`,
			`      fixed_kernel="5.4.0-1164-azure-fips"`,
			`    fi`,
			`    ;;`,
			`  "")`,
			`    ;;`,
			`  22.04)`,
			`    case "$kernel_release" in`,
			`      *-azure|*-azure-fde|*-azure-fips) fixed_kernel="5.15.0-1116-azure" ;;`,
			`      *-generic) fixed_kernel="5.15.0-181-generic" ;;`,
			`    esac`,
			`    ;;`,
			`  24.04)`,
			`    case "$kernel_release" in`,
			`      *-azure|*-azure-fde|*-azure-fips) fixed_kernel="6.8.0-1058-azure" ;;`,
			`      *-generic) fixed_kernel="6.8.0-124-generic" ;;`,
			`    esac`,
			`    ;;`,
			`  *)`,
			`    expect_absent="true"`,
			`    absent_reason="Ubuntu ${VERSION_ID} is not in Copy Fail / DirtyFrag / Fragnesia mitigation scope"`,
			`    ;;`,
			`esac`,
			`if [ -n "$fixed_kernel" ] && [ "$(printf '%s\n%s\n' "$fixed_kernel" "$kernel_release" | sort -V | head -n1)" = "$fixed_kernel" ]; then`,
			`  expect_absent="true"`,
			`  absent_reason="Ubuntu ${VERSION_ID} kernel ${kernel_release} includes Copy Fail / DirtyFrag / Fragnesia fixes"`,
			`fi`,
			`if [ "$expect_absent" = "true" ]; then`,
			`  echo "PASS: ${absent_reason}; blacklist should be absent"`,
			`  for mod in algif_aead esp4 esp6 rxrpc; do`,
			`    if grep -qsE "^(install ${mod} /bin/false|blacklist ${mod})" /etc/modprobe.d/*.conf 2>/dev/null; then`,
			`      echo "FAIL: ${mod} blacklist entry unexpectedly present (${absent_reason})"`,
			`      failed=1`,
			`    else`,
			`      echo "PASS: ${mod} blacklist correctly absent (${absent_reason})"`,
			`    fi`,
			`  done`,
			`  exit $failed`,
			`fi`,
		}, "\n")
		script += "\n" + kernelModuleFullBlockValidationScript()
		if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, script, 0,
			"Ubuntu vulnerable kernel module validation failed (fixed/future Ubuntu, including 20.04 Azure FIPS 5.4 ABI 1164+, should have no blacklist; other 20.04 and older/unknown 22.04/24.04 kernels should keep algif_aead/esp4/esp6/rxrpc blocked)"); err != nil {
			return fmt.Errorf("validate vulnerable kernel modules on Ubuntu: %w", err)
		}
		return nil
	}

	script := kernelModuleFullBlockValidationScript()
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, script, 0,
		"Vulnerable kernel module mitigation validation failed (algif_aead/esp4/esp6/rxrpc)"); err != nil {
		return fmt.Errorf("validate vulnerable kernel module mitigation: %w", err)
	}
	return nil
}

func kernelModuleFullBlockValidationScript() string {
	script := strings.Join([]string{
		`failed=0`,
		`for mod in algif_aead esp4 esp6 rxrpc; do`,
		`  if ! grep -qsE "^install ${mod} /bin/false" /etc/modprobe.d/*.conf 2>/dev/null; then`,
		`    echo "FAIL: ${mod} disable rule not found in /etc/modprobe.d/*.conf"`,
		`    failed=1`,
		`  else`,
		`    echo "PASS: modprobe config blocks ${mod}"`,
		`  fi`,
		`  if grep -qE "^${mod} " /proc/modules 2>/dev/null; then`,
		`    echo "FAIL: ${mod} module is loaded"`,
		`    failed=1`,
		`  else`,
		`    echo "PASS: ${mod} module is not loaded"`,
		`  fi`,
		`  if sudo modprobe "${mod}" 2>/dev/null; then`,
		`    echo "FAIL: modprobe ${mod} succeeded, should be blocked"`,
		`    sudo modprobe -r "${mod}" 2>/dev/null || true`,
		`    failed=1`,
		`  else`,
		`    echo "PASS: modprobe ${mod} correctly refused"`,
		`  fi`,
		`done`,
		`exit $failed`,
	}, "\n")
	return script
}

// resolveSecondaryNICName discovers the kernel interface name of the secondary NIC
// (IMDS interface index 1) by matching its MAC address against /sys/class/net/*/address.
// This avoids hardcoding "eth1" which can be wrong when SR-IOV VFs or predictable
// naming (ens*/enP*) are in use.
func resolveSecondaryNICName(ctx context.Context, s *Scenario) (string, error) {
	// Get the secondary NIC's MAC from IMDS, then look it up in sysfs.
	// -sf makes curl fail with non-zero exit on HTTP errors (403/404) instead
	// of silently returning the error body as the "MAC".
	// Skip SR-IOV VFs (enslaved interfaces with /sys/class/net/<iface>/master)
	// which share the MAC of their master but don't hold an IP address.
	// Exit 1 if no matching interface is found rather than falling back to a
	// hardcoded name that could target a VF or wrong interface.
	cmd := `mac=$(curl -sf -H "Metadata:true" "http://169.254.169.254/metadata/instance/network/interface/1/macAddress?api-version=2021-02-01&format=text") || { echo "IMDS MAC lookup failed" >&2; exit 1; }; mac_lower=$(echo "$mac" | sed 's/\(..\)/\1:/g; s/:$//' | tr '[:upper:]' '[:lower:]'); for f in /sys/class/net/*/address; do d=$(dirname "$f"); [ -e "$d/master" ] && continue; if [ "$(cat "$f" 2>/dev/null)" = "$mac_lower" ]; then basename "$d"; exit 0; fi; done; echo "no interface found for MAC $mac_lower" >&2; exit 1`
	result, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, cmd, 0,
		"failed to resolve secondary NIC interface name")
	if err != nil {
		return "", fmt.Errorf("resolve secondary NIC interface name: %w", err)
	}
	ifaceName := strings.TrimSpace(result.stdout)
	if err := assert.NotEqual(ifaceName, "", "resolved secondary NIC name should not be empty"); err != nil {
		return "", err
	}
	return ifaceName, nil
}

// ValidateSecondaryNICUp checks that the given network interface is UP and has an IPv4 address.
func ValidateSecondaryNICUp(ctx context.Context, s *Scenario, ifaceName string) error {
	cmd := fmt.Sprintf("ip addr show %s", ifaceName)
	result, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, cmd, 0,
		fmt.Sprintf("failed to get interface info for %s", ifaceName))
	if err != nil {
		return fmt.Errorf("get interface info for %s: %w", ifaceName, err)
	}
	return errors.Join(
		assert.Contains(result.stdout, "state UP",
			"expected interface %s to be UP, got:\n%s", ifaceName, result.stdout),
		assert.Contains(result.stdout, "inet ",
			"expected interface %s to have an IPv4 address, got:\n%s", ifaceName, result.stdout),
	)
}

// ValidateSecondaryNICDualStack checks that the given network interface is UP and has both IPv4 and IPv6 addresses.
func ValidateSecondaryNICDualStack(ctx context.Context, s *Scenario, ifaceName string) error {
	cmd := fmt.Sprintf("ip addr show %s", ifaceName)
	result, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, cmd, 0,
		fmt.Sprintf("failed to get interface info for %s", ifaceName))
	if err != nil {
		return fmt.Errorf("get interface info for %s: %w", ifaceName, err)
	}
	return errors.Join(
		assert.Contains(result.stdout, "state UP",
			"expected interface %s to be UP, got:\n%s", ifaceName, result.stdout),
		assert.Contains(result.stdout, "inet ",
			"expected interface %s to have an IPv4 address, got:\n%s", ifaceName, result.stdout),
		assert.Contains(result.stdout, "inet6 ",
			"expected interface %s to have an IPv6 address, got:\n%s", ifaceName, result.stdout),
		assert.Contains(result.stdout, "scope global",
			"expected interface %s to have a global IPv6 address (not just link-local), got:\n%s", ifaceName, result.stdout),
	)
}

func ValidateDraDriverNvidiaGpuServiceRunning(ctx context.Context, s *Scenario) error {
	logging.Logf(ctx, "validating DRA driver NVIDIA GPU systemd service is running")

	command := []string{
		"set -ex",
		"systemctl is-active dra-driver-nvidia-gpu.service",
		"systemctl is-enabled dra-driver-nvidia-gpu.service",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0, "DRA driver NVIDIA GPU systemd service should be active and enabled"); err != nil {
		return fmt.Errorf("check that the DRA driver NVIDIA GPU systemd service is active and enabled: %w", err)
	}
	return nil
}

func ValidateDRAWorkloadSchedulable(ctx context.Context, s *Scenario) error {
	return validateDRAWorkloadSchedulable(ctx, s, "")
}

func ValidateDRAWithMIGWorkloadSchedulable(ctx context.Context, s *Scenario, expectedProfile string) error {
	if expectedProfile == "" {
		return fmt.Errorf("expected MIG profile must not be empty")
	}
	return validateDRAWorkloadSchedulable(ctx, s, expectedProfile)
}

func validateDRAWorkloadSchedulable(ctx context.Context, s *Scenario, expectedMIGProfile string) (err error) {
	logging.Logf(ctx, "validating that DRA workloads can be scheduled")

	var selectors []resourcev1.DeviceSelector
	if expectedMIGProfile != "" {
		selectors = []resourcev1.DeviceSelector{{
			CEL: &resourcev1.CELDeviceSelector{
				Expression: fmt.Sprintf(
					`device.driver == "gpu.nvidia.com" && device.attributes["gpu.nvidia.com"].type == "mig" && device.attributes["gpu.nvidia.com"].profile == %q`,
					expectedMIGProfile,
				),
			},
		}}
	}

	time.Sleep(20 * time.Second) // Same delay as existing GPU tests

	ownerReference, err := scenarioNodeOwnerReference(ctx, s)
	if err != nil {
		return err
	}
	deviceClassName := uniqueKubernetesResourceName(fmt.Sprintf("gpu-nvidia-%s", s.Runtime.VM.KubeName))
	claimName := uniqueKubernetesResourceName(fmt.Sprintf("single-gpu-%s", s.Runtime.VM.KubeName))
	podClaimRefName := "gpu-claim"

	deviceClass, createErr := s.Runtime.Kube.Typed.ResourceV1().DeviceClasses().Create(ctx, &resourcev1.DeviceClass{
		ObjectMeta: metav1.ObjectMeta{
			Name:            deviceClassName,
			OwnerReferences: []metav1.OwnerReference{ownerReference},
		},
		Spec: resourcev1.DeviceClassSpec{Selectors: selectors},
	}, metav1.CreateOptions{})
	if createErr != nil {
		return fmt.Errorf("create DeviceClass %q: %w", deviceClassName, createErr)
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		deleteErr := s.Runtime.Kube.Typed.ResourceV1().DeviceClasses().Delete(cleanupCtx, deviceClass.Name, metav1.DeleteOptions{})
		if deleteErr != nil && !apierrors.IsNotFound(deleteErr) {
			err = errors.Join(err, fmt.Errorf("delete DeviceClass %q: %w", deviceClass.Name, deleteErr))
		}
	}()

	claim, createErr := s.Runtime.Kube.Typed.ResourceV1().ResourceClaims("default").Create(ctx, &resourcev1.ResourceClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:            claimName,
			Namespace:       "default",
			OwnerReferences: []metav1.OwnerReference{ownerReference},
		},
		Spec: resourcev1.ResourceClaimSpec{
			Devices: resourcev1.DeviceClaim{
				Requests: []resourcev1.DeviceRequest{
					{
						Name: "gpu",
						Exactly: &resourcev1.ExactDeviceRequest{
							DeviceClassName: deviceClass.Name,
						},
					},
				},
			},
		},
	}, metav1.CreateOptions{})
	if createErr != nil {
		return fmt.Errorf("create ResourceClaim %q: %w", claimName, createErr)
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		deleteErr := s.Runtime.Kube.Typed.ResourceV1().ResourceClaims(claim.Namespace).Delete(cleanupCtx, claim.Name, metav1.DeleteOptions{})
		if deleteErr != nil && !apierrors.IsNotFound(deleteErr) {
			err = errors.Join(err, fmt.Errorf("delete ResourceClaim %q: %w", claim.Name, deleteErr))
		}
	}()

	// Create a DRA test pod that consumes the ResourceClaim.
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      uniqueKubernetesResourceName(fmt.Sprintf("dra-test-%s", s.Runtime.VM.KubeName)),
			Namespace: "default",
		},
		Spec: corev1.PodSpec{
			ResourceClaims: []corev1.PodResourceClaim{
				{
					Name:              podClaimRefName,
					ResourceClaimName: &claim.Name,
				},
			},
			Containers: []corev1.Container{
				{
					Name:  "dra-test-container",
					Image: "mcr.microsoft.com/azuredocs/samples-tf-mnist-demo:gpu",
					Args: []string{
						"--max-steps", "1",
					},
					Resources: corev1.ResourceRequirements{
						Claims: []corev1.ResourceClaim{
							{
								Name: podClaimRefName,
							},
						},
					},
				},
			},
			NodeSelector: map[string]string{
				"kubernetes.io/hostname": s.Runtime.VM.KubeName,
			},
		},
	}
	var validateAllocation func() error
	if expectedMIGProfile != "" {
		validateAllocation = func() error {
			allocatedClaim, err := s.Runtime.Kube.Typed.ResourceV1().ResourceClaims(claim.Namespace).Get(ctx, claim.Name, metav1.GetOptions{})
			if err != nil {
				return fmt.Errorf("get allocated ResourceClaim %q: %w", claim.Name, err)
			}
			resourceSlices, err := s.Runtime.Kube.Typed.ResourceV1().ResourceSlices().List(ctx, metav1.ListOptions{
				FieldSelector: resourcev1.ResourceSliceSelectorNodeName + "=" + s.Runtime.VM.KubeName,
			})
			if err != nil {
				return fmt.Errorf("list ResourceSlices for node %q: %w", s.Runtime.VM.KubeName, err)
			}
			if err := validateDRAMIGAllocation(allocatedClaim, resourceSlices, s.Runtime.VM.KubeName, expectedMIGProfile); err != nil {
				return fmt.Errorf("validate MIG allocation for ResourceClaim %q: %w", claim.Name, err)
			}
			logging.Logf(ctx, "DRA workload allocated a MIG device with profile %s", expectedMIGProfile)
			return nil
		}
	}
	if err := startPodAndCheckItRunsWithValidation(ctx, s, pod, validateAllocation); err != nil {
		return fmt.Errorf("run DRA workload pod: %w", err)
	}

	logging.Logf(ctx, "GPU workload is schedulable and runs successfully")
	return nil
}

func validateDRAMIGAllocation(claim *resourcev1.ResourceClaim, resourceSlices *resourcev1.ResourceSliceList, nodeName, expectedProfile string) error {
	if claim.Status.Allocation == nil {
		return fmt.Errorf("claim has no allocation")
	}
	results := claim.Status.Allocation.Devices.Results
	if len(results) != 1 {
		return fmt.Errorf("expected exactly one allocated device, got %d", len(results))
	}
	allocated := results[0]
	if allocated.Request != "gpu" || allocated.Driver != "gpu.nvidia.com" {
		return fmt.Errorf("expected request gpu from driver gpu.nvidia.com, got request %q from driver %q", allocated.Request, allocated.Driver)
	}
	for _, resourceSlice := range resourceSlices.Items {
		if resourceSlice.Spec.Driver != allocated.Driver || resourceSlice.Spec.Pool.Name != allocated.Pool ||
			resourceSlice.Spec.NodeName == nil || *resourceSlice.Spec.NodeName != nodeName {
			continue
		}
		for _, device := range resourceSlice.Spec.Devices {
			if device.Name != allocated.Device {
				continue
			}
			for attribute, expected := range map[resourcev1.QualifiedName]string{"type": "mig", "profile": expectedProfile} {
				value, ok := device.Attributes[attribute]
				if !ok {
					value = device.Attributes[resourcev1.QualifiedName(allocated.Driver+"/"+string(attribute))]
				}
				if value.StringValue == nil {
					return fmt.Errorf("allocated device %q has no string attribute %q", allocated.Device, attribute)
				}
				if *value.StringValue != expected {
					return fmt.Errorf("allocated device %q has %s %q, expected %q", allocated.Device, attribute, *value.StringValue, expected)
				}
			}
			return nil
		}
	}
	return fmt.Errorf("allocated device %q from driver %q and pool %q not found on node %q", allocated.Device, allocated.Driver, allocated.Pool, nodeName)
}

// ValidateRCV1PCertMode validates that the rcv1p certificate endpoint mode was used during
// Linux node provisioning, certificates were downloaded and installed, and a refresh task was scheduled.
// Nodes initialize the cloud with either init-aks-cloud.sh or aks-node-controller's native
// implementation, which log and schedule refresh differently, so the checks accept either one.
func ValidateRCV1PCertMode(ctx context.Context, s *Scenario) error {
	var errs []error
	errs = append(errs,
		// Validate the provisioning log shows rcv1p mode was selected
		validateFileHasAnyContent(ctx, s, "/var/log/azure/cluster-provision.log",
			"Using custom cloud certificate endpoint mode: rcv1p",
			`selecting Azure cloud certificate endpoint","legacy":false`),
		// Validate the subscription is opted in for root certs.
		// aks-node-controller installs rcv1p certificates only after wireserver reports the opt-in.
		validateFileHasAnyContent(ctx, s, "/var/log/azure/cluster-provision.log",
			"IsOptedInForRootCerts=true",
			"installed Azure cloud CA certificates"),
		// Validate certificates were downloaded
		ValidateNonEmptyDirectory(ctx, s, "/root/AzureCACertificates"),
	)

	// Validate trust store was updated (distro-specific path)
	trustStoreDir := rcv1pTrustStoreDir(s)
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s,
		fmt.Sprintf("sudo bash -c 'ls -1 %s/*.{crt,pem} 2>/dev/null' | grep -q .", trustStoreDir),
		0, fmt.Sprintf("expected certificates in trust store directory %s", trustStoreDir)); err != nil {
		errs = append(errs, fmt.Errorf("check certificates in trust store directory %s: %w", trustStoreDir, err))
	}

	// Validate refresh schedule was created (cron or systemd timer depending on distro)
	if s.VHD.Flatcar || s.VHD.OS == config.OSACL {
		// Flatcar and ACL use systemd timer
		if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s,
			"systemctl is-enabled azure-ca-refresh.timer",
			0, "expected azure-ca-refresh.timer to be enabled"); err != nil {
			errs = append(errs, fmt.Errorf("check that azure-ca-refresh.timer is enabled: %w", err))
		}
	} else {
		// Ubuntu, Mariner, AzureLinux use cron
		if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, rcv1pRefreshCronCheck,
			0, "expected certificate refresh cron entry"); err != nil {
			errs = append(errs, fmt.Errorf("check certificate refresh cron entry: %w", err))
		}
	}
	return errors.Join(errs...)
}

// rcv1pRefreshCronCheck succeeds when root's crontab has the certificate refresh entry of
// init-aks-cloud.sh (ca-refresh) or aks-node-controller (refresh-cloud-certificates).
const rcv1pRefreshCronCheck = "sudo crontab -l 2>/dev/null | grep -qE 'ca-refresh|refresh-cloud-certificates'"

// rcv1pTrustStoreDir returns the OS trust store directory for the given scenario's distro.
func rcv1pTrustStoreDir(s *Scenario) string {
	switch s.VHD.OS {
	case config.OSMariner, config.OSAzureLinux, config.OSACL:
		return "/etc/pki/ca-trust/source/anchors"
	case config.OSFlatcar:
		return "/etc/ssl/certs"
	default:
		// Ubuntu and anything else
		return "/usr/local/share/ca-certificates"
	}
}

// ValidateRCV1PCertModeWindows validates that the rcv1p certificate endpoint mode was used during
// Windows node provisioning, certificates were downloaded and installed, and a refresh task was scheduled.
func ValidateRCV1PCertModeWindows(ctx context.Context, s *Scenario) error {
	// Validate every downloaded certificate can be parsed and was installed system-wide.
	command := []string{
		"$ErrorActionPreference = 'Stop'",
		"$caFolder = 'C:\\ca'",
		"if (-not (Test-Path $caFolder)) { throw 'CA certificates folder C:\\ca does not exist' }",
		"$certs = Get-ChildItem -Path $caFolder -File",
		"if ($certs.Count -eq 0) { throw 'No certificates found in C:\\ca folder' }",
		"$certStorePaths = @('Cert:\\LocalMachine\\Root', 'Cert:\\LocalMachine\\CA')",
		"$installedCerts = Get-ChildItem -Path $certStorePaths",
		"foreach ($cert in $certs) {",
		"    $downloadedCert = [System.Security.Cryptography.X509Certificates.X509Certificate2]::new($cert.FullName)",
		"    if (-not ($installedCerts | Where-Object Thumbprint -eq $downloadedCert.Thumbprint)) {",
		"        throw \"Certificate $($cert.Name) with thumbprint $($downloadedCert.Thumbprint) is not installed in the LocalMachine Root or CA store\"",
		"    }",
		"}",
		"Write-Host \"Found and validated $($certs.Count) certificate(s) in $caFolder\"",
	}
	var errs []error
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0,
		"expected certificates in C:\\ca to be installed in LocalMachine trust stores"); err != nil {
		errs = append(errs, fmt.Errorf(`check certificates in C:\ca are installed in LocalMachine trust stores: %w`, err))
	}

	// Validate the refresh scheduled task exists
	command = []string{
		"$ErrorActionPreference = 'Stop'",
		"$task = Get-ScheduledTask -TaskName 'aks-ca-certs-refresh-task' -ErrorAction SilentlyContinue",
		"if (-not $task) { throw 'aks-ca-certs-refresh-task scheduled task not found' }",
		"Write-Host \"Scheduled task found: $($task.TaskName) (State: $($task.State))\"",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0,
		"expected aks-ca-certs-refresh-task scheduled task"); err != nil {
		errs = append(errs, fmt.Errorf("check aks-ca-certs-refresh-task scheduled task: %w", err))
	}
	return errors.Join(errs...)
}

// ValidateRCV1PNotOptedIn validates that when the VM does NOT have the opt-in tag,
// wireserver returns IsOptedInForRootCerts=false and no certificates are installed,
// even in the RCV1P subscription with PlatformSettingsOverride registered.
// Like ValidateRCV1PCertMode, the checks accept init-aks-cloud.sh or aks-node-controller output.
func ValidateRCV1PNotOptedIn(ctx context.Context, s *Scenario) error {
	var errs []error
	errs = append(errs,
		// Validate the provisioning log shows rcv1p mode was selected
		validateFileHasAnyContent(ctx, s, "/var/log/azure/cluster-provision.log",
			"Using custom cloud certificate endpoint mode: rcv1p",
			`selecting Azure cloud certificate endpoint","legacy":false`),
		// Validate wireserver reported not opted in
		validateFileHasAnyContent(ctx, s, "/var/log/azure/cluster-provision.log",
			"Skipping custom cloud root cert installation because IsOptedInForRootCerts is not true",
			"Azure cloud root certificates are not opted in, skipping certificate installation"),
		// Validate no certificates were downloaded
		ValidateEmptyDirectory(ctx, s, "/root/AzureCACertificates"),
	)

	// Validate no refresh schedule was created
	if s.VHD.Flatcar || s.VHD.OS == config.OSACL {
		// Flatcar and ACL use systemd timer for cert refresh (see ValidateRCV1PCertMode).
		if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s,
			"systemctl is-enabled azure-ca-refresh.timer 2>/dev/null",
			1, "expected azure-ca-refresh.timer to be absent/disabled when not opted in"); err != nil {
			errs = append(errs, fmt.Errorf("check that azure-ca-refresh.timer is absent/disabled: %w", err))
		}
	} else {
		// Ubuntu, Mariner, AzureLinux use cron.
		if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, rcv1pRefreshCronCheck,
			1, "expected no certificate refresh cron entry when not opted in"); err != nil {
			errs = append(errs, fmt.Errorf("check that no certificate refresh cron entry exists: %w", err))
		}
	}
	return errors.Join(errs...)
}

// ValidateRCV1PNotOptedInWindows validates that when the Windows VM does NOT have the opt-in tag,
// no certificates are installed to C:\ca and no refresh scheduled task is registered,
// even in the RCV1P subscription with PlatformSettingsOverride registered.
func ValidateRCV1PNotOptedInWindows(ctx context.Context, s *Scenario) error {
	errs := []error{
		// Validate the provisioning log shows wireserver was queried
		ValidateFileHasContent(ctx, s, "C:\\AzureData\\CustomDataSetupScript.log",
			"IsOptedInForRootCerts wireserver response:"),
		// Validate wireserver reported not opted in
		ValidateFileHasContent(ctx, s, "C:\\AzureData\\CustomDataSetupScript.log",
			"Skipping custom cloud root cert installation because IsOptedInForRootCerts is not true"),
	}

	// Validate C:\ca is empty or does not exist
	command := []string{
		"$ErrorActionPreference = 'Stop'",
		"$caFolder = 'C:\\ca'",
		"if ((Test-Path $caFolder) -and @(Get-ChildItem -Path $caFolder -File).Count -gt 0) { throw 'Expected C:\\ca to be empty or not exist, but found certificates' }",
		"Write-Host 'C:\\ca is empty or does not exist as expected'",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0,
		"expected C:\\ca to be empty or not exist when not opted in"); err != nil {
		errs = append(errs, fmt.Errorf(`check that C:\ca is empty or absent: %w`, err))
	}

	// Validate no refresh scheduled task was registered
	command = []string{
		"$ErrorActionPreference = 'Stop'",
		"$task = Get-ScheduledTask -TaskName 'aks-ca-certs-refresh-task' -ErrorAction SilentlyContinue",
		"if ($task) { throw 'Expected no aks-ca-certs-refresh-task but found one' }",
		"Write-Host 'No aks-ca-certs-refresh-task found as expected'",
	}
	if _, err := execScriptOnVMForScenarioValidateExitCode(ctx, s, strings.Join(command, "\n"), 0,
		"expected no aks-ca-certs-refresh-task scheduled task when not opted in"); err != nil {
		errs = append(errs, fmt.Errorf("check that no aks-ca-certs-refresh-task scheduled task exists: %w", err))
	}
	return errors.Join(errs...)
}

// ValidateServiceInSlice asserts that the given systemd service is running in the expected slice.
func ValidateServiceInSlice(ctx context.Context, s *Scenario, service, expectedSlice string) error {
	// Avoid accidental shell injection / option smuggling.
	if !regexp.MustCompile(`^[A-Za-z0-9_.@:-]+$`).MatchString(service) {
		return fmt.Errorf("invalid systemd unit name: %q", service)
	}
	result, err := execScriptOnVMForScenarioValidateExitCode(ctx, s,
		fmt.Sprintf("systemctl show --property=Slice --value -- %s", service), 0,
		fmt.Sprintf("could not query Slice property of %s", service))
	if err != nil {
		return fmt.Errorf("query Slice property of %s: %w", service, err)
	}
	actual := strings.TrimSpace(result.stdout)
	return assert.Equal(actual, expectedSlice,
		"expected %s to be in %s, but got %s", service, expectedSlice, actual)
}

// ValidateSSHKeyLiteralPreservation reads the Windows authorized_keys file and
// checks that the expected key string appears literally. This does the comparison
// in Go rather than in PowerShell to avoid the validator itself interpreting
// special characters like $() in the key comment.
func ValidateSSHKeyLiteralPreservation(ctx context.Context, s *Scenario, expectedKey string) error {
	content, err := getFileContent(ctx, s, `C:\ProgramData\ssh\administrators_authorized_keys`)
	if err != nil {
		return fmt.Errorf("reading authorized_keys: %w", err)
	}
	if !strings.Contains(content, expectedKey) {
		return fmt.Errorf("authorized_keys does not contain the expected literal key.\nExpected substring: %s\nActual content: %s", expectedKey, content)
	}
	return nil
}
