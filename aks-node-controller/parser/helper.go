/*
Portions Copyright (c) Microsoft Corporation.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Parser helpers are used to get values of the env variables and pass to the provision scripts execution. For example, default values, values computed by others, etc.
package parser

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"text/template"

	"github.com/Azure/agentbaker/aks-node-controller/helpers"
	aksnodeconfigv1 "github.com/Azure/agentbaker/aks-node-controller/pkg/gen/aksnodeconfig/v1"
	"github.com/Azure/agentbaker/aks-node-controller/pkg/gpu"
	"github.com/Masterminds/semver/v3"
	"google.golang.org/protobuf/encoding/protojson"
)

var (
	//go:embed templates/kubenet-cni.json.gtpl
	kubenetTemplateContent []byte
	//go:embed templates/containerd_transfer_config.toml.gtpl
	containerdTransferConfigTemplateText string
	//go:embed  templates/containerd.toml.gtpl
	containerdConfigTemplateText string
	containerdConfigTemplate     = template.Must(
		template.Must(template.New("containerdconfig").Funcs(getFuncMapForContainerdConfigTemplate()).Parse(containerdTransferConfigTemplateText)).Parse(containerdConfigTemplateText),
	)
	//go:embed  templates/containerd_no_GPU.toml.gtpl
	containerdConfigNoGPUTemplateText string
	containerdConfigNoGPUTemplate     = template.Must(
		template.Must(template.New("nogpucontainerdconfig").Funcs(getFuncMapForContainerdConfigTemplate()).Parse(containerdTransferConfigTemplateText)).Parse(containerdConfigNoGPUTemplateText),
	)
	//go:embed  templates/containerd_v2.toml.gtpl
	containerdV2ConfigTemplateText string
	containerdV2ConfigTemplate     = template.Must(
		template.Must(template.New("containerdv2config").Funcs(getFuncMapForContainerdConfigTemplate()).Parse(containerdTransferConfigTemplateText)).Parse(containerdV2ConfigTemplateText),
	)
	//go:embed  templates/containerd_v2_no_GPU.toml.gtpl
	containerdV2ConfigNoGPUTemplateText string
	containerdV2ConfigNoGPUTemplate     = template.Must(
		template.Must(template.New("nogpucontainerdv2config").Funcs(getFuncMapForContainerdConfigTemplate()).Parse(containerdTransferConfigTemplateText)).Parse(containerdV2ConfigNoGPUTemplateText),
	)

	//go:embed templates/localdns.toml.gtpl
	localDnsCorefileTemplateText string
	localDnsCorefileTemplate     = template.Must(
		template.New("localdnscorefile").Funcs(getFuncMapForLocalDnsCorefileTemplate()).Parse(localDnsCorefileTemplateText),
	)
)

func getFuncMap() template.FuncMap {
	return template.FuncMap{
		"getInitAKSCloudFilepath": getInitAKSCloudFilepath,
		"getIsAksCustomCloud":     getIsAksCustomCloud,
		"getCloudLocation":        getCloudLocation,
	}
}

func getFuncMapForContainerdConfigTemplate() template.FuncMap {
	return template.FuncMap{
		"derefBool":                        deref[bool],
		"getEnsureNoDupePromiscuousBridge": getEnsureNoDupePromiscuousBridge,
		"isKubernetesVersionGe":            IsKubernetesVersionGe,
		"getHasDataDir":                    getHasDataDir,
		"getEnableNvidia":                  getEnableNvidia,
	}
}

func getStringFromVMType(enum aksnodeconfigv1.VmType) string {
	switch enum {
	case aksnodeconfigv1.VmType_VM_TYPE_STANDARD:
		return helpers.VMTypeStandard
	case aksnodeconfigv1.VmType_VM_TYPE_VMSS:
		return helpers.VMTypeVmss
	case aksnodeconfigv1.VmType_VM_TYPE_UNSPECIFIED:
		return ""
	default:
		return ""
	}
}

func getStringFromNetworkPluginType(enum aksnodeconfigv1.NetworkPlugin) string {
	switch enum {
	case aksnodeconfigv1.NetworkPlugin_NETWORK_PLUGIN_AZURE:
		return helpers.NetworkPluginAzure
	case aksnodeconfigv1.NetworkPlugin_NETWORK_PLUGIN_KUBENET:
		return helpers.NetworkPluginKubenet
	case aksnodeconfigv1.NetworkPlugin_NETWORK_PLUGIN_NONE:
		// The scriptful (NBC/CSE) path emits the raw "none" string for the network
		// plugin; mirror it here so NETWORK_PLUGIN matches for BYO-CNI clusters.
		return helpers.NetworkPluginNone
	case aksnodeconfigv1.NetworkPlugin_NETWORK_PLUGIN_UNSPECIFIED:
		return ""
	}
	return ""
}

func getStringFromNetworkPolicyType(enum aksnodeconfigv1.NetworkPolicy) string {
	switch enum {
	case aksnodeconfigv1.NetworkPolicy_NETWORK_POLICY_AZURE:
		return helpers.NetworkPolicyAzure
	case aksnodeconfigv1.NetworkPolicy_NETWORK_POLICY_CALICO:
		return helpers.NetworkPolicyCalico
	case aksnodeconfigv1.NetworkPolicy_NETWORK_POLICY_CILIUM:
		return helpers.NetworkPolicyCilium
	case aksnodeconfigv1.NetworkPolicy_NETWORK_POLICY_NONE:
		// The scriptful (NBC/CSE) path emits the raw "none" string for the network
		// policy; mirror it here so NETWORK_POLICY matches when policy is "none".
		return helpers.NetworkPolicyNone
	case aksnodeconfigv1.NetworkPolicy_NETWORK_POLICY_UNSPECIFIED:
		return ""
	}
	return ""
}

// Default and LoadBalancerConfig_UNSPECIFIED should both return ""
func getStringFromLoadBalancerSkuType(enum aksnodeconfigv1.LoadBalancerSku) string {
	switch enum {
	case aksnodeconfigv1.LoadBalancerSku_LOAD_BALANCER_SKU_BASIC:
		return helpers.LoadBalancerBasic
	case aksnodeconfigv1.LoadBalancerSku_LOAD_BALANCER_SKU_STANDARD:
		return helpers.LoadBalancerStandard
	case aksnodeconfigv1.LoadBalancerSku_LOAD_BALANCER_SKU_UNSPECIFIED:
		return ""
	default:
		return ""
	}
}

// deref is a helper function to dereference a pointer of any type to its value.
func deref[T any](p *T) T {
	if p == nil {
		var zeroValue T
		return zeroValue
	}
	return *p
}

func getStringifiedStringArray(arr []string, delimiter string) string {
	if len(arr) == 0 {
		return ""
	}

	return strings.Join(arr, delimiter)
}

// getKubenetTemplate returns the base64 encoded Kubenet template.
func getKubenetTemplate() string {
	return base64.StdEncoding.EncodeToString(kubenetTemplateContent)
}

// getContainerdConfigBase64 returns the base64 encoded containerd config depending on whether the node is with GPU or not.
func getContainerdConfigBase64(aksnodeconfig *aksnodeconfigv1.Configuration, containerdVersion string) string {
	if aksnodeconfig == nil {
		return ""
	}

	containerdConfig, err := containerdConfigFromAKSNodeConfig(aksnodeconfig, false, containerdVersion)
	if err != nil {
		return fmt.Sprintf("error getting containerd config from node bootstrap variables: %v", err)
	}

	return base64.StdEncoding.EncodeToString([]byte(containerdConfig))
}

// getNoGPUContainerdConfigBase64 returns the base64 encoded containerd config depending on whether the node is with GPU or not.
func getNoGPUContainerdConfigBase64(aksnodeconfig *aksnodeconfigv1.Configuration, containerdVersion string) string {
	if aksnodeconfig == nil {
		return ""
	}

	containerdConfig, err := containerdConfigFromAKSNodeConfig(aksnodeconfig, true, containerdVersion)
	if err != nil {
		return fmt.Sprintf("error getting No GPU containerd config from node bootstrap variables: %v", err)
	}

	return base64.StdEncoding.EncodeToString([]byte(containerdConfig))
}

func containerdConfigFromAKSNodeConfig(aksnodeconfig *aksnodeconfigv1.Configuration, noGPU bool, containerdVersion string) (string, error) {
	if aksnodeconfig == nil {
		return "", fmt.Errorf("AKSNodeConfig is nil")
	}

	// Select the appropriate containerd config template based on version and GPU presence.
	// Containerd 2.x uses different CRI plugin paths (io.containerd.cri.v1.images/runtime)
	// compared to containerd 1.x (io.containerd.grpc.v1.cri).
	// Like NBC's IsContainerdV2Distro, keep Kata on the v1 template even with a 2.x binary.
	var _template *template.Template
	if !aksnodeconfig.GetIsKata() && isContainerdV2(containerdVersion) {
		_template = containerdV2ConfigTemplate
		if noGPU {
			_template = containerdV2ConfigNoGPUTemplate
		}
	} else {
		_template = containerdConfigTemplate
		if noGPU {
			_template = containerdConfigNoGPUTemplate
		}
	}

	var buffer bytes.Buffer
	if err := _template.Execute(&buffer, aksnodeconfig); err != nil {
		return "", fmt.Errorf("error executing containerd config template for AKSNodeConfig: %w", err)
	}

	return buffer.String(), nil
}

// detectContainerdVersion runs "containerd --version" and parses the version string.
// The expected output format is: "containerd <source> <version> <commit>"
// e.g. "containerd containerd.io 1.7.22 c814c75..." or "containerd github.com/containerd/containerd/v2 v2.0.0 ..."
// Returns the semver version without the leading "v" prefix, or empty string if detection fails.
func detectContainerdVersion(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, "containerd", "--version").Output()
	if err != nil {
		return "", fmt.Errorf("running containerd --version: %w", err)
	}
	return parseContainerdVersionOutput(string(out)), nil
}

// isContainerdV2 returns true if the containerd version string indicates a 2.x release.
// Containerd 2.x uses different CRI plugin paths (io.containerd.cri.v1.images and
// io.containerd.cri.v1.runtime) compared to 1.x (io.containerd.grpc.v1.cri).
func isContainerdV2(version string) bool {
	if version == "" {
		return false
	}
	return IsKubernetesVersionGe(version, "2.0.0")
}

func getIsMIGNode(gpuInstanceProfile string, migProfileLayout []string) bool {
	return gpuInstanceProfile != "" || len(migProfileLayout) > 0
}

func getCustomCACertsStatus(customCACerts []string) bool {
	return len(customCACerts) > 0
}

func getEnableSecureTLSBootstrapping(bootstrapConfig *aksnodeconfigv1.BootstrappingConfig) bool {
	// TODO: Change logic to default to true once Secure TLS Bootstrapping is complete
	return bootstrapConfig.GetBootstrappingAuthMethod() == aksnodeconfigv1.BootstrappingAuthMethod_BOOTSTRAPPING_AUTH_METHOD_SECURE_TLS_BOOTSTRAPPING
}

func getEnsureNoDupePromiscuousBridge(nc *aksnodeconfigv1.NetworkConfig) bool {
	return nc.GetNetworkPlugin() == aksnodeconfigv1.NetworkPlugin_NETWORK_PLUGIN_KUBENET && nc.GetNetworkPolicy() != aksnodeconfigv1.NetworkPolicy_NETWORK_POLICY_CALICO
}

func getHasSearchDomain(csd *aksnodeconfigv1.CustomSearchDomainConfig) bool {
	if csd.GetDomainName() != "" && csd.GetRealmUser() != "" && csd.GetRealmPassword() != "" {
		return true
	}
	return false
}

func getCSEHelpersFilepath() string {
	return cseHelpersScriptFilepath
}

func getCSEDistroHelpersFilepath() string {
	return cseHelpersScriptDistroFilepath
}

func getCSEInstallFilepath() string {
	return cseInstallScriptFilepath
}

func getCSEDistroInstallFilepath() string {
	return cseInstallScriptDistroFilepath
}

func getCSEConfigFilepath() string {
	return cseConfigScriptFilepath
}

func getCSEConfigGPUFilepath() string {
	return cseConfigGPUScriptFilepath
}

func getCSEConfigLocalDNSFilepath() string {
	return cseConfigLocalDNSScriptFilepath
}

func getCSEConfigKubeletFilepath() string {
	return cseConfigKubeletScriptFilepath
}

func getCSEConfigNetworkFilepath() string {
	return cseConfigNetworkScriptFilepath
}

func getCSEConfigChronyFilepath() string {
	return cseConfigChronyScriptFilepath
}

func getCustomSearchDomainFilepath() string {
	return customSearchDomainsCSEScriptFilepath
}

func getDHCPV6ServiceFilepath() string {
	return dhcpV6ServiceCSEScriptFilepath
}

func getDHCPV6ConfigFilepath() string {
	return dhcpV6ConfigCSEScriptFilepath
}

// getSysctlContent converts aksnodeconfigv1.SysctlConfig to a string with key=value pairs, with default values.
//
//gocyclo:ignore
func getSysctlContent(s *aksnodeconfigv1.SysctlConfig) string {
	// This is a partial workaround to this upstream Kubernetes issue:
	// https://github.com/kubernetes/kubernetes/issues/41916#issuecomment-312428731

	if s == nil {
		// If the sysctl config is nil, setting it to non-nil so that it can go through the defaulting logic below to get the default values.
		s = &aksnodeconfigv1.SysctlConfig{}
	}

	m := make(map[string]any)
	m["net.ipv4.tcp_retries2"] = defaultNetIpv4TcpRetries2
	if s.NetIpv4TcpRetries2 != nil {
		m["net.ipv4.tcp_retries2"] = s.GetNetIpv4TcpRetries2()
	}
	m["net.core.message_burst"] = defaultNetCoreMessageBurst
	m["net.core.message_cost"] = defaultNetCoreMessageCost

	// Access the variable directly, instead of using the getter, so that it knows whether it's nil or not.
	// This is based on protobuf3 explicit presence feature.
	// Other directly access variables in this function implies the same idea.
	if s.NetCoreSomaxconn == nil {
		m["net.core.somaxconn"] = defaultNetCoreSomaxconn
	} else {
		// either using getter for NetCoreSomaxconn or direct access is fine because we ensure it's not nil.
		m["net.core.somaxconn"] = s.GetNetCoreSomaxconn()
	}

	if s.NetIpv4TcpMaxSynBacklog == nil {
		m["net.ipv4.tcp_max_syn_backlog"] = defaultNetIpv4TcpMaxSynBacklog
	} else {
		m["net.ipv4.tcp_max_syn_backlog"] = s.GetNetIpv4TcpMaxSynBacklog()
	}

	if s.NetIpv4NeighDefaultGcThresh1 == nil {
		m["net.ipv4.neigh.default.gc_thresh1"] = defaultNetIpv4NeighDefaultGcThresh1
	} else {
		m["net.ipv4.neigh.default.gc_thresh1"] = s.GetNetIpv4NeighDefaultGcThresh1()
	}

	if s.NetIpv4NeighDefaultGcThresh2 == nil {
		m["net.ipv4.neigh.default.gc_thresh2"] = defaultNetIpv4NeighDefaultGcThresh2
	} else {
		m["net.ipv4.neigh.default.gc_thresh2"] = s.GetNetIpv4NeighDefaultGcThresh2()
	}

	if s.NetIpv4NeighDefaultGcThresh3 == nil {
		m["net.ipv4.neigh.default.gc_thresh3"] = defaultNetIpv4NeighDefaultGcThresh3
	} else {
		m["net.ipv4.neigh.default.gc_thresh3"] = s.GetNetIpv4NeighDefaultGcThresh3()
	}

	if s.NetCoreNetdevMaxBacklog != nil {
		m["net.core.netdev_max_backlog"] = s.GetNetCoreNetdevMaxBacklog()
	}

	if s.NetCoreRmemDefault != nil {
		m["net.core.rmem_default"] = s.GetNetCoreRmemDefault()
	}

	if s.NetCoreRmemMax != nil {
		m["net.core.rmem_max"] = s.GetNetCoreRmemMax()
	}

	if s.NetCoreWmemDefault != nil {
		m["net.core.wmem_default"] = s.GetNetCoreWmemDefault()
	}

	if s.NetCoreWmemMax != nil {
		m["net.core.wmem_max"] = s.GetNetCoreWmemMax()
	}

	if s.NetCoreOptmemMax != nil {
		m["net.core.optmem_max"] = s.GetNetCoreOptmemMax()
	}

	if s.NetIpv4TcpMaxTwBuckets != nil {
		m["net.ipv4.tcp_max_tw_buckets"] = s.GetNetIpv4TcpMaxTwBuckets()
	}

	if s.NetIpv4TcpFinTimeout != nil {
		m["net.ipv4.tcp_fin_timeout"] = s.GetNetIpv4TcpFinTimeout()
	}

	if s.NetIpv4TcpRmem != nil {
		m["net.ipv4.tcp_rmem"] = s.GetNetIpv4TcpRmem()
	}
	if s.NetIpv4TcpWmem != nil {
		m["net.ipv4.tcp_wmem"] = s.GetNetIpv4TcpWmem()
	}
	if s.NetCoreBpfJitLimit != nil {
		m["net.core.bpf_jit_limit"] = s.GetNetCoreBpfJitLimit()
	}

	if s.NetIpv4TcpKeepaliveTime != nil {
		m["net.ipv4.tcp_keepalive_time"] = s.GetNetIpv4TcpKeepaliveTime()
	}

	if s.NetIpv4TcpKeepaliveProbes != nil {
		m["net.ipv4.tcp_keepalive_probes"] = s.GetNetIpv4TcpKeepaliveProbes()
	}

	if s.NetIpv4TcpkeepaliveIntvl != nil {
		m["net.ipv4.tcp_keepalive_intvl"] = s.GetNetIpv4TcpkeepaliveIntvl()
	}

	if s.NetIpv4TcpTwReuse != nil {
		if s.GetNetIpv4TcpTwReuse() {
			m["net.ipv4.tcp_tw_reuse"] = 1
		} else {
			m["net.ipv4.tcp_tw_reuse"] = 0
		}
	}

	if s.NetIpv4IpLocalReservedPorts != nil {
		m["net.ipv4.ip_local_reserved_ports"] = s.GetNetIpv4IpLocalReservedPorts()
	}

	if s.GetNetIpv4IpLocalPortRange() != "" {
		m["net.ipv4.ip_local_port_range"] = s.GetNetIpv4IpLocalPortRange()
	}

	if s.GetNetIpv4IpLocalPortRange() != "" && getPortRangeEndValue(s.GetNetIpv4IpLocalPortRange()) > ipLocalReservedPorts {
		ports := s.GetNetIpv4IpLocalReservedPorts()
		if !reservedPortsContain(ports, ipLocalReservedPorts) {
			if ports != "" {
				ports += ","
			}
			ports += strconv.Itoa(ipLocalReservedPorts)
		}
		m["net.ipv4.ip_local_reserved_ports"] = ports
	}

	if s.NetNetfilterNfConntrackMax != nil {
		m["net.netfilter.nf_conntrack_max"] = s.GetNetNetfilterNfConntrackMax()
	}

	if s.NetNetfilterNfConntrackBuckets != nil {
		m["net.netfilter.nf_conntrack_buckets"] = s.GetNetNetfilterNfConntrackBuckets()
	}

	if s.FsInotifyMaxUserWatches != nil {
		m["fs.inotify.max_user_watches"] = s.GetFsInotifyMaxUserWatches()
	}

	if s.FsInotifyMaxUserInstances != nil {
		m["fs.inotify.max_user_instances"] = s.GetFsInotifyMaxUserInstances()
	}

	if s.FsFileMax != nil {
		m["fs.file-max"] = s.GetFsFileMax()
	}

	if s.FsAioMaxNr != nil {
		m["fs.aio-max-nr"] = s.GetFsAioMaxNr()
	}

	if s.FsNrOpen != nil {
		m["fs.nr_open"] = s.GetFsNrOpen()
	}

	if s.KernelThreadsMax != nil {
		m["kernel.threads-max"] = s.GetKernelThreadsMax()
	}

	if s.VmMaxMapCount != nil {
		m["vm.max_map_count"] = s.GetVmMaxMapCount()
	}

	if s.VmSwappiness != nil {
		m["vm.swappiness"] = s.GetVmSwappiness()
	}

	if s.VmVfsCachePressure != nil {
		m["vm.vfs_cache_pressure"] = s.GetVmVfsCachePressure()
	}

	return base64.StdEncoding.EncodeToString([]byte(createSortedKeyValuePairs(m, "\n") + "\n"))
}

func reservedPortsContain(ports string, port int) bool {
	if ports == "" {
		return false
	}
	for entry := range strings.SplitSeq(ports, ",") {
		startText, endText, isRange := strings.Cut(strings.TrimSpace(entry), "-")
		start, err := strconv.Atoi(startText)
		if err != nil {
			log.Printf("invalid reserved port %q: %v", entry, err)
			continue
		}
		end := start
		if isRange {
			end, err = strconv.Atoi(endText)
			if err != nil {
				log.Printf("invalid reserved port range %q: %v", entry, err)
				continue
			}
		}
		if start <= port && port <= end {
			return true
		}
	}
	return false
}

func getShouldConfigContainerdUlimits(u *aksnodeconfigv1.UlimitConfig) bool {
	return u != nil
}

// getUlimitContent converts aksnodeconfigv1.UlimitConfig to a string with key=value pairs.
func getUlimitContent(u *aksnodeconfigv1.UlimitConfig) string {
	if u == nil {
		return ""
	}

	// spaces are used here because they are converted to newlines in scripts
	header := "[Service] "
	m := make(map[string]string)
	if u.NoFile != nil {
		m["LimitNOFILE"] = u.GetNoFile()
	}

	if u.MaxLockedMemory != nil {
		m["LimitMEMLOCK"] = u.GetMaxLockedMemory()
	}

	if len(m) == 0 {
		return header
	}

	return header + createSortedKeyValuePairs(m, " ") + " "
}

// getPortRangeEndValue returns the end value of the port range where the input is in the format of "start end".
func getPortRangeEndValue(portRange string) int {
	if portRange == "" {
		return -1
	}

	arr := strings.Split(portRange, " ")

	// we are expecting only two values, start and end.
	if len(arr) != MinArgs {
		return -1
	}

	var start, end int
	var err error

	// the start value should be a valid port number.
	if start, err = strconv.Atoi(arr[0]); err != nil {
		log.Printf("error converting port range start value to int: %v", err)
		return -1
	}

	// the end value should be a valid port number.
	if end, err = strconv.Atoi(arr[1]); err != nil {
		log.Printf("error converting port range end value to int: %v", err)
		return -1
	}

	if start <= 0 || end <= 0 {
		log.Printf("port range values should be greater than 0: %d", start)
		return -1
	}

	if start >= end {
		log.Printf("port range end value should be greater than the start value: %d >= %d", start, end)
		return -1
	}

	return end
}

// createSortedKeyValuePairs creates a string with key=value pairs, sorted by key, with custom delimiter.
func createSortedKeyValuePairs[T any](m map[string]T, delimiter string) string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}

	// we are sorting the keys for deterministic output for readability and testing.
	sort.Strings(keys)
	pairs := make([]string, 0, len(keys))
	for _, key := range keys {
		pairs = append(pairs, fmt.Sprintf("%s=%v", key, m[key]))
	}
	return strings.Join(pairs, delimiter)
}

func getExcludeMasterFromStandardLB(lb *aksnodeconfigv1.LoadBalancerConfig) bool {
	if lb == nil || lb.ExcludeMasterFromStandardLoadBalancer == nil {
		return true
	}
	return lb.GetExcludeMasterFromStandardLoadBalancer()
}

func getMaxLBRuleCount(lb *aksnodeconfigv1.LoadBalancerConfig) int32 {
	if lb == nil || lb.MaxLoadBalancerRuleCount == nil {
		return int32(maxLBRuleCountDefault)
	}
	return lb.GetMaxLoadBalancerRuleCount()
}

// getGpuImageSha is nil-safe with respect to gpuConfig: it returns "" when no
// GPU configuration was loaded (e.g. on older VHDs without components.json).
func getGpuImageSha(vmSize string, gpuConfig *gpu.GPUConfiguration) string {
	return gpuConfig.GetAKSGPUImageSHA(vmSize)
}

func getGpuDriverType(vmSize string) string {
	return gpu.GetGPUDriverType(vmSize)
}

// getGpuDriverVersion is nil-safe with respect to gpuConfig: it returns "" when no
// GPU configuration was loaded (e.g. on older VHDs without components.json).
func getGpuDriverVersion(vmSize string, gpuConfig *gpu.GPUConfiguration) string {
	return gpuConfig.GetGPUDriverVersion(vmSize)
}

// IsSgxEnabledSKU determines if an VM SKU has SGX driver support.
func getIsSgxEnabledSKU(vmSize string) bool {
	switch vmSize {
	case helpers.VMSizeStandardDc2s, helpers.VMSizeStandardDc4s:
		return true
	}
	return false
}

func getShouldConfigureHTTPProxy(httpProxyConfig *aksnodeconfigv1.HttpProxyConfig) bool {
	return httpProxyConfig.GetHttpProxy() != "" || httpProxyConfig.GetHttpsProxy() != ""
}

func getShouldConfigureHTTPProxyCA(httpProxyConfig *aksnodeconfigv1.HttpProxyConfig) bool {
	return httpProxyConfig.GetProxyTrustedCa() != ""
}

func getIsAksCustomCloud(customCloudConfig *aksnodeconfigv1.CustomCloudConfig) bool {
	return strings.EqualFold(customCloudConfig.GetCustomCloudEnvName(), helpers.AksCustomCloudName)
}

func getMCRRepositoryBase(config *aksnodeconfigv1.Configuration) string {
	// Match RP's GetCloudName/GetMCRBaseUrl and the trailing slash in its cloud specs.
	location := getCloudLocation(config)
	switch {
	case strings.HasPrefix(location, "china"):
		return "mcr.azure.cn/"
	case strings.HasPrefix(location, "usnat"):
		return "mcr.microsoft.eaglex.ic.gov/"
	case strings.HasPrefix(location, "ussec"):
		return "mcr.microsoft.scloud/"
	case strings.HasPrefix(location, "bleu"):
		return "mcr.sovcloud-azure.fr/"
	case strings.HasPrefix(location, "deloscloud"):
		return "mcr.sovcloud-azure.de/"
	default:
		return "mcr.microsoft.com/"
	}
}

func getCloudLocation(v *aksnodeconfigv1.Configuration) string {
	return strings.ToLower(strings.Join(strings.Fields(v.GetClusterConfig().GetLocation()), ""))
}

/* GetCloudTargetEnv determines and returns whether the region is a sovereign cloud which
have their own data compliance regulations (China/Germany/USGov) or standard.  */
// Azure public cloud.
func getCloudTargetEnv(v *aksnodeconfigv1.Configuration) string {
	loc := getCloudLocation(v)
	switch {
	case strings.HasPrefix(loc, "china"):
		return helpers.AzureChinaCloud
	case loc == "germanynortheast" || loc == "germanycentral":
		return helpers.AzureGermanCloud
	case strings.HasPrefix(loc, "usgov") || strings.HasPrefix(loc, "usdod"):
		return helpers.AzureUSGovernmentCloud
	default:
		return helpers.DefaultCloudName
	}
}

