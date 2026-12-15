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

	imdsDialTimeout           = 1 * time.Second
	imdsTLSHandshakeTimeout   = 1 * time.Second
	imdsResponseHeaderTimeout = 1 * time.Second
	imdsFetchTimeout          = 2 * time.Second
)

// GetIMDSJSON performs a single unproxied IMDS GET bounded by imdsFetchTimeout, reads up to
// maxBodyBytes, and decodes the JSON response into out.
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
