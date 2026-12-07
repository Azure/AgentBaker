package nodeconfigutils

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	aksnodeconfigv1 "github.com/Azure/agentbaker/aks-node-controller/pkg/gen/aksnodeconfig/v1"
	"github.com/Masterminds/semver/v3"
)

// validateAndNormalize validates provisioning settings and normalizes kubelet settings in place.
func validateAndNormalize(cfg *aksnodeconfigv1.Configuration) error {
	if cfg == nil {
		return fmt.Errorf("AKSNodeConfig is required")
	}
	if cfg.GetVersion() != "v0" && cfg.GetVersion() != "v1" {
		return fmt.Errorf("unsupported version: %s", cfg.GetVersion())
	}
	if err := validateCustomLinuxOSConfig(cfg.GetCustomLinuxOsConfig()); err != nil {
		return err
	}
	if err := validateContainerdConfig(cfg.GetContainerdConfig()); err != nil {
		return err
	}

	kubelet := cfg.GetKubeletConfig()
	if kubelet == nil {
		return nil
	}
	version, err := semver.NewVersion(cfg.GetKubernetesVersion())
	if err != nil {
		return fmt.Errorf("invalid kubernetes_version: %w", err)
	}
	gates, err := parseFeatureGates(kubelet.GetKubeletFlags()["--feature-gates"])
	if err != nil {
		return err
	}

	flags := kubelet.GetKubeletFlags()
	if flags == nil {
		flags = make(map[string]string)
		kubelet.KubeletFlags = flags
	}
	for _, flag := range []string{
		"--dynamic-config-dir", "--non-masquerade-cidr",
		"--cni-bin-dir", "--cni-cache-dir", "--cni-conf-dir", "--docker-endpoint",
		"--image-pull-progress-deadline", "--network-plugin", "--network-plugin-mtu",
	} {
		delete(flags, flag)
	}
	// Kata nodes default RuntimeClassInImageCriApi=true so kubelet passes the pod's RuntimeClass handler to PullImage,
	// and kata-v2 images are unpacked once, straight into erofs. It is only a default: a value that is already set wins.
	_, cliSetsRuntimeClass := gates["RuntimeClassInImageCriApi"]
	_, fileSetsRuntimeClass := kubelet.GetKubeletConfigFileConfig().GetFeatureGates()["RuntimeClassInImageCriApi"]
	// A config file that kubelet never loads doesn't count. "Already set" includes a default added by an earlier
	// Validate run, such as RP's before it sends the config, which keeps normalization idempotent.
	runtimeClassSet := cliSetsRuntimeClass || (kubelet.GetEnableKubeletConfigFile() && fileSetsRuntimeClass)
	// defaultRuntimeClass tells normalizeFeatureGates to add RuntimeClassInImageCriApi=true, on 1.29+ where the gate
	// exists, to each gate map it normalizes: the command-line flags and/or the config file.
	defaultRuntimeClass := cfg.GetIsKata() && !runtimeClassSet
	normalizeFeatureGateFlag(kubelet, gates, version, defaultRuntimeClass)
	kubeReserved, systemReserved := normalizeReservedCgroupFlags(kubelet)
	if version.GreaterThanEqual(semver.MustParse("1.34.0")) {
		delete(flags, "--streaming-connection-idle-timeout")
	}
	normalizeKubeletConfigFile(kubelet.GetKubeletConfigFileConfig(), version, kubeReserved, systemReserved, defaultRuntimeClass)
	return nil
}

func validateContainerdConfig(cfg *aksnodeconfigv1.ContainerdConfig) error {
	if cfg != nil && cfg.ImagePullProgressTimeout != nil {
		duration, err := time.ParseDuration(cfg.GetImagePullProgressTimeout())
		if err != nil {
			return fmt.Errorf("containerd_config.image_pull_progress_timeout: %w", err)
		}
		if duration < 0 {
			return fmt.Errorf("containerd_config.image_pull_progress_timeout must not be negative")
		}
	}
	return nil
}

func validateCustomLinuxOSConfig(osConfig *aksnodeconfigv1.CustomLinuxOsConfig) error {
	sysctls := osConfig.GetSysctlConfig()
	for _, field := range []struct {
		name, value string
	}{
		{"net_ipv4_ip_local_port_range", sysctls.GetNetIpv4IpLocalPortRange()},
		{"net_ipv4_ip_local_reserved_ports", sysctls.GetNetIpv4IpLocalReservedPorts()},
		{"net_ipv4_tcp_rmem", sysctls.GetNetIpv4TcpRmem()},
		{"net_ipv4_tcp_wmem", sysctls.GetNetIpv4TcpWmem()},
	} {
		if strings.ContainsAny(field.value, "\r\n") {
			return fmt.Errorf("custom_linux_os_config.sysctl_config.%s must not contain CR or LF", field.name)
		}
	}
	for _, field := range []struct {
		name, value string
		allowed     []string
	}{
		{"transparent_hugepage_support", osConfig.GetTransparentHugepageSupport(), []string{"always", "madvise", "never"}},
		{"transparent_defrag", osConfig.GetTransparentDefrag(), []string{"always", "defer", "defer+madvise", "madvise", "never"}},
	} {
		if field.value != "" && !slices.Contains(field.allowed, field.value) {
			return fmt.Errorf("custom_linux_os_config.%s value %q is invalid; allowed values are: %s",
				field.name, field.value, strings.Join(field.allowed, ", "))
		}
	}
	return nil
}