func getTargetEnvironment(v *aksnodeconfigv1.Configuration) string {
	if getIsAksCustomCloud(v.GetCustomCloudConfig()) {
		return helpers.AksCustomCloudName
	}
	return getCloudTargetEnv(v)
}

func getTargetCloud(v *aksnodeconfigv1.Configuration) string {
	if getIsAksCustomCloud(v.GetCustomCloudConfig()) {
		return helpers.AzureStackCloud
	}
	return getTargetEnvironment(v)
}

// getArmResourceEndpoint returns the ARM resource endpoint to use as the IMDS
// "resource" parameter when acquiring an AAD token.
//   - For AKS custom clouds (Azure Stack): sourced from
//     CustomEnvJsonContent.resourceManagerEndpoint, which is populated by AKS RP.
//   - For public sovereign clouds (Fairfax / Mooncake): mapped by cloud name.
//     These endpoints are public knowledge so hardcoding is acceptable.
//   - Default (Azure public cloud and any unknown): https://management.azure.com/.
func getArmResourceEndpoint(v *aksnodeconfigv1.Configuration) string {
	if getIsAksCustomCloud(v.GetCustomCloudConfig()) {
		raw := v.GetCustomCloudConfig().GetCustomEnvJsonContent()
		if raw == "" {
			return ""
		}
		var env struct {
			ResourceManagerEndpoint string `json:"resourceManagerEndpoint"`
		}
		if err := json.Unmarshal([]byte(raw), &env); err != nil {
			return ""
		}
		return env.ResourceManagerEndpoint
	}
	switch getCloudTargetEnv(v) {
	case helpers.AzureUSGovernmentCloud:
		return "https://management.usgovcloudapi.net/"
	case helpers.AzureChinaCloud:
		return "https://management.chinacloudapi.cn/"
	}
	return "https://management.azure.com/"
}

