package main

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCloudCertificateRefreshModes(t *testing.T) {
	cert := cloudTestCertificate(t)
	for _, platform := range []struct{ name, release, directory, filename, command string }{
		{"Ubuntu", cloudTestUbuntu, "/usr/local/share/ca-certificates", "root.crt", "update-ca-certificates"},
		{"AzureLinux", "ID=azurelinux\n", "/etc/pki/ca-trust/source/anchors", "root.crt", "update-ca-trust"},
		{"Flatcar", "ID=flatcar\n", "/etc/ssl/certs", "root.pem", "update-ca-certificates"},
		{"ACL", "ID=azurecontainerlinux\n", "/etc/pki/ca-trust/source/anchors", "root.crt", "update-ca-trust"},
	} {
		// Events match init-aks-cloud.sh: logs_to_events times each step, and emit_event marks outcomes.
		for _, mode := range []struct {
			name, location, optIn string
			tasks                 []string
		}{
			{"opt-out", "westus2", `{"IsOptedInForRootCerts":false}`, []string{
				"rcv1p.certEndpointMode", "rcv1p.isOptedIn", "rcv1p.notOptedIn", "CloudCertificateRefresh",
			}},
			{"rcv1p", "westus2", `{"IsOptedInForRootCerts":true}`, []string{
				"rcv1p.certEndpointMode", "rcv1p.isOptedIn", "rcv1p.optedIn", "rcv1p.retrieveCerts", "rcv1p.certCount",
				"rcv1p.installCertsToTrustStore", "CloudCertificateRefresh",
			}},
			{"legacy", " US NAT East ", "not used", []string{
				"rcv1p.certEndpointMode", "rcv1p.retrieveLegacyCerts", "rcv1p.installCertsToTrustStore", "CloudCertificateRefresh",
			}},
		} {
			t.Run(platform.name+"/"+mode.name, func(t *testing.T) {
				c := newTestCloudInitializer(t, platform.release)
				serveCloudTestResponses(t, c, cert, mode.optIn)
				var commands []string
				c.run = func(cmd *exec.Cmd) error {
					commands = append(commands, cmd.Args[0])
					return nil
				}
				require.NoError(t, c.refreshCertificates(t.Context(), mode.location))
				require.Equal(t, mode.tasks, cloudEventTasks(c))
				if mode.name == "opt-out" {
					require.Empty(t, commands)
					return
				}
				require.Equal(t, []string{platform.command}, commands)
				installed, err := os.ReadFile(c.path(filepath.Join(platform.directory, platform.filename)))
				require.NoError(t, err)
				expected := cert
				if mode.name == "legacy" {
					expected = []byte(strings.TrimSuffix(string(cert), "\n") + "\r\n")
				}
				require.Equal(t, expected, installed)
			})
		}
	}
}

func TestCloudCertificateRefreshNormalizesLocation(t *testing.T) {
	cert := cloudTestCertificate(t)
	for _, tc := range []struct {
		name, location string
		legacy         bool
	}{
		{"ussec lowercase", "ussecgov", true},
		{"ussec mixed case", "usSecGov", true},
		{"ussec whitespace", " \tUS SEC GOV\r\n", true},
		{"usnat lowercase", "usnateast", true},
		{"usnat mixed case", "usNatEast", true},
		{"usnat whitespace", " US NAT East ", true},
		{"rcv1p lowercase", "westus2", false},
		{"rcv1p mixed case and whitespace", " \tWest US2\n", false},
		{"rcv1p empty", "", false},
		{"rcv1p whitespace only", " \t\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCloudInitializer(t, cloudTestUbuntu)
			requests := serveCloudTestResponses(t, c, cert, `{"IsOptedInForRootCerts":true}`)
			var commands []string
			c.run = func(cmd *exec.Cmd) error {
				commands = append(commands, cmd.Args[0])
				return nil
			}
			platform, err := c.platform()
			require.NoError(t, err)
			refreshed, err := c.refresh(t.Context(), platform, tc.location)
			require.NoError(t, err)
			require.True(t, refreshed)
			require.Equal(t, []string{"update-ca-certificates"}, commands)
			wantRequests := 5
			wantFirst := "/acms/isOptedInForRootCerts?"
			if tc.legacy {
				wantRequests = 1
				wantFirst = "/machine?comp=acmspackage&type=cacertificates&ext=json"
			}
			require.Len(t, requests, wantRequests)
			require.Equal(t, wantFirst, <-requests)
		})
	}
}

