package scenario

import (
	"context"
	"fmt"
	"strings"

	"github.com/Azure/agentbaker/e2e/logging"
)

const localdnsFreshStartScriptDigest = "06d20cc1784b190fc8bc94eb1808537c74ea844c2107f1bdce388a0dd85d4356"

func validateLocalDNSFreshNodeStart(ctx context.Context, s *Scenario) error {
	const scriptPath = "/opt/azure/containers/localdns/localdns.sh"
	_, err := runLocalDNSNodeCommand(ctx, s, fmt.Sprintf(
		"printf '%%s  %%s\\n' %s %s | sha256sum --check", localdnsFreshStartScriptDigest, scriptPath))
	if err != nil {
		return fmt.Errorf("fresh-node test requires the LocalDNS script from #10301: %w", err)
	}
	const journalCommand = "sudo journalctl -b -u localdns.service --no-pager -o short-monotonic"
	journal, err := runLocalDNSNodeCommand(ctx, s, journalCommand)
	if err != nil {
		return err
	}
	if err := checkLocalDNSFreshNodeJournal(journal); err != nil {
		return err
	}
	logging.Log(ctx, "LocalDNS reached first startup on this boot without the empty upstream DNS error")
	return nil
}

func checkLocalDNSFreshNodeJournal(journal string) error {
	// Common validators can restart the unit. Restrict the assertion to journal
	// entries before startup first succeeded on this boot.
	startup, _, ready := strings.Cut(journal, "Startup complete - serving node and pod DNS traffic.")
	if strings.Contains(startup, "No Upstream VNET DNS servers found in /run/systemd/resolve/resolv.conf.") {
		return fmt.Errorf("LocalDNS hit the empty upstream DNS race before its first successful startup:\n%s", startup)
	}
	if !ready {
		return fmt.Errorf("the current boot journal has no successful LocalDNS startup:\n%s", journal)
	}
	return nil
}