func getAzureEnvironmentFilepath(v *aksnodeconfigv1.Configuration) string {
	if getIsAksCustomCloud(v.GetCustomCloudConfig()) {
		return fmt.Sprintf("/etc/kubernetes/%s.json", getTargetEnvironment(v))
	}
	return ""
}

func getLinuxAdminUsername(username string) string {
	if username == "" {
		return helpers.DefaultLinuxUser
	}
	return username
}

func getIsVHD(v *bool) bool {
	if v == nil {
		return true
	}
	return *v
}

func getDisableSSH(v *aksnodeconfigv1.Configuration) bool {
	if v.EnableSsh == nil {
		return false
	}
	return !v.GetEnableSsh()
}

func getKubeletFlags(kubeletConfig *aksnodeconfigv1.KubeletConfig) string {
	return createSortedKeyValuePairs(kubeletConfig.GetKubeletFlags(), " ")
}

func marshalToJSON(v any) ([]byte, error) {
	// Originally we can set the Multiline here and it will marshal to a JSON we can use.
	// However the protojson team intentionally randomly add extra whitespace after the key in the key-value.
	// E.g., Sometimes it is "key": "value" and sometimes it is "key":  "value".
	// They did it intentionally to make the output format not reliable,
	// because they think it is not a good idea to rely on the JSON output format.
	// ref: https://github.com/protocolbuffers/protobuf-go/commit/582ab3de426ef0758666e018b422dd20390f7f26
	marshaler := &protojson.MarshalOptions{
		Indent: "",
	}

	// Therefore, we have to implement our own re-formatting to make the output reliable as we expected.
	switch v := v.(type) {
	case *aksnodeconfigv1.KubeletConfigFileConfig:
		data, err := marshaler.Marshal(v)
		if err != nil {
			log.Printf("error marshalling: %v", err)
			return nil, err
		}

		var rawMessage json.RawMessage = data
		jsonByte, err := json.MarshalIndent(rawMessage, "", "    ")
		if err != nil {
			log.Printf("error marshalling kubelet config file content: %v", err)
			return nil, err
		}
		return jsonByte, nil
	default:
		return nil, fmt.Errorf("unsupported type: %T", v)
	}
}

