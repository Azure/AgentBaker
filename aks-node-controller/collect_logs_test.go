package main

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadLogDestination(t *testing.T) {
	const valid = "https://storage.blob.core.windows.net/logs/vm/logs.zip?sig=private-signature"
	for _, test := range []struct {
		name  string
		value string
		stdin string
		valid bool
	}{
		{name: "argument", value: valid, valid: true},
		{name: "stdin", value: "-", stdin: valid + "\r\n", valid: true},
		{name: "oversized stdin", value: "-", stdin: strings.Repeat("a", maxSASURLLength+1)},
		{name: "not HTTPS", value: "http" + strings.TrimPrefix(valid, "https")},
		{name: "not Azure Blob", value: "https://blob.core.windows.net.example.org/logs/file.zip?sig=private-signature"},
		{name: "no blob", value: "https://storage.blob.core.windows.net/container?sig=private-signature"},
		{name: "no signature", value: "https://storage.blob.core.windows.net/container/file.zip"},
		{name: "bad escape", value: valid + "%"},
	} {
		t.Run(test.name, func(t *testing.T) {
			destination, err := readLogDestination(test.value, strings.NewReader(test.stdin))
			if test.valid {
				require.NoError(t, err)
				assert.Equal(t, valid, destination.String())
				return
			}
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "private-signature")
		})
	}
}

func testLogArchive(t *testing.T, name, contents string) []byte {
	t.Helper()
	var data bytes.Buffer
	z := zip.NewWriter(&data)
	if name != "" {
		w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		require.NoError(t, err)
		_, err = io.WriteString(w, contents)
		require.NoError(t, err)
	}
	require.NoError(t, z.Close())
	return data.Bytes()
}

func TestCollectAndUploadLogs(t *testing.T) {
	valid := testLogArchive(t, "kubelet.log", "node diagnostic output")
	corrupt := bytes.Replace(valid, []byte("node diagnostic output"), []byte("bad! diagnostic output"), 1)
	for _, test := range []struct {
		name   string
		bundle []byte
		status int
		err    string
	}{
		{name: "valid ZIP", bundle: valid, status: http.StatusCreated},
		{name: "empty ZIP", bundle: testLogArchive(t, "", ""), err: "no diagnostic data"},
		{name: "only collector transcript", bundle: testLogArchive(t, "collect-windows-logs-output.log", "collector ran"), err: "no diagnostic data"},
		{name: "bad checksum", bundle: corrupt, err: "checksum"},
		{name: "failed upload", bundle: valid, status: http.StatusForbidden, err: "HTTP 403"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var collectedDir string
			collect := func(_ context.Context, dir string) (string, error) {
				collectedDir = dir
				path := filepath.Join(dir, "logs.zip")
				return path, os.WriteFile(path, test.bundle, 0o600)
			}
			uploads := make(chan []byte, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPut, r.Method)
				assert.Equal(t, "/container/logs.zip", r.URL.Path)
				assert.Equal(t, "private-signature", r.URL.Query().Get("sig"))
				assert.Equal(t, "BlockBlob", r.Header.Get("x-ms-blob-type"))
				data, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				uploads <- data
				if test.status == 0 {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, "private-signature")
			}))
			defer server.Close()
			destination, err := url.Parse(server.URL + "/container/logs.zip?sig=private-signature")
			require.NoError(t, err)

			err = collectAndUploadLogs(t.Context(), destination, collect, server.Client())
			if test.err != "" {
				require.ErrorContains(t, err, test.err)
				assert.NotContains(t, err.Error(), "private-signature")
			} else {
				require.NoError(t, err)
			}
			if test.status != 0 {
				select {
				case got := <-uploads:
					assert.Equal(t, test.bundle, got)
				default:
					t.Fatal("expected an upload")
				}
			} else {
				assert.Empty(t, uploads)
			}
			assert.NoDirExists(t, collectedDir)
		})
	}
}

func TestCollectLinuxNodeLogs(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("runs the Linux collector handoff")
	}
	const fixture = `
collectLogs() (
	trap 'rm -f "$LOG_BUNDLE"' EXIT
	printf 'fixture bundle' >"$LOG_BUNDLE"
	uploadLogBundle "$LOG_BUNDLE"
)
uploadLogBundle() { return 42; }
${__SOURCED__:+return}
collectLogs
`
	for _, test := range []struct {
		name    string
		script  string
		wantErr string
	}{
		{name: "takes ownership before collector cleanup", script: fixture},
		{name: "fails without hook", script: `${__SOURCED__:+return}`, wantErr: "requires synchronous upload hook"},
		{name: "disabled collector has no bundle", script: "collectLogs() { return 0; }", wantErr: "did not produce a bundle"},
	} {
		t.Run(test.name, func(t *testing.T) {
			collector := filepath.Join(t.TempDir(), "collector script")
			require.NoError(t, os.WriteFile(collector, []byte(test.script), 0o600))
			dir := t.TempDir()
			bundle, err := collectLinuxNodeLogs(t.Context(), dir, collector)
			if test.wantErr != "" {
				require.ErrorContains(t, err, test.wantErr)
				return
			}
			require.NoError(t, err)
			assert.NoFileExists(t, filepath.Join(dir, "collector-output.zip"))
			info, err := os.Stat(bundle)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
			data, err := os.ReadFile(bundle)
			require.NoError(t, err)
			assert.Equal(t, "fixture bundle", string(data))
		})
	}
}

func TestCollectWindowsNodeLogs(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires Windows PowerShell")
	}
	collector := filepath.Join(t.TempDir(), "collector script.ps1")
	const script = `
Set-Content -Path (Join-Path $env:TEMP 'fixture.txt') -Value 'fixture'
Set-Content -Path 'test_logs.zip' -Value 'fixture bundle'
`
	require.NoError(t, os.WriteFile(collector, []byte(script), 0o600))
	dir := t.TempDir()
	bundle, err := collectWindowsNodeLogs(t.Context(), dir, collector)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "test_logs.zip"), bundle)
	assert.FileExists(t, filepath.Join(dir, "fixture.txt"))
}
