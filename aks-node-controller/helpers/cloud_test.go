package helpers

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLookupSovereignLocation(t *testing.T) {
	for _, tc := range []struct{ location, azEnvironment, mcrBase string }{
		{"usnatwest", "USNatCloud", "mcr.microsoft.eaglex.ic.gov/"},
		{"ussecwest", "USSecCloud", "mcr.microsoft.scloud/"},
		{"bleufrancecentral", "AzureBleuCloud", "mcr.sovcloud-azure.fr/"},
		{"deloscloudcentral", "AzureGermanyCloud", "mcr.sovcloud-azure.de/"},
		{"singaporecentral", "AzureSingaporeCloud", "mcr.microsoft.com/"},
	} {
		azEnvironment, mcrBase, ok := LookupSovereignLocation(tc.location)
		assert.True(t, ok, tc.location)
		assert.Equal(t, tc.azEnvironment, azEnvironment, tc.location)
		assert.Equal(t, tc.mcrBase, mcrBase, tc.location)
	}
	for _, location := range []string{"", "westus2", "chinaeast2", "usgovvirginia", "delosfoo"} {
		_, _, ok := LookupSovereignLocation(location)
		assert.False(t, ok, location)
	}
}

func TestLookupCloudEndpointsOmitsRetiredGermany(t *testing.T) {
	_, ok := LookupCloudEndpoints(AzureGermanCloud)
	assert.False(t, ok)
}