// getKubeletConfigFileContent converts kubelet flags we set to a file, and return the json content.
func getKubeletConfigFileContent(kubeletConfig *aksnodeconfigv1.KubeletConfig) string {
	if kubeletConfig == nil {
		return ""
	}
	kubeletConfigFileConfig := kubeletConfig.GetKubeletConfigFileConfig()
	kubeletConfigFileConfigByte, err := marshalToJSON(kubeletConfigFileConfig)
	if err != nil {
		log.Printf("error marshalling kubelet config file content: %v", err)
		return ""
	}
	return string(kubeletConfigFileConfigByte)
}

func getKubeletConfigFileContentBase64(kubeletConfig *aksnodeconfigv1.KubeletConfig) string {
	return base64.StdEncoding.EncodeToString([]byte(getKubeletConfigFileContent(kubeletConfig)))
}

func getEnableSwapConfig(v *aksnodeconfigv1.CustomLinuxOsConfig) bool {
	return v.GetEnableSwapConfig() && v.GetSwapFileSize() > 0
}

func getShouldConfigTransparentHugePage(v *aksnodeconfigv1.CustomLinuxOsConfig) bool {
	return v.GetTransparentDefrag() != "" || v.GetTransparentHugepageSupport() != ""
}

func getProxyVariables(proxyConfig *aksnodeconfigv1.HttpProxyConfig) string {
	if proxyConfig == nil {
		return ""
	}
	if proxyConfig.GetHttpProxy() == "" && proxyConfig.GetHttpsProxy() == "" && proxyConfig.GetNoProxyEntries() == nil {
		return ""
	}

	// Older VHDs evaluate PROXY_VARS. Keep this payload free of customer-controlled values;
	// those values are passed through the dedicated *_PROXY_URLS environment variables.
	return `if [ -n "${HTTP_PROXY_URLS}" ]; then export HTTP_PROXY="${HTTP_PROXY_URLS}" http_proxy="${HTTP_PROXY_URLS}"; fi; ` +
		`if [ -n "${HTTPS_PROXY_URLS}" ]; then export HTTPS_PROXY="${HTTPS_PROXY_URLS}" https_proxy="${HTTPS_PROXY_URLS}"; fi; ` +
		`if [ -n "${NO_PROXY_URLS}" ]; then export NO_PROXY="${NO_PROXY_URLS}" no_proxy="${NO_PROXY_URLS}"; fi`
}

