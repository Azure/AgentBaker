package common

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	// IMDSInstanceComputeURL returns the IMDS compute metadata document.
	IMDSInstanceComputeURL = "http://169.254.169.254/metadata/instance/compute?api-version=2025-04-07&format=json"

	// IMDS timeouts. IMDS is a link-local endpoint (169.254.169.254) that is normally
	// near-instant, so these are tight fail-fast budgets. imdsFetchTimeout bounds a single
	// attempt.
	imdsDialTimeout = 1 * time.Second
	// imdsTLSHandshakeTimeout is inert for plain-HTTP IMDS requests and remains nonzero only
	// so the shared transport builder stays uniform and defensive for HTTPS test endpoints.
	imdsTLSHandshakeTimeout   = 1 * time.Second
	imdsResponseHeaderTimeout = 1 * time.Second
	imdsFetchTimeout          = 2 * time.Second
)

// GetIMDSJSON performs a single unproxied IMDS GET bounded by imdsFetchTimeout, reads up to
// maxBodyBytes from the response body, and decodes the JSON response into out.
func GetIMDSJSON(ctx context.Context, url string, maxBodyBytes int64, out any) error {
	reqCtx, cancel := context.WithTimeout(ctx, imdsFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Metadata", "true")

	transport := NewBaseTransport(HTTPTransportOptions{
		DialTimeout:           imdsDialTimeout,
		TLSHandshakeTimeout:   imdsTLSHandshakeTimeout,
		ResponseHeaderTimeout: imdsResponseHeaderTimeout,
	})
	defer transport.CloseIdleConnections()

	resp, err := transport.RoundTrip(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("imds returned status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}
