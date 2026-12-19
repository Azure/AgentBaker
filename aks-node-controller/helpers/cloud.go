package helpers

import (
	"cmp"
	"strings"
)

const defaultMCRBase = "mcr.microsoft.com/"

// CloudEndpoints pairs the canonical cloud name with its service URLs, without trailing slashes.
type CloudEndpoints struct {
	Name            string
	Login           string
	ResourceManager string
}

// LookupCloudEndpoints accepts both IMDS and provisioning names. The caller decides
// what to do when the cloud has no known public endpoints.
func LookupCloudEndpoints(name string) (CloudEndpoints, bool) {
	name = strings.TrimSpace(name)
	switch {
	case strings.EqualFold(name, DefaultCloudName), strings.EqualFold(name, "AzureCloud"):
		return CloudEndpoints{DefaultCloudName, "https://login.microsoftonline.com", "https://management.azure.com"}, true
	case strings.EqualFold(name, AzureUSGovernmentCloud), strings.EqualFold(name, "AzureUSGovernment"):
		return CloudEndpoints{AzureUSGovernmentCloud, "https://login.microsoftonline.us", "https://management.usgovcloudapi.net"}, true
	case strings.EqualFold(name, AzureChinaCloud):
		return CloudEndpoints{AzureChinaCloud, "https://login.chinacloudapi.cn", "https://management.chinacloudapi.cn"}, true
	default:
		return CloudEndpoints{}, false
	}
}

// sovereignLocation describes an air-gapped or sovereign cloud that is identified by a
// normalized location prefix. An empty mcrBase means the cloud has no dedicated registry.
type sovereignLocation struct{ prefix, azEnvironment, mcrBase string }

var sovereignLocations = []sovereignLocation{
	{"usnat", "USNatCloud", "mcr.microsoft.eaglex.ic.gov/"},
	{"ussec", "USSecCloud", "mcr.microsoft.scloud/"},
	{"bleu", "AzureBleuCloud", "mcr.sovcloud-azure.fr/"},
	{"deloscloud", "AzureGermanyCloud", "mcr.sovcloud-azure.de/"},
	{"singapore", "AzureSingaporeCloud", ""},
}

// LookupSovereignLocation returns the IMDS-style azEnvironment and MCR registry base,
// with a trailing slash, for a normalized location. It is the single owner of the
// location prefixes shared by CSE rendering and egress diagnostics.
func LookupSovereignLocation(location string) (azEnvironment, mcrBase string, ok bool) {
	for _, s := range sovereignLocations {
		if strings.HasPrefix(location, s.prefix) {
			return s.azEnvironment, cmp.Or(s.mcrBase, defaultMCRBase), true
		}
	}
	return "", "", false
}