func TestCloudCertificateRefreshRejectsInvalidLocationBeforeSideEffects(t *testing.T) {
	for _, location := range []string{`westus";echo bad`, "westus%bad", "ussec/gov"} {
		t.Run(location, func(t *testing.T) {
			c := newTestCloudInitializer(t, cloudTestUbuntu)
			requests := serveCloudTestResponses(t, c, nil, `{"IsOptedInForRootCerts":false}`)
			c.run = func(*exec.Cmd) error {
				t.Fatal("invalid locations must not update the trust store")
				return nil
			}
			require.NoError(t, c.writeFile("/root/AzureCACertificates/stale.crt", []byte("keep")))
			platform, err := c.platform()
			require.NoError(t, err)
			refreshed, err := c.refresh(t.Context(), platform, location)
			require.ErrorContains(t, err, "cloud location contains unsupported characters")
			require.False(t, refreshed)
			require.Empty(t, requests)
			cached, err := os.ReadFile(c.path("/root/AzureCACertificates/stale.crt"))
			require.NoError(t, err)
			require.Equal(t, "keep", string(cached))
		})
	}
}

func TestCloudRootCertificateOptIn(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		wantOptedIn    bool
		wantError      string
	}{
		{"opted in", `{"IsOptedInForRootCerts":true}`, true, ""},
		{"opted out", `{"IsOptedInForRootCerts":false}`, false, ""},
		{"malformed JSON", "not json", false, ""},
		{"missing field", `{}`, false, ""},
		{"wrong field case", `{"isOptedInForRootCerts":true}`, false, ""},
		{"string true", `{"IsOptedInForRootCerts":"true"}`, false, ""},
		{"whitespace only", " ", false, ""},
		{"empty response", "", false, "response is empty"},
		{"newlines only", "\n\n", false, "response is empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCloudInitializer(t, cloudTestUbuntu)
			requests := serveCloudTestResponses(t, c, nil, tc.response)
			c.run = func(*exec.Cmd) error {
				t.Fatal("opt-in checks must not update the trust store")
				return nil
			}
			require.NoError(t, c.writeFile("/root/AzureCACertificates/stale.crt", []byte("keep")))
			optedIn, err := c.isOptedInForRootCerts(t.Context())
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.wantOptedIn, optedIn)
			require.Len(t, requests, 1)
			require.Equal(t, "/acms/isOptedInForRootCerts?", <-requests)
			cached, err := os.ReadFile(c.path("/root/AzureCACertificates/stale.crt"))
			require.NoError(t, err)
			require.Equal(t, "keep", string(cached))
		})
	}
}

func TestCloudRootCertificateOptInRequestErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		canceled bool
	}{
		{"HTTP failure", false},
		{"cancellation", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCloudInitializer(t, cloudTestUbuntu)
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
			}))
			t.Cleanup(server.Close)
			c.wireEndpoint = server.URL
			c.wireClient = server.Client()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.canceled {
				cancel()
			}
			optedIn, err := c.isOptedInForRootCerts(ctx)
			require.False(t, optedIn)
			require.ErrorContains(t, err, "check Azure cloud root certificate opt-in")
			if tc.canceled {
				require.ErrorIs(t, err, context.Canceled)
				require.Zero(t, requests.Load())
			} else {
				require.Positive(t, requests.Load())
			}
		})
	}
}

