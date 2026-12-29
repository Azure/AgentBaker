package scenario

import (
	"testing"

	"github.com/Azure/agentbaker/e2e/config"
	"github.com/stretchr/testify/require"
)

// The counter checks must skip only on a lane that selected a default-branch image, and
// always run on the VHD-build lane or a metadata rerun, which test the branch's own VHDs.
func TestRestartCounterSkipVarFollowsLaneImage(t *testing.T) {
	savedConfig := *config.Config
	t.Cleanup(func() { *config.Config = savedConfig })
	defaults := config.DefaultConfiguration()

	config.Config.SIGVersionTagName = defaults.SIGVersionTagName
	config.Config.SIGVersionTagValue = defaults.SIGVersionTagValue
	config.Config.VHDMetadataFile = ""
	require.Equal(t, "SKIP_RESTART_COUNTER=true\n", restartCounterSkipVar())

	// A metadata file selects the VHD build's own images, even with the default tags.
	config.Config.VHDMetadataFile = "e2e-vhd-metadata.json"
	require.Equal(t, "SKIP_RESTART_COUNTER=false\n", restartCounterSkipVar())
	config.Config.VHDMetadataFile = ""

	config.Config.SIGVersionTagName = "buildId"
	config.Config.SIGVersionTagValue = "123"
	require.Equal(t, "SKIP_RESTART_COUNTER=false\n", restartCounterSkipVar())
	require.Contains(t, localdnsLifecycleScript(), "SKIP_RESTART_COUNTER=false\n")
	require.Contains(t, localdnsTerminalFailedScript(), "SKIP_RESTART_COUNTER=false\n")
}
