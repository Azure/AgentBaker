package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func writeProxyConfig(t *testing.T, httpProxy, httpsProxy string, noProxy []string, ca string) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"http_proxy_config": map[string]any{
			"http_proxy": httpProxy, "https_proxy": httpsProxy,
			"no_proxy_entries": noProxy, "proxy_trusted_ca": ca,
		},
	})
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, os.WriteFile(path, data, 0600))
	return path
}

func TestEarlyProxySettings(t *testing.T) {
	config := writeProxyConfig(t, "http://config", "http://config-https", []string{"config.internal"}, "")
	t.Run("config-only", func(t *testing.T) {
		httpProxy, httpsProxy, noProxy, ca, err := earlyProxySettings(ProvisionFlags{ProvisionConfig: config})
		require.NoError(t, err)
		require.Equal(t, "http://config", httpProxy)
		require.Equal(t, "http://config-https", httpsProxy)
		require.Equal(t, "config.internal", noProxy)
		require.Empty(t, ca)
	})
	t.Run("NBC takes precedence and preserves literal shell-quoted credentials", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "nbc.sh")
		content := `HTTP_PROXY_URLS='http://user:p'"'"'$(literal)@proxy' HTTPS_PROXY_URLS='' NO_PROXY_URLS='internal' HTTP_PROXY_TRUSTED_CA='' SHOULD_CONFIGURE_HTTP_PROXY="true" /bin/true`
		require.NoError(t, os.WriteFile(path, []byte(content), 0600))
		httpProxy, httpsProxy, noProxy, _, err := earlyProxySettings(ProvisionFlags{ProvisionConfig: config, NBCCmd: path})
		require.NoError(t, err)
		require.Equal(t, "http://user:p'$(literal)@proxy", httpProxy)
		require.Empty(t, httpsProxy)
		require.Equal(t, "internal", noProxy)
	})
	t.Run("incomplete NBC fails rather than using different config", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "nbc.sh")
		require.NoError(t, os.WriteFile(path, []byte("HTTP_PROXY_URLS='http://proxy'"), 0600))
		_, _, _, _, err := earlyProxySettings(ProvisionFlags{ProvisionConfig: config, NBCCmd: path})
		require.ErrorContains(t, err, "missing")
	})
}

func TestPrepareEarlyProxy(t *testing.T) {
	server := httptest.NewTLSServer(nil)
	defer server.Close()
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	ca := base64.StdEncoding.EncodeToString(cert)
	root := t.TempDir()
	system := filepath.Join(root, "system.pem")
	require.NoError(t, os.WriteFile(system, cert, 0600))
	proxy := "http://user:secret@proxy.example:8080"
	config := writeProxyConfig(t, proxy, proxy, []string{".internal"}, ca)
	env, cleanup, err := prepareEarlyProxy(ProvisionFlags{ProvisionConfig: config}, filepath.Join(root, "run"), filepath.Join(root, "no-apt"), []string{system})
	require.NoError(t, err)
	values := envSliceToMap(env)
	require.Equal(t, proxy, values["HTTP_PROXY"])
	require.Equal(t, proxy, values["https_proxy"])
	require.Equal(t, ".internal,168.63.129.16,169.254.169.254", values["NO_PROXY"])
	require.Equal(t, values["SSL_CERT_FILE"], values["CURL_CA_BUNDLE"])
	require.Equal(t, values["SSL_CERT_FILE"], values["AKS_EARLY_PROXY_CA_BUNDLE"])
	for _, key := range []string{"SSL_CERT_FILE", "APT_CONFIG"} {
		data, readErr := os.ReadFile(values[key])
		require.NoError(t, readErr)
		require.NotContains(t, string(data), "secret")
		info, statErr := os.Stat(values[key])
		require.NoError(t, statErr)
		require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	}
	bundle, err := os.ReadFile(values["SSL_CERT_FILE"])
	require.NoError(t, err)
	require.Equal(t, 2, strings.Count(string(bundle), "BEGIN CERTIFICATE"))
	cleanup()
	require.NoFileExists(t, values["SSL_CERT_FILE"])
}