func TestCloudCertificateRefreshNonTrueOptInResponsesSkip(t *testing.T) {
	for _, response := range []string{
		"not json", " ", `{}`, `null`, `[]`, `{"IsOptedInForRootCerts":false}`,
		`{"IsOptedInForRootCerts":null}`, `{"IsOptedInForRootCerts":"false"}`,
		`{"IsOptedInForRootCerts":"true"}`, `{"IsOptedInForRootCerts":1}`,
		`{"isOptedInForRootCerts":true}`,
	} {
		t.Run(response, func(t *testing.T) {
			c := newTestCloudInitializer(t, cloudTestUbuntu)
			requests := serveCloudTestResponses(t, c, nil, response)
			c.run = func(*exec.Cmd) error {
				t.Fatal("non-true opt-in must not update the trust store")
				return nil
			}
			require.NoError(t, c.refreshCertificates(t.Context(), "westus2"))
			require.Len(t, requests, 1)
		})
	}
}

func TestCloudLegacyCertificateRefreshTrustFailureIsBestEffort(t *testing.T) {
	c := newTestCloudInitializer(t, "ID=azurelinux\n")
	serveCloudTestResponses(t, c, cloudTestCertificate(t), "not used")
	c.run = func(cmd *exec.Cmd) error {
		require.Equal(t, "update-ca-trust", cmd.Args[0])
		return errors.New("trust store update failed")
	}
	require.NoError(t, c.refreshCertificates(t.Context(), "usnateast"))
}

func TestCloudCertificateOptInEmptyResponsesFail(t *testing.T) {
	for _, response := range []string{"", "\n", "\n\n"} {
		t.Run(fmt.Sprintf("%q", response), func(t *testing.T) {
			c := newTestCloudInitializer(t, cloudTestUbuntu)
			serveCloudTestResponses(t, c, nil, response)
			require.ErrorContains(t, c.refreshCertificates(t.Context(), "westus2"), "response is empty")
		})
	}
}

func TestCloudCertificateRefreshClearsCachedFiles(t *testing.T) {
	c := newTestCloudInitializer(t, cloudTestUbuntu)
	serveCloudTestResponses(t, c, nil, `{"IsOptedInForRootCerts":false}`)
	for _, name := range []string{"stale.crt", ".stale.crt", "certificate-without-extension"} {
		require.NoError(t, c.writeFile("/root/AzureCACertificates/"+name, []byte("stale")))
	}
	require.NoError(t, c.writeFile("/usr/local/share/ca-certificates/existing.crt", []byte("keep")))
	require.NoError(t, c.refreshCertificates(t.Context(), "westus2"))
	entries, err := os.ReadDir(c.path("/root/AzureCACertificates"))
	require.NoError(t, err)
	require.Empty(t, entries)
	data, err := os.ReadFile(c.path("/usr/local/share/ca-certificates/existing.crt"))
	require.NoError(t, err)
	require.Equal(t, "keep", string(data))
}

func TestCloudCertificatePayloadsArePassedToTrustStoreTools(t *testing.T) {
	for _, tc := range []struct{ name, location, want string }{
		{"legacy", "usnateast", "not a PEM certificate\r\n"},
		{"rcv1p", "westus2", "not a PEM certificate\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AKS_CLOUD_LOG_CERTIFICATES", "true")
			logs := installLogCapturer(t)
			c := newTestCloudInitializer(t, cloudTestUbuntu)
			serveCloudTestResponses(t, c, []byte("not a PEM certificate\n"), `{"IsOptedInForRootCerts":true}`)
			var commands []string
			c.run = func(cmd *exec.Cmd) error {
				commands = append(commands, cmd.Args[0])
				return nil
			}
			require.NoError(t, c.refreshCertificates(t.Context(), tc.location))
			got, err := os.ReadFile(c.path("/usr/local/share/ca-certificates/root.crt"))
			require.NoError(t, err)
			require.Equal(t, tc.want, string(got))
			require.Equal(t, []string{"update-ca-certificates"}, commands)
			for _, record := range logs.getRecords() {
				for _, value := range record.Attrs {
					require.NotContains(t, value, "not a PEM certificate")
				}
			}
		})
	}
}