func getHasDataDir(kubeletConfig *aksnodeconfigv1.KubeletConfig) bool {
	return kubeletConfig.GetContainerDataDir() != ""
}

func getHasKubeletDiskType(kubeletConfig *aksnodeconfigv1.KubeletConfig) bool {
	return kubeletConfig.GetKubeletDiskType() == aksnodeconfigv1.KubeletDisk_KUBELET_DISK_TEMP_DISK
}

func getInitAKSCloudFilepath() string {
	return initAKSCloudFilepath
}

func getGPUNeedsFabricManager(vmSize string) bool {
	return gpu.GPUNeedsFabricManager(vmSize)
}

func getEnableNvidia(config *aksnodeconfigv1.Configuration) bool {
	return config.GetGpuConfig().GetEnableNvidia()
}

func removeNewlines(str string) string {
	sanitizedStr := strings.ReplaceAll(str, "\n", "")
	sanitizedStr = strings.ReplaceAll(sanitizedStr, "\r", "")
	return sanitizedStr
}

// parseContainerdVersionOutput extracts the semver version from containerd --version output.
// The output format is: "containerd <source> <version> <commit>"
// e.g. "containerd containerd.io 1.7.22 c814c75..." or "containerd github.com/containerd/containerd/v2 2.0.0 ..."
// The version (3rd field) could be in the format "1.6.24-11-ubuntu1~24.04.1" or "2.0.0-6.azl3" or just "2.0.0",
// we extract the major.minor.patch version only.
func parseContainerdVersionOutput(output string) string {
	fields := strings.Fields(strings.TrimSpace(output))
	if len(fields) < 3 {
		return ""
	}
	// Take the 3rd field and strip any leading "v" prefix.
	version := strings.TrimPrefix(fields[2], "v")
	// Strip everything after the first "-" (package revision or pre-release suffix).
	// e.g. "2.3.2-1" -> "2.3.2", "2.0.0-beta.1" -> "2.0.0"
	if idx := strings.Index(version, "-"); idx > 0 {
		version = version[:idx]
	}
	// Validate the result is a valid major.minor.patch version.
	parts := strings.Split(version, ".")
	if len(parts) != 3 {
		return ""
	}
	for _, p := range parts {
		if len(p) == 0 {
			return ""
		}
		for _, c := range p {
			if c < '0' || c > '9' {
				return ""
			}
		}
	}
	return version
}

