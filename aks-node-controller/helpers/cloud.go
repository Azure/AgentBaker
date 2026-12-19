package helpers

import "strings"

// DefaultMCRBase is the public MCR registry base, including its trailing slash.
const DefaultMCRBase = "mcr.microsoft.com/"

// sovereignLocation describes an air-gapped or sovereign cloud that is identified by a
// normalized location prefix.
type sovereignLocation struct{ prefix, azEnvironment, mcrBase string }

var sovereignLocations = []sovereignLocation{
	{"usnat", "USNatCloud", "mcr.microsoft.eaglex.ic.gov/"},
	{"ussec", "USSecCloud", "mcr.microsoft.scloud/"},
	{"bleu", "AzureBleuCloud", "mcr.sovcloud-azure.fr/"},
	{"deloscloud", "AzureGermanyCloud", "mcr.sovcloud-azure.de/"},
	{"singapore", "AzureSingaporeCloud", DefaultMCRBase},
}

// LookupSovereignLocation returns the IMDS-style azEnvironment and MCR registry base,
// with a trailing slash, for a normalized location. It is the single owner of the
// location prefixes shared by CSE rendering and egress diagnostics.
func LookupSovereignLocation(location string) (azEnvironment, mcrBase string, ok bool) {
	for _, s := range sovereignLocations {
		if strings.HasPrefix(location, s.prefix) {
			return s.azEnvironment, s.mcrBase, true
		}
	}
	return "", "", false
}