func TestCloudCertificateRefreshKeepsAnchorWhenResponseIsCutShort(t *testing.T) {
	complete := cloudTestCertificate(t)
	for _, tc := range []struct {
		name    string
		payload []byte
	}{
		{"first block", complete[:len(complete)/2]},
		{"second block", append(append([]byte{}, complete...), complete[:len(complete)/2]...)},
		{"first header", complete[:len("-----BEG")]},
		{"second header", append(append([]byte{}, complete...), complete[:len("-----BEG")]...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCloudInitializer(t, cloudTestUbuntu)
			anchor := c.path("/usr/local/share/ca-certificates/root.crt")
			require.NoError(t, os.MkdirAll(filepath.Dir(anchor), 0o755))
			require.NoError(t, os.WriteFile(anchor, complete, 0o644))
			serveCloudTestResponses(t, c, tc.payload, `{"IsOptedInForRootCerts":true}`)
			c.run = func(*exec.Cmd) error { return nil }

			require.ErrorContains(t, c.refreshCertificates(t.Context(), "westus2"), "no *.crt files")
			got, err := os.ReadFile(anchor)
			require.NoError(t, err)
			require.Equal(t, complete, got, "a response cut short must not replace a working trust anchor")
		})
	}
}

func TestCloudCertificateRefreshInstallsCompleteCRLFCertificate(t *testing.T) {
	crlf := []byte(strings.ReplaceAll(string(cloudTestCertificate(t)), "\n", "\r\n"))
	c := newTestCloudInitializer(t, cloudTestUbuntu)
	serveCloudTestResponses(t, c, crlf, `{"IsOptedInForRootCerts":true}`)
	c.run = func(*exec.Cmd) error { return nil }

	require.NoError(t, c.refreshCertificates(t.Context(), "westus2"))
	got, err := os.ReadFile(c.path("/usr/local/share/ca-certificates/root.crt"))
	require.NoError(t, err)
	require.Equal(t, crlf, got)
}

func TestCloudCertificateOperationDownloadFailures(t *testing.T) {
	for _, tc := range []struct {
		name          string
		roots         []string
		intermediates []string
		wantInstalled []string
		wantError     bool
	}{
		{"partial group", []string{"missing.crt", "root.crt"}, []string{"intermediate.crt"}, []string{"root.crt", "intermediate.crt"}, false},
		{"empty root group after failures", []string{"missing.crt"}, []string{"intermediate.crt"}, []string{"intermediate.crt"}, false},
		{"empty certificate response", []string{"empty.crt"}, []string{"intermediate.crt"}, []string{"intermediate.crt"}, false},
		{"non-crt root", []string{"root.cer"}, []string{"intermediate.crt"}, []string{"intermediate.crt"}, false},
		{"all downloads fail", []string{"missing.crt"}, []string{"missing.crt"}, nil, true},
		{"no crt files", []string{"root.cer"}, []string{"intermediate.cer"}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCloudInitializer(t, "ID=azurelinux\n")
			serveCloudOperationTestResponses(t, c, tc.roots, tc.intermediates)
			var commands []string
			c.run = func(cmd *exec.Cmd) error {
				commands = append(commands, cmd.Args[0])
				return nil
			}
			err := c.refreshCertificates(t.Context(), "westus2")
			if tc.wantError {
				require.ErrorContains(t, err, "no *.crt files")
				require.Empty(t, commands)
				return
			}
			require.NoError(t, err)
			require.Equal(t, []string{"update-ca-trust"}, commands)
			for _, name := range tc.wantInstalled {
				data, readErr := os.ReadFile(c.path("/etc/pki/ca-trust/source/anchors/" + name))
				require.NoError(t, readErr)
				require.Equal(t, "certificate payload\n", string(data))
			}
			for _, name := range []string{"missing.crt", "empty.crt", "root.cer"} {
				_, err = os.Stat(c.path("/etc/pki/ca-trust/source/anchors/" + name))
				require.ErrorIs(t, err, os.ErrNotExist)
			}
		})
	}
}