// ---------------------- Start of localdns related helper code ----------------------//

// FuncMap used for generating localdns corefile.
// getLocalDnsNodeListenerIp, getLocalDnsClusterListenerIp, getAzureDnsIp and getCoreDnsServiceIp have their place holder in
// localdns.toml.gtpl template and will be replaced by the values returned from these functions.
func getFuncMapForLocalDnsCorefileTemplate() template.FuncMap {
	return template.FuncMap{
		"hasSuffix":                    strings.HasSuffix,
		"getLocalDnsNodeListenerIp":    getLocalDnsNodeListenerIp,
		"getLocalDnsClusterListenerIp": getLocalDnsClusterListenerIp,
		"getAzureDnsIp":                getAzureDnsIp,
		"getCoreDnsServiceIp":          getCoreDnsServiceIp,
	}
}

// getLocalDnsCorefileBase64WithHostsPlugin generates a LocalDns corefile from the AKS node config
// and returns it as a base64-encoded string. The includeHostsPlugin parameter controls whether
// the hosts plugin block (hosts /etc/localdns/hosts { reload 5s; fallthrough }) is included in root-domain
// server blocks.
//
// The caller (parser.go) assigns the result to the appropriate environment variable:
//   - LOCALDNS_COREFILE_BASE (includeHostsPlugin=false)
//   - LOCALDNS_COREFILE_WITH_HOSTS (includeHostsPlugin=true)
//   - LOCALDNS_GENERATED_COREFILE (kept for backward compat with old VHDs, same as BASE)
//
// Runtime selection between BASE and WITH_HOSTS happens in localdns.sh
// (via select_localdns_corefile(), invoked on localdns service start/restart) based on
// SHOULD_ENABLE_HOSTS_PLUGIN and the availability of the corresponding corefile environment variables.
func getLocalDnsCorefileBase64WithHostsPlugin(aksnodeconfig *aksnodeconfigv1.Configuration, includeHostsPlugin bool) string {
	if aksnodeconfig == nil {
		return ""
	}
	// If LocalDnsProfile is nil or EnableLocalDns is false, return empty string.
	// This means localdns is not enabled for the agent pool.
	// In this case we don't need to generate localdns corefile.
	if aksnodeconfig.GetLocalDnsProfile() == nil {
		return ""
	}
	if !aksnodeconfig.GetLocalDnsProfile().GetEnableLocalDns() {
		return ""
	}

	variant := "with hosts plugin"
	if !includeHostsPlugin {
		variant = "without hosts plugin"
	}

	localDnsConfig, err := GenerateLocalDnsCorefileFromAKSNodeConfig(aksnodeconfig, includeHostsPlugin)
	if err != nil {
		log.Printf("error getting localdns corefile (%s) from aks node config: %v", variant, err)
		return ""
	}
	return base64.StdEncoding.EncodeToString([]byte(localDnsConfig))
}