func parseFeatureGates(raw string) (map[string]bool, error) {
	gates := make(map[string]bool)
	for entry := range strings.SplitSeq(raw, ",") {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		key, value, ok := strings.Cut(entry, "=")
		enabled, err := strconv.ParseBool(strings.TrimSpace(value))
		if !ok || strings.TrimSpace(key) == "" || err != nil {
			return nil, fmt.Errorf("invalid kubelet feature gate %q", entry)
		}
		gates[strings.TrimSpace(key)] = enabled
	}
	return gates, nil
}

func normalizeFeatureGateFlag(kubelet *aksnodeconfigv1.KubeletConfig, gates map[string]bool, version *semver.Version, defaultRuntimeClass bool) {
	flags := kubelet.GetKubeletFlags()
	servingRotation := kubelet.GetEnableKubeletConfigFile() && kubelet.GetKubeletConfigFileConfig().GetServerTlsBootstrap()
	rotationFlag, hasRotationFlag := flags["--rotate-server-certificates"]
	if hasRotationFlag {
		servingRotation = rotationFlag == "true"
	}
	_, hasGateFlag := flags["--feature-gates"]
	// Do not introduce a CLI map that could override an existing config-file map.
	if hasGateFlag || hasRotationFlag || !kubelet.GetEnableKubeletConfigFile() {
		normalizeFeatureGates(gates, version, servingRotation, defaultRuntimeClass)
	}
	keys := make([]string, 0, len(gates))
	for key := range gates {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	pairs := make([]string, 0, len(keys))
	for _, key := range keys {
		pairs = append(pairs, fmt.Sprintf("%s=%t", key, gates[key]))
	}
	if len(pairs) == 0 {
		delete(flags, "--feature-gates")
	} else {
		flags["--feature-gates"] = strings.Join(pairs, ",")
	}
}

func normalizeReservedCgroupFlags(kubelet *aksnodeconfigv1.KubeletConfig) (string, string) {
	flags := kubelet.GetKubeletFlags()
	var enforced []string
	if kubelet.GetEnableKubeletConfigFile() {
		enforced = kubelet.GetKubeletConfigFileConfig().GetEnforceNodeAllocatable()
	}
	// Command-line enforcement overrides the config file when both are provided.
	if raw, ok := flags["--enforce-node-allocatable"]; ok {
		raw = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(raw), "["), "]")
		enforced = strings.Split(raw, ",")
	}
	kubeReserved, systemReserved := reservedCgroups(enforced)
	delete(flags, "--kube-reserved-cgroup")
	delete(flags, "--system-reserved-cgroup")
	if _, ok := flags["--enforce-node-allocatable"]; ok || !kubelet.GetEnableKubeletConfigFile() {
		if kubeReserved != "" {
			flags["--kube-reserved-cgroup"] = kubeReserved
			flags["--system-reserved-cgroup"] = systemReserved
		}
	}
	return kubeReserved, systemReserved
}

func normalizeKubeletConfigFile(fileConfig *aksnodeconfigv1.KubeletConfigFileConfig, version *semver.Version,
	kubeReserved, systemReserved string, defaultRuntimeClass bool) {
	if fileConfig == nil {
		return
	}
	if fileConfig.FeatureGates == nil {
		fileConfig.FeatureGates = make(map[string]bool)
	}
	normalizeFeatureGates(fileConfig.GetFeatureGates(), version, fileConfig.GetServerTlsBootstrap(), defaultRuntimeClass)
	fileConfig.KubeReservedCgroup = kubeReserved
	fileConfig.SystemReservedCgroup = systemReserved
	if version.GreaterThanEqual(semver.MustParse("1.34.0")) {
		fileConfig.StreamingConnectionIdleTimeout = ""
	}
}

func normalizeFeatureGates(gates map[string]bool, version *semver.Version, servingRotation, defaultRuntimeClass bool) {
	if servingRotation {
		gates["RotateKubeletServerCertificate"] = true
	}
	if version.GreaterThanEqual(semver.MustParse("1.24.0")) {
		delete(gates, "DynamicKubeletConfig")
	} else if version.GreaterThanEqual(semver.MustParse("1.11.0")) {
		gates["DynamicKubeletConfig"] = false
	}
	if version.GreaterThanEqual(semver.MustParse("1.20.0")) && version.LessThan(semver.MustParse("1.25.0")) {
		gates["DisableAcceleratorUsageMetrics"] = false
	}
	// The gate makes kubelet pass the RuntimeClass handler to PullImage, so kata-v2 images unpack straight into erofs.
	if defaultRuntimeClass && version.GreaterThanEqual(semver.MustParse("1.29.0")) {
		if _, set := gates["RuntimeClassInImageCriApi"]; !set {
			gates["RuntimeClassInImageCriApi"] = true
		}
	}
}

func reservedCgroups(enforced []string) (string, string) {
	var kube, system bool
	for _, value := range enforced {
		switch strings.TrimSpace(value) {
		case "kube-reserved":
			kube = true
		case "system-reserved":
			system = true
		}
	}
	if kube && system {
		// Keep aligned with cse_helpers.sh::ensureKubeletCgroupHierarchy.
		return "/kubereserved.slice", "/system.slice"
	}
	return "", ""
}