func TestCloudLegacyCertificateInstallationDoesNotIgnoreCancellation(t *testing.T) {
	c := newTestCloudInitializer(t, "ID=azurelinux\n")
	serveCloudTestResponses(t, c, cloudTestCertificate(t), "not used")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c.run = func(*exec.Cmd) error {
		cancel()
		return ctx.Err()
	}
	require.ErrorIs(t, c.refreshCertificates(ctx, "usnateast"), context.Canceled)
}

func TestCloudCertificateResourceNamesPreserveShellQuery(t *testing.T) {
	c := newTestCloudInitializer(t, "ID=azurelinux\n")
	cert := cloudTestCertificate(t)
	var fetched atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch kind := r.URL.Query().Get("type"); {
		case r.URL.Path == "/acms/isOptedInForRootCerts":
			_, _ = io.WriteString(w, `{"IsOptedInForRootCerts":true}`)
		case kind == "operationrequestsroot":
			_, _ = io.WriteString(w, `{"OperationsInfo":[{"ResouceFileName":"root+ca.crt"}]}`)
		case kind == "operationrequestsintermediate":
			_, _ = io.WriteString(w, `{"OperationsInfo":[{"ResouceFileName":"intermediate.crt"}]}`)
		case r.RequestURI == "/machine?comp=acmspackage&type=root+ca&ext=crt", kind == "intermediate":
			fetched.Store(true)
			_, _ = w.Write(cert)
		default:
			t.Errorf("unexpected certificate resource: %s", r.RequestURI)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	c.wireEndpoint = server.URL
	require.NoError(t, c.refreshCertificates(t.Context(), "westus2"))
	require.True(t, fetched.Load())
	installed, err := os.ReadFile(c.path("/etc/pki/ca-trust/source/anchors/root+ca.crt"))
	require.NoError(t, err)
	require.Equal(t, cert, installed)
}

func TestCloudCertificateLoggingIsOptInAndPublicOnly(t *testing.T) {
	for _, enabled := range []string{"false", "true"} {
		t.Run(enabled, func(t *testing.T) {
			t.Setenv("AKS_CLOUD_LOG_CERTIFICATES", enabled)
			logs := installLogCapturer(t)
			c := newTestCloudInitializer(t, "ID=azurelinux\n")
			cert := cloudTestCertificate(t)
			payload := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("not-a-real-private-key")})
			payload = append(payload, cert...)
			serveCloudTestResponses(t, c, payload, `{"IsOptedInForRootCerts":true}`)
			require.NoError(t, c.refreshCertificates(t.Context(), "westus2"))
			found := false
			for _, record := range logs.getRecords() {
				for _, value := range record.Attrs {
					require.NotContains(t, value, "PRIVATE KEY")
					if strings.Contains(value, "BEGIN CERTIFICATE") {
						found = true
					}
				}
			}
			require.Equal(t, enabled == "true", found)
			got, err := os.ReadFile(c.path("/etc/pki/ca-trust/source/anchors/root.crt"))
			require.NoError(t, err)
			require.Equal(t, payload, got)
		})
	}
}

func TestCloudCertificateInvalidOperationsDoNotInstall(t *testing.T) {
	for _, response := range []string{
		`{}`, `{"OperationsInfo":[]}`, `{"OperationsInfo":[{"ResouceFileName":"../escape.crt"}]}`,
		`{"OperationsInfo":[{"ResouceFileName":"/escape.crt"}]}`, `{"OperationsInfo":[{"ResouceFileName":"missing-extension"}]}`,
	} {
		t.Run(response, func(t *testing.T) {
			c := newTestCloudInitializer(t, "ID=azurelinux\n")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/acms/isOptedInForRootCerts" {
					_, _ = io.WriteString(w, `{"IsOptedInForRootCerts":true}`)
				} else {
					_, _ = io.WriteString(w, response)
				}
			}))
			defer server.Close()
			c.wireEndpoint = server.URL
			c.run = func(*exec.Cmd) error {
				t.Fatal("invalid operations must not install certificates")
				return nil
			}
			require.Error(t, c.refreshCertificates(t.Context(), "westus2"))
			_, err := os.Stat(c.path("/etc/pki/ca-trust/source/anchors"))
			require.ErrorIs(t, err, os.ErrNotExist)
		})
	}
}

