package scenario

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLocalDNSFreshNodeJournal(t *testing.T) {
	const ready = "localdns.sh[3937]: Startup complete - serving node and pod DNS traffic.\n"
	const falseReady = "localdns.sh[3936]: DNS configuration refreshed successfully. Current DNS: 168.63.129.16\n"
	const noDNS = "localdns.sh[3936]: No Upstream VNET DNS servers found in /run/systemd/resolve/resolv.conf.\n"
	const exit216 = "systemd[1]: localdns.service: Main process exited, code=exited, status=216/GROUP\n"
	require.ErrorContains(t, checkLocalDNSFreshNodeJournal(falseReady+noDNS+exit216+ready), "empty upstream DNS race")
	require.NoError(t, checkLocalDNSFreshNodeJournal(falseReady+ready))
	require.NoError(t, checkLocalDNSFreshNodeJournal(ready+noDNS+exit216))
	require.ErrorContains(t, checkLocalDNSFreshNodeJournal(falseReady), "no successful LocalDNS startup")
}
