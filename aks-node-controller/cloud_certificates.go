package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

func (c *cloudInitializer) refresh(ctx context.Context, platform cloudPlatform, location string) (bool, error) {
	location, err := normalizeCloudLocation(location)
	if err != nil {
		return false, err
	}
	c.clearCertificateCache()
	legacy := strings.HasPrefix(location, "ussec") || strings.HasPrefix(location, "usnat")
	slog.Info("selecting Azure cloud certificate endpoint", "legacy", legacy, "location", location)
	mode := "rcv1p"
	if legacy {
		mode = "legacy"
	}
	// Task names keep the init-aks-cloud.sh suffixes (AKS.CSE.rcv1p.*) so one Kusto filter
	// covers both paths and can tell an opt-out apart from an installation. Like the script,
	// steps get timing events and RCV1P failures get Error events, since a periodic refresh has
	// no shell retry.
	c.event("rcv1p.certEndpointMode", fmt.Sprintf("mode=%s, location=%s", mode, location))
	if !legacy {
		var optedIn bool
		optInErr := c.timedEvent("rcv1p.isOptedIn", func() (err error) {
			optedIn, err = c.isOptedInForRootCerts(ctx)
			return err
		})
		if optInErr != nil {
			c.errorEvent("rcv1p.optInCheckFailed", "wireserver unreachable after retries")
			return false, optInErr
		}
		if !optedIn {
			c.event("rcv1p.notOptedIn", "IsOptedInForRootCerts=false, skipping cert installation")
			return false, nil
		}
		c.event("rcv1p.optedIn", "IsOptedInForRootCerts=true")
	}
	var certificates map[string][]byte
	if legacy {
		err = c.timedEvent("rcv1p.retrieveLegacyCerts", func() (err error) {
			certificates, err = c.legacyCertificates(ctx)
			return err
		})
	} else {
		err = c.timedEvent("rcv1p.retrieveCerts", func() (err error) {
			certificates, err = c.operationCertificates(ctx)
			return err
		})
		if err != nil {
			c.errorEvent("rcv1p.retrieveCertsFailed", "failed to retrieve rcv1p certificates")
		}
	}
	if err != nil {
		return false, err
	}
	if !legacy {
		crtCount := 0
		for name := range certificates {
			if strings.HasSuffix(name, ".crt") {
				crtCount++
			}
		}
		c.event("rcv1p.certCount", fmt.Sprintf("downloaded %d certificates", crtCount))
	}
	if err := c.timedEvent("rcv1p.installCertsToTrustStore", func() error {
		return c.installCertificates(ctx, platform, certificates)
	}); err != nil {
		if !legacy {
			c.errorEvent("rcv1p.installCertsFailed", "failed to install rcv1p CA certificates")
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if legacy {
			slog.Warn("legacy Azure cloud CA certificate installation failed, continuing cloud initialization", "error", err)
			return true, nil
		}
		return false, fmt.Errorf("install Azure cloud CA certificates: %w", err)
	}
	slog.Info("installed Azure cloud CA certificates")
	return true, nil
}

// isOptedInForRootCerts accepts only a JSON boolean true; other decodable responses skip installation.
func (c *cloudInitializer) isOptedInForRootCerts(ctx context.Context) (bool, error) {
	body, err := c.requestCertificates(ctx, "/acms/isOptedInForRootCerts")
	if err != nil {
		return false, fmt.Errorf("check Azure cloud root certificate opt-in: %w", err)
	}
	if len(bytes.TrimRight(body, "\n")) == 0 {
		return false, errors.New("cloud root certificate opt-in response is empty")
	}
	var response map[string]json.RawMessage
	if err := json.Unmarshal(body, &response); err != nil {
		slog.Warn("could not decode Azure cloud root certificate opt-in, skipping certificate installation", "error", err)
		return false, nil
	}
	if !bytes.Equal(bytes.TrimSpace(response["IsOptedInForRootCerts"]), []byte("true")) {
		slog.Info("Azure cloud root certificates are not opted in, skipping certificate installation")
		return false, nil
	}
	return true, nil
}