func TestPrepareEarlyProxyFailureAndWildcard(t *testing.T) {
	root := t.TempDir()
	bad := writeProxyConfig(t, "http://proxy", "", nil, "invalid-base64!")
	_, _, err := prepareEarlyProxy(ProvisionFlags{ProvisionConfig: bad}, root, filepath.Join(root, "no-apt"), nil)
	require.ErrorContains(t, err, "decode proxy CA")
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	require.Empty(t, entries)

	wildcard := writeProxyConfig(t, "http://proxy", "", []string{"*"}, "")
	env, cleanup, err := prepareEarlyProxy(ProvisionFlags{ProvisionConfig: wildcard}, root, filepath.Join(root, "no-apt"), nil)
	require.NoError(t, err)
	defer cleanup()
	require.Equal(t, "*", envSliceToMap(env)["NO_PROXY"])
}

func TestPrepareEarlyProxyClearsCapturedProxy(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux APT configuration")
	}
	if _, err := exec.LookPath("apt-config"); err != nil {
		t.Skip("apt-config not installed")
	}
	t.Setenv("HTTP_PROXY", "http://baked:1")
	t.Setenv("https_proxy", "http://baked:1")
	t.Setenv("ALL_PROXY", "http://baked:1")
	root := t.TempDir()
	parts := filepath.Join(root, "parts")
	require.NoError(t, os.Mkdir(parts, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(parts, "95proxy"), []byte(`Acquire::http::Proxy "http://baked:1";`), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(parts, "20custom"), []byte(`Acquire::Retries "7";`), 0600))
	config := writeProxyConfig(t, "", "", nil, "")
	env, cleanup, err := prepareEarlyProxy(ProvisionFlags{ProvisionConfig: config}, filepath.Join(root, "run"), parts, nil)
	require.NoError(t, err)
	defer cleanup()
	values := envSliceToMap(env)
	require.Empty(t, values["HTTP_PROXY"])
	require.Empty(t, values["https_proxy"])
	require.Empty(t, values["ALL_PROXY"])
	require.Equal(t, "168.63.129.16,169.254.169.254", values["NO_PROXY"])
	cmd := exec.Command("apt-config", "dump")
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
	require.NotContains(t, string(output), "http://baked:1")
	require.Contains(t, string(output), `Acquire::Retries "7"`)
}

func TestInstallWithRpmUsesEarlyProxyTrust(t *testing.T) {
	t.Setenv("AKS_EARLY_PROXY_CA_BUNDLE", "/run/aks/test-ca.pem")
	var got []string
	app := &App{cmdRun: func(cmd *exec.Cmd) error {
		got = cmd.Args
		return nil
	}}
	require.NoError(t, app.installWithRpm(context.Background(), "dnf", "1.2.3"))
	require.Contains(t, got, "--setopt=sslcacert=/run/aks/test-ca.pem")
	require.Contains(t, got, "--setopt=proxy_sslcacert=/run/aks/test-ca.pem")
	got = nil
	require.NoError(t, app.installWithRpm(context.Background(), "tdnf", "1.2.3"))
	require.Equal(t, []string{"tdnf", "install", "-y", "--refresh", "--allowerasing", "aks-node-controller-1.2.3"}, got)
}

func TestEarlyProxyCommandParsesLauncherArguments(t *testing.T) {
	app := NewTestApp(t, TestAppConfig{}).App
	logs := installLogCapturer(t)
	missing := filepath.Join(t.TempDir(), "missing-config.json")
	exitCode := app.Run(context.Background(), []string{
		"aks-node-controller", "early-proxy", "--provision-config=" + missing,
		"--", "/opt/azure/containers/aks-node-controller-launcher.sh", "--early",
	})
	require.Equal(t, 1, exitCode)
	records := logs.getRecords()
	require.NotEmpty(t, records)
	require.Contains(t, records[len(records)-1].Attrs["error"], "read provision config")
}

