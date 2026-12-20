package helpers

import "strings"

const PublicResourceManager = "https://management.azure.com"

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
		return CloudEndpoints{DefaultCloudName, "https://login.microsoftonline.com", PublicResourceManager}, true
	case strings.EqualFold(name, AzureUSGovernmentCloud), strings.EqualFold(name, "AzureUSGovernment"):
		return CloudEndpoints{AzureUSGovernmentCloud, "https://login.microsoftonline.us", "https://management.usgovcloudapi.net"}, true
	case strings.EqualFold(name, AzureChinaCloud):
		return CloudEndpoints{AzureChinaCloud, "https://login.chinacloudapi.cn", "https://management.chinacloudapi.cn"}, true
	case strings.EqualFold(name, AzureGermanCloud):
		return CloudEndpoints{AzureGermanCloud, "https://login.microsoftonline.de", "https://management.microsoftazure.de"}, true
	default:
		return CloudEndpoints{}, false
	}
}