func TestCloudPeriodicRefreshDoesNotInitializeRepositoriesOrSchedules(t *testing.T) {
	c := newTestCloudInitializer(t, cloudTestUbuntu)
	requests := serveCloudTestResponses(t, c, cloudTestCertificate(t), `{"IsOptedInForRootCerts":true}`)
	var commands []string
	c.run = func(cmd *exec.Cmd) error {
		commands = append(commands, strings.Join(cmd.Args, " "))
		return nil
	}
	require.NoError(t, c.refreshCertificates(t.Context(), "westus2"))
	require.Equal(t, []string{"update-ca-certificates"}, commands)
	require.Len(t, requests, 5)
	_, err := os.Stat(c.path(defaultAptSourcesDir))
	require.ErrorIs(t, err, os.ErrNotExist)
	require.Equal(t, []string{
		"rcv1p.certEndpointMode", "rcv1p.isOptedIn", "rcv1p.optedIn", "rcv1p.retrieveCerts", "rcv1p.certCount",
		"rcv1p.installCertsToTrustStore", "CloudCertificateRefresh",
	}, cloudEventTasks(c))
	events := c.eventLogger.Events()
	require.True(t, strings.HasPrefix(events[0].Message, "mode=rcv1p, location=westus2 |"), events[0].Message)
	require.True(t, strings.HasPrefix(events[4].Message, "downloaded 2 certificates |"), events[4].Message)
}

func TestCloudCertificateRefreshReportsRCV1PFailures(t *testing.T) {
	// A periodic refresh has no shell retry, so it emits the init-aks-cloud.sh RCV1P failure events.
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *cloudInitializer)
		want  []string
	}{
		{"opt-in check", func(t *testing.T, c *cloudInitializer) {
			serveCloudTestResponses(t, c, nil, "")
		}, []string{"rcv1p.certEndpointMode", "rcv1p.isOptedIn", "rcv1p.optInCheckFailed", "CloudCertificateRefresh"}},
		{"retrieval", func(t *testing.T, c *cloudInitializer) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/acms/isOptedInForRootCerts" {
					_, _ = io.WriteString(w, `{"IsOptedInForRootCerts":true}`)
					return
				}
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
			}))
			t.Cleanup(server.Close)
			c.wireEndpoint, c.wireClient = server.URL, server.Client()
		}, []string{
			"rcv1p.certEndpointMode", "rcv1p.isOptedIn", "rcv1p.optedIn", "rcv1p.retrieveCerts", "rcv1p.retrieveCertsFailed",
			"CloudCertificateRefresh",
		}},
		{"installation", func(t *testing.T, c *cloudInitializer) {
			serveCloudTestResponses(t, c, cloudTestCertificate(t), `{"IsOptedInForRootCerts":true}`)
			c.run = func(*exec.Cmd) error { return errors.New("trust store update failed") }
		}, []string{
			"rcv1p.certEndpointMode", "rcv1p.isOptedIn", "rcv1p.optedIn", "rcv1p.retrieveCerts", "rcv1p.certCount",
			"rcv1p.installCertsToTrustStore", "rcv1p.installCertsFailed", "CloudCertificateRefresh",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCloudInitializer(t, cloudTestUbuntu)
			tc.setup(t, c)
			require.Error(t, c.refreshCertificates(t.Context(), "westus2"))
			require.Equal(t, tc.want, cloudEventTasks(c))
			events := c.eventLogger.Events()
			// Like logs_to_events, timed steps stay informational when they fail.
			for _, event := range events[:len(events)-2] {
				require.Equal(t, "Informational", event.EventLevel, event.TaskName)
			}
			for _, event := range events[len(events)-2:] {
				require.Equal(t, "Error", event.EventLevel, event.TaskName)
			}
		})
	}
}