func TestEarlyProxyToolsWithTLSProxyAndCustomCA(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux acquisition tools")
	}
	for _, tool := range []string{"bash", "curl", "apt-get"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	var requests atomic.Int32
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte("proxy-ok"))
	}))
	defer origin.Close()
	proxy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		expectedAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("user:secret"))
		if r.Method != http.MethodConnect || r.Header.Get("Proxy-Authorization") != expectedAuth {
			http.Error(w, "bad proxy request", http.StatusProxyAuthRequired)
			return
		}
		upstream, err := net.Dial("tcp", origin.Listener.Addr().String())
		if err != nil {
			http.Error(w, "upstream unavailable", http.StatusBadGateway)
			return
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			_ = upstream.Close()
			http.Error(w, "hijacking unavailable", http.StatusInternalServerError)
			return
		}
		client, _, err := hijacker.Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		_, _ = client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		go func() { _, _ = io.Copy(upstream, client); _ = upstream.Close() }()
		go func() { _, _ = io.Copy(client, upstream); _ = client.Close() }()
	}))
	defer proxy.Close()
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: origin.Certificate().Raw})
	system := filepath.Join(t.TempDir(), "system.pem")
	require.NoError(t, os.WriteFile(system, cert, 0600))
	proxyURL := strings.Replace(proxy.URL, "https://", "https://user:secret@", 1)
	config := writeProxyConfig(t, proxyURL, proxyURL, nil, base64.StdEncoding.EncodeToString(cert))
	aptParts := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(aptParts, "95proxy"), []byte(`Acquire::https::Proxy "http://stale:1";`), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(aptParts, "20custom"), []byte(`Acquire::Retries "0";`), 0600))
	env, cleanup, err := prepareEarlyProxy(ProvisionFlags{ProvisionConfig: config}, t.TempDir(), aptParts, []string{system})
	require.NoError(t, err)
	defer cleanup()
	_, port, err := net.SplitHostPort(origin.Listener.Addr().String())
	require.NoError(t, err)
	url := fmt.Sprintf("https://example.com:%s/", port)
	t.Run("RepoDepot curl", func(t *testing.T) {
		cmd := exec.Command("bash", "-c",
			`__SOURCED__=1; source <(tr -d '\r' < "$1"); repo_curl -fsSL "$2"`,
			"--", "../parts/linux/cloud-init/artifacts/init-aks-cloud.sh", url)
		cmd.Env = env
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", output)
		require.Equal(t, "proxy-ok", string(output))
	})
	t.Run("rejects an untrusted TLS proxy", func(t *testing.T) {
		badBundle := filepath.Join(t.TempDir(), "bad.pem")
		require.NoError(t, os.WriteFile(badBundle, []byte("not a certificate"), 0600))
		cmd := exec.Command("bash", "-c",
			`__SOURCED__=1; source <(tr -d '\r' < "$1"); repo_curl -fsSL "$2"`,
			"--", "../parts/linux/cloud-init/artifacts/init-aks-cloud.sh", url)
		cmd.Env = append([]string(nil), env...)
		cmd.Env = append(cmd.Env, "AKS_EARLY_PROXY_CA_BUNDLE="+badBundle, "CURL_CA_BUNDLE="+badBundle)
		output, err := cmd.CombinedOutput()
		require.Error(t, err, "%s", output)
		require.NotContains(t, string(output), "secret")
	})
	t.Run("Go repository client", func(t *testing.T) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestEarlyProxyGoClientHelper$")
		cmd.Env = append([]string(nil), env...)
		cmd.Env = append(cmd.Env, "AKS_TEST_PROXY_URL="+url)
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", output)
	})
	t.Run("apt", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(dir, "lists"), 0755))
		require.NoError(t, os.Mkdir(filepath.Join(dir, "lists", "partial"), 0755))
		sources := filepath.Join(dir, "sources.list")
		require.NoError(t, os.WriteFile(sources, []byte("deb [trusted=yes] "+url+" stable main\n"), 0600))
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "apt-get", "update",
			"-o", "Dir::Etc::sourcelist="+sources,
			"-o", "Dir::Etc::sourceparts=-",
			"-o", "Dir::State::lists="+filepath.Join(dir, "lists"),
			"-o", "Debug::NoLocking=1",
			"-o", "Acquire::Retries=0")
		cmd.Env = env
		output, _ := cmd.CombinedOutput()
		require.NoError(t, ctx.Err(), "%s", output)
		require.NotContains(t, string(output), "Certificate verification failed")
		require.Greater(t, requests.Load(), int32(2), "apt did not reach the TLS origin: %s", output)
	})
}

func TestEarlyProxyGoClientHelper(t *testing.T) {
	url := os.Getenv("AKS_TEST_PROXY_URL")
	if url == "" {
		return
	}
	client := &http.Client{Transport: &http.Transport{Proxy: environmentProxy}, Timeout: 5 * time.Second}
	response, err := client.Get(url)
	require.NoError(t, err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, "proxy-ok", string(body))
}
