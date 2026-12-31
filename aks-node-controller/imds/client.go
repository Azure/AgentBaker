// Package imds reads Azure Instance Metadata Service documents without a proxy.
package imds

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/Azure/agentbaker/aks-node-controller/common"
)

const (
	baseURL      = "http://169.254.169.254/metadata"
	apiVersion   = "2025-04-07"
	fetchTimeout = 2 * time.Second
	maxBodyBytes = 1 << 20
)

// Client performs one bounded request per call. Callers decide whether to retry.
type Client struct {
	BaseURL string // Defaults to the link-local IMDS endpoint.
}

type Compute struct {
	ResourceID    string `json:"resourceId"`
	AzEnvironment string `json:"azEnvironment"`
}

func (c Client) GetCompute(ctx context.Context) (Compute, error) {
	var compute Compute
	err := c.getJSON(ctx, "/instance/compute?api-version="+apiVersion+"&format=json", &compute)
	return compute, err
}

func (c Client) GetAttestedSignature(ctx context.Context) (string, error) {
	var doc struct {
		Signature string `json:"signature"`
	}
	if err := c.getJSON(ctx, "/attested/document?api-version="+apiVersion, &doc); err != nil {
		return "", err
	}
	if doc.Signature == "" {
		return "", fmt.Errorf("imds attested document had empty signature")
	}
	return doc.Signature, nil
}

func (c Client) getJSON(ctx context.Context, path string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cmp.Or(c.BaseURL, baseURL)+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Metadata", "true")

	transport := common.NewBaseTransport(common.HTTPTransportOptions{
		DialTimeout:           time.Second,
		TLSHandshakeTimeout:   time.Second,
		ResponseHeaderTimeout: time.Second,
	})
	defer transport.CloseIdleConnections()
	client := http.Client{Transport: transport, Timeout: fetchTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("imds returned status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}