// localDnsCorefileTemplateData wraps the AKS node config with additional template control flags.
type localDnsCorefileTemplateData struct {
	Config             *aksnodeconfigv1.Configuration
	IncludeHostsPlugin bool
}

// Corefile is created using localdns.toml.gtpl template and aksnodeconfig values.
// includeHostsPlugin controls whether the hosts plugin block is included in the generated Corefile.
// Exported so the live-patching path can re-render the Corefile from a profile delivered by
// LPC/LPS and get output identical to what bootstrap bakes.
func GenerateLocalDnsCorefileFromAKSNodeConfig(aksnodeconfig *aksnodeconfigv1.Configuration, includeHostsPlugin bool) (string, error) {
	var corefileBuffer bytes.Buffer
	templateData := localDnsCorefileTemplateData{
		Config:             aksnodeconfig,
		IncludeHostsPlugin: includeHostsPlugin,
	}
	if err := localDnsCorefileTemplate.Execute(&corefileBuffer, templateData); err != nil {
		return "", fmt.Errorf("failed to execute localdns corefile template: %w", err)
	}
	return corefileBuffer.String(), nil
}

// getLocalDnsClusterListenerIp returns APIPA-IP address that will be used in localdns systemd unit.
func getLocalDnsClusterListenerIp() string {
	return localDnsClusterListenerIp
}

// getLocalDnsNodeListenerIp returns APIPA-IP address that will be used in localdns systemd unit.
func getLocalDnsNodeListenerIp() string {
	return localDnsNodeListenerIp
}

// getAzureDnsIp returns 168.63.129.16 address.
func getAzureDnsIp() string {
	return azureDnsIp
}

func getCoreDnsServiceIp(aksnodeconfig *aksnodeconfigv1.Configuration) string {
	if aksnodeconfig != nil && aksnodeconfig.GetClusterConfig() != nil && aksnodeconfig.GetClusterConfig().GetClusterNetworkConfig() != nil {
		if coreDnsServiceIP := aksnodeconfig.GetClusterConfig().GetClusterNetworkConfig().GetCoreDnsServiceIp(); coreDnsServiceIP != "" {
			return coreDnsServiceIP
		}
	}
	return defaultCoreDnsServiceIp
}

// shouldEnableLocalDns returns true if aksnodeconfig, LocalDnsProfile is not nil and
// EnableLocalDns for the Agentpool is true. EnableLocalDns boolean value is sent by AKS RP.
// This will tell if localdns should be enabled for the agent pool or not.
// If this function returns true only then we generate localdns corefile.
func shouldEnableLocalDns(aksnodeconfig *aksnodeconfigv1.Configuration) string {
	return fmt.Sprintf("%v", aksnodeconfig != nil && aksnodeconfig.GetLocalDnsProfile() != nil && aksnodeconfig.GetLocalDnsProfile().GetEnableLocalDns())
}

// shouldEnableHostsPlugin returns true if LocalDNS is enabled and the hosts plugin
// is explicitly enabled. When true, the localdns Corefile will include a hosts plugin
// block that serves cached DNS entries from /etc/localdns/hosts for critical AKS FQDNs.
func shouldEnableHostsPlugin(aksnodeconfig *aksnodeconfigv1.Configuration) string {
	return fmt.Sprintf("%v", shouldEnableLocalDns(aksnodeconfig) == "true" && aksnodeconfig.GetLocalDnsProfile().GetEnableHostsPlugin())
}

// shouldEnableLocalDnsLivePatching returns true if LocalDNS is enabled and the RP live patches this
// pool's LocalDNS config. Only then does the node take LocalDNS config from LPS or the
// live-patching-controller instead of the one provisioning wrote.
func shouldEnableLocalDnsLivePatching(aksnodeconfig *aksnodeconfigv1.Configuration) string {
	return fmt.Sprintf("%v", shouldEnableLocalDns(aksnodeconfig) == "true" && aksnodeconfig.GetLocalDnsProfile().GetEnableLivePatching())
}

// GetLocalDnsCpuLimitInPercentage returns CPU limit in percentage unit that will be used in localdns systemd unit.
func GetLocalDnsCpuLimitInPercentage(aksnodeconfig *aksnodeconfigv1.Configuration) string {
	if shouldEnableLocalDns(aksnodeconfig) == "true" && aksnodeconfig.GetLocalDnsProfile().GetCpuLimitInMilliCores() != 0 {
		// Convert milli-cores to percentage and return as formatted string.
		return fmt.Sprintf("%.1f%%", float64(aksnodeconfig.GetLocalDnsProfile().GetCpuLimitInMilliCores())/10.0)
	}
	return defaultLocalDnsCpuLimitInPercentage
}

// GetLocalDnsMemoryLimitInMb returns memory limit in MB that will be used in localdns systemd unit.
func GetLocalDnsMemoryLimitInMb(aksnodeconfig *aksnodeconfigv1.Configuration) string {
	if shouldEnableLocalDns(aksnodeconfig) == "true" && aksnodeconfig.GetLocalDnsProfile().GetMemoryLimitInMb() != 0 {
		// Return memory limit as a string with "M" suffix.
		return fmt.Sprintf("%dM", aksnodeconfig.GetLocalDnsProfile().GetMemoryLimitInMb())
	}
	return defaultLocalDnsMemoryLimitInMb
}

// getLocalDnsCriticalFqdns returns the comma-separated list of critical FQDNs
// from the LocalDnsProfile. These FQDNs are passed from the RP so the hosts
// setup script doesn't need cloud-specific logic.
func getLocalDnsCriticalFqdns(config *aksnodeconfigv1.Configuration) string {
	if config == nil {
		return ""
	}
	fqdns := config.GetLocalDnsProfile().GetCriticalFqdns()
	trimmed := make([]string, 0, len(fqdns))
	for _, fqdn := range fqdns {
		f := strings.TrimSpace(fqdn)
		if f != "" {
			trimmed = append(trimmed, f)
		}
	}
	return getStringifiedStringArray(trimmed, ",")
}

// getLocalDnsHostsPluginRefreshIntervalInSeconds returns the refresh interval in seconds
// for the LocalDNS hosts plugin timer. Empty string means use the default timer cadence.
func getLocalDnsHostsPluginRefreshIntervalInSeconds(config *aksnodeconfigv1.Configuration) string {
	refreshIntervalInSeconds := config.GetLocalDnsProfile().GetHostsPluginRefreshIntervalInSeconds()
	if refreshIntervalInSeconds <= 0 {
		return ""
	}
	return strconv.FormatInt(int64(refreshIntervalInSeconds), 10)
}

// ---------------------- End of localdns related helper code ----------------------//

// ---------------------- Start of cse timeout helper code ----------------------//

// getCSETimeout returns the CSE timeout value in seconds.
func getCSETimeout(aksnodeconfig *aksnodeconfigv1.Configuration) string {
	cseTimeout := 0
	if aksnodeconfig != nil {
		cseTimeout = int(aksnodeconfig.GetCseTimeout())
	}
	return GetCSETimeout(cseTimeout)
}

func getRepoDepotEndpoint(aksnodeconfig *aksnodeconfigv1.Configuration) string {
	if getIsAksCustomCloud(aksnodeconfig.GetCustomCloudConfig()) {
		return aksnodeconfig.GetCustomCloudConfig().GetRepoDepotEndpoint()
	}
	return ""
}

// EgressCheckSettings returns the typed cloud and proxy inputs derived from config
// for egress-check, matching the values emitted by getCSEEnv without touching
// unrelated or sensitive CSE environment variables.
type EgressCheckSettings struct {
	MCRRepositoryBase                       string
	OutboundCommand                         string
	BootstrapProfileContainerRegistryServer string
	PreProvisionOnly                        bool
	TargetEnvironment                       string
	IsCustomCloud                           bool
	Location                                string
	HTTPProxy                               string
	HTTPSProxy                              string
	NoProxy                                 string
}

func ExtractEgressCheckSettings(config *aksnodeconfigv1.Configuration) EgressCheckSettings {
	return EgressCheckSettings{
		MCRRepositoryBase:                       getMCRRepositoryBase(config),
		OutboundCommand:                         config.GetOutboundCommand(),
		BootstrapProfileContainerRegistryServer: config.GetBootstrapProfileContainerRegistryServer(),
		PreProvisionOnly:                        config.GetPreProvisionOnly(),
		TargetEnvironment:                       getTargetEnvironment(config),
		IsCustomCloud:                           getIsAksCustomCloud(config.GetCustomCloudConfig()),
		Location:                                config.GetClusterConfig().GetLocation(),
		HTTPProxy:                               config.GetHttpProxyConfig().GetHttpProxy(),
		HTTPSProxy:                              config.GetHttpProxyConfig().GetHttpsProxy(),
		NoProxy:                                 getStringifiedStringArray(config.GetHttpProxyConfig().GetNoProxyEntries(), ","),
	}
}

// CloudInitializationSettings returns the same values used by the CSE command.
func CloudInitializationSettings(config *aksnodeconfigv1.Configuration) (string, string) {
	return config.GetClusterConfig().GetLocation(), getRepoDepotEndpoint(config)
}

// ---------------------- End of cse timeout helper code ----------------------//

// IsKubernetesVersionGe returns true if actualVersion is greater than or equal to version.
func IsKubernetesVersionGe(actualVersion, version string) bool {
	v1, err := semver.NewVersion(actualVersion)
	if err != nil {
		return false
	}
	v2, err := semver.NewVersion(version)
	if err != nil {
		return false
	}
	return v1.GreaterThanEqual(v2)
}

// returns the CSE timeout value in seconds.
// if empty or invalid value is provided, it returns the default timeout value of 15minutes or 900 seconds.
// Maximum allowed timeout is 360 minutes or 6 hours or 21600 seconds.
func GetCSETimeout(cseTimeout int) string {
	if cseTimeout <= 0 || cseTimeout > maxCSETimeout {
		cseTimeout = defaultCSETimeout
	}
	return fmt.Sprintf("%d", cseTimeout)
}
