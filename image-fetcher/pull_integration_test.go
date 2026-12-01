package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"text/template"
	"time"

	containerd "github.com/containerd/containerd/v2/client"
	"github.com/containerd/containerd/v2/core/content"
	"github.com/containerd/containerd/v2/core/images"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/identity"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// Run with IMAGE_FETCHER_RUNTIME_TEST=1 inside an isolated user/mount namespace.
func TestPullImageRuntimeIntegration(t *testing.T) {
	if os.Getenv("IMAGE_FETCHER_RUNTIME_TEST") != "1" {
		t.Skip("requires an isolated containerd and mount-capable user namespace")
	}
	if os.Geteuid() != 0 {
		t.Fatal("run the integration test in an isolated user/mount namespace")
	}
	for _, style := range []string{"target-rendered-v2", "legacy-v2"} {
		t.Run(style, func(t *testing.T) { testPullImageRuntime(t, style) })
	}
}

//nolint:gocognit
func testPullImageRuntime(t *testing.T, style string) {
	snapshotter := "overlayfs"
	blobs, manifest, layer := registryTestImage(t)
	var sourceRequests, mirrorRequests atomic.Int32
	var denyRequests atomic.Bool
	var outage atomic.Bool
	requestLog := func(destination string, r *http.Request) {
		t.Logf("destination=%s method=%s path=%s", destination, r.Method, r.URL.Path)
	}
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sourceRequests.Add(1)
		requestLog("forbidden-origin", r)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer source.Close()
	mirror := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorRequests.Add(1)
		requestLog("TLS-mirror", r)
		if outage.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		user, password, ok := r.BasicAuth()
		if !ok || user != "runtime-user" || password != "runtime-password" || denyRequests.Load() {
			w.Header().Set("WWW-Authenticate", `Basic realm="runtime-mirror"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var data []byte
		switch {
		case strings.HasPrefix(r.URL.Path, "/v2/test/image/manifests/"):
			data = manifest
			w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
		case strings.HasPrefix(r.URL.Path, "/v2/test/image/blobs/"):
			data = blobs[strings.TrimPrefix(r.URL.Path, "/v2/test/image/blobs/")]
			w.Header().Set("Content-Type", "application/octet-stream")
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if data == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Docker-Content-Digest", digest.FromBytes(data).String())
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
	}))
	defer mirror.Close()
	root, rootErr := os.MkdirTemp("..", ".r-")
	if rootErr != nil {
		t.Fatal(rootErr)
	}
	root, rootErr = filepath.Abs(root)
	if rootErr != nil {
		t.Fatal(rootErr)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	sourceHost := strings.TrimPrefix(source.URL, "http://")
	mirrorHost := strings.TrimPrefix(mirror.URL, "https://")
	hostRoot := filepath.Join(root, "hosts")
	hostDir := filepath.Join(hostRoot, sourceHost)
	if err := os.MkdirAll(hostDir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"hosts.toml": []byte(fmt.Sprintf("server = %q\nca = 'ca.crt'\n", mirror.URL)),
		"ca.crt": pem.EncodeToMemory(&pem.Block{
			Type: "CERTIFICATE", Bytes: mirror.Certificate().Raw,
		}),
	} {
		if err := os.WriteFile(filepath.Join(hostDir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	pluginConfig := fmt.Sprintf(`version = 2
[plugins."io.containerd.grpc.v1.cri".containerd]
snapshotter = %q
[plugins."io.containerd.grpc.v1.cri".registry]
config_path = %q
[plugins."io.containerd.grpc.v1.cri".registry.configs.%q.auth]
username = "runtime-user"
password = "runtime-password"
`, snapshotter, hostRoot, mirrorHost)
	if style == "target-rendered-v2" {
		data, err := os.ReadFile("../aks-node-controller/parser/templates/containerd_v2_no_GPU.toml.gtpl")
		if err != nil {
			t.Fatal(err)
		}
		renderer, err := template.New("target").Funcs(template.FuncMap{
			"getHasDataDir":                    func(any) bool { return false },
			"isKubernetesVersionGe":            func(string, string) bool { return true },
			"getEnsureNoDupePromiscuousBridge": func(any) bool { return false },
		}).Parse(string(data))
		if err != nil {
			t.Fatal(err)
		}
		var rendered bytes.Buffer
		err = renderer.Execute(&rendered, map[string]any{
			"GetKubernetesVersion": "1.34.1",
			"KubeBinaryConfig":     map[string]string{"GetPodInfraContainerImageUrl": "mcr.microsoft.com/oss/kubernetes/pause:3.10"},
		})
		if err != nil {
			t.Fatal(err)
		}
		pluginConfig = strings.ReplaceAll(rendered.String(), "/etc/containerd/certs.d", hostRoot)
		pluginConfig = strings.ReplaceAll(pluginConfig, `address = "0.0.0.0:10257"`, `address = ""`)
		pluginConfig += fmt.Sprintf(`
[plugins."io.containerd.cri.v1.images".registry.configs.%q.auth]
username = "runtime-user"
password = "runtime-password"
`, mirrorHost)
	}
	importPath := filepath.Join(root, "cri.toml")
	if err := os.WriteFile(importPath, []byte(pluginConfig), 0600); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`version = 2
imports = [%q]
root = %q
state = %q
[grpc]
address = %q
[plugins."io.containerd.nri.v1.nri"]
disable = true
`, importPath, filepath.Join(root, "root"), filepath.Join(root, "state"), filepath.Join(root, "c.sock"))
	client := startRegistryTestRuntime(t, root, config)
	ctx, cancel := context.WithTimeout(namespaces.WithNamespace(context.Background(), "image-cache-review"), 45*time.Second)
	defer cancel()
	effective, effectiveErr := effectiveContainerdConfig(ctx)
	if effectiveErr != nil {
		t.Fatal(effectiveErr)
	}
	effectiveSnapshotter, effectiveErr := snapshotterFromConfig(effective)
	if effectiveErr != nil || effectiveSnapshotter != snapshotter {
		t.Fatalf("effective snapshotter=%q err=%v", effectiveSnapshotter, effectiveErr)
	}
	version, versionErr := client.Version(ctx)
	if versionErr != nil || !strings.HasPrefix(version.Version, "2.3.7") {
		t.Fatalf("requires target package containerd 2.3.7, got %+v err=%v", version, versionErr)
	}
	if output := os.Getenv("IMAGE_FETCHER_RUNTIME_EVIDENCE"); output != "" {
		for name, data := range map[string][]byte{"effective-config.toml": effective, "input-config.toml": []byte(config), "cri-import.toml": []byte(pluginConfig)} {
			if err := os.WriteFile(filepath.Join(output, style+"-"+name), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Logf("runtime=%s revision=%s snapshotter=%s config=%s", version.Version, version.Revision, snapshotter, style)
	crictl := os.Getenv("IMAGE_FETCHER_CRICTL")
	if crictl == "" {
		t.Fatal("IMAGE_FETCHER_CRICTL is required for independent daemon policy inspection")
	}
	ref := sourceHost + "/test/image:tag"
	firstSuccessfulPull := true
	assertResult := func(want string) {
		t.Helper()
		result, err := pullAndUnpackImage(ctx, client, ref)
		if err != nil {
			t.Fatal(err)
		}
		if result.Outcome != want || result.Snapshotter != snapshotter || result.Digest != digest.FromBytes(manifest).String() {
			t.Fatalf("unexpected result: %+v", result)
		}
		timings := result.Timings
		if timings == nil || timings.Config <= 0 || timings.CacheCheck <= 0 ||
			timings.Verification <= 0 || timings.Total <= 0 {
			t.Fatalf("missing readiness phase timings: %+v", timings)
		}
		if want == "pulled" && (timings.Download <= 0 || timings.PullAndUnpack <= 0) {
			t.Fatalf("cold/repair fetch and pull were not timed: %+v", timings)
		}
		if timings.Unpack > timings.Total || (want == "pulled" && timings.Unpack > timings.PullAndUnpack) {
			t.Fatalf("unpack window exceeds its enclosing operation: %+v", timings)
		}
		if want != "pulled" && (timings.Download != 0 || timings.PullAndUnpack != 0) {
			t.Fatalf("local operation was labeled as a download: %+v", timings)
		}
		if want == "cache-hit" && timings.UnpackObserved {
			t.Fatalf("complete cache hit was labeled as unpack: %+v", timings)
		}
		if (want == "unpacked" || firstSuccessfulPull) &&
			(!timings.UnpackObserved || timings.Unpack <= 0) {
			t.Fatalf("actual unpack was not observed: %+v", timings)
		}
		firstSuccessfulPull = false
		t.Logf("result=%s phase-timings=%+v", want, timings)
		image, err := client.GetImage(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		unpacked, err := image.IsUnpacked(ctx, snapshotter)
		if err != nil || !unpacked {
			t.Fatalf("independent snapshot check failed: unpacked=%t err=%v", unpacked, err)
		}
		reader, err := client.ContentStore().ReaderAt(ctx, ocispec.Descriptor{Digest: layer})
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(content.NewReader(reader))
		_ = reader.Close()
		if err != nil || digest.FromBytes(data) != layer {
			t.Fatalf("independent compressed-layer check failed: %v", err)
		}
		t.Logf("result=%s independent-content=complete independent-snapshotter=%s ready=true mirror=%d origin=%d", want, snapshotter, mirrorRequests.Load(), sourceRequests.Load())
	}
	denyRequests.Store(true)
	t.Setenv("CONTAINERD_SOCKET", filepath.Join(root, "c.sock"))
	t.Setenv("CONTAINERD_NAMESPACE", "image-cache-review")
	var failedOutput bytes.Buffer
	command := newCommand()
	command.Writer = &failedOutput
	if err := command.Run(ctx, []string{"image-fetcher", "pull-image", "--image", ref}); err == nil {
		t.Fatal("fully cold denied credentials must fail")
	}
	var failedResult pullImageResult
	if err := json.Unmarshal(failedOutput.Bytes(), &failedResult); err != nil {
		t.Fatal(err)
	}
	if failedResult.Outcome != "failed" || failedResult.Timings == nil ||
		failedResult.Timings.Download <= 0 || failedResult.Timings.PullAndUnpack != 0 {
		t.Fatalf("CLI lost failed-phase timing: %+v", failedResult)
	}
	contentInfo, err := client.ContentStore().ListStatuses(ctx)
	if err != nil || len(contentInfo) != 0 {
		t.Fatalf("denied cold pull left active ingest: %v %v", contentInfo, err)
	}
	if _, checkErr := client.GetImage(ctx, ref); checkErr == nil {
		t.Fatal("denied cold pull created image")
	}
	if err = client.ContentStore().Walk(ctx, func(content.Info) error {
		t.Error("fully cold denied credentials must not populate any content")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("fully-cold-denied mirror=%d origin=%d", mirrorRequests.Load(), sourceRequests.Load())
	denyRequests.Store(false)
	assertResult("pulled")
	requestsAfterCold := mirrorRequests.Load()
	if requestsAfterCold == 0 {
		t.Fatal("cold pull did not reach the configured mirror")
	}
	assertResult("cache-hit")
	if mirrorRequests.Load() != requestsAfterCold {
		t.Fatal("fully warm available-registry path made a network request")
	}
	outage.Store(true)
	assertResult("cache-hit")
	image, err := client.GetImage(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	diffIDs, err := image.RootFS(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = client.SnapshotService(snapshotter).Remove(ctx, identity.ChainID(diffIDs).String()); err != nil {
		t.Fatal(err)
	}
	assertResult("unpacked")
	if mirrorRequests.Load() != requestsAfterCold {
		t.Fatal("warm or local-only unpack contacted the registry")
	}
	if _, pullErr := pullAndUnpackImage(ctx, client, sourceHost+"/test/image:uncached-outage"); pullErr == nil {
		t.Fatal("uncached reference must not report readiness during registry outage")
	}
	t.Logf("uncached-outage failed mirror=%d origin=%d", mirrorRequests.Load(), sourceRequests.Load())
	outage.Store(false)
	if err = client.ContentStore().Delete(ctx, layer); err != nil {
		t.Fatal(err)
	}
	if _, missingErr := client.ContentStore().Info(ctx, layer); missingErr == nil {
		t.Fatal("missing-layer setup did not remove containerd content")
	}
	assertResult("pulled")
	if mirrorRequests.Load() <= requestsAfterCold {
		t.Fatal("missing compressed content was not repaired from the mirror")
	}
	wrongBlobs, wrongManifest, _ := registryTestImagePlatform(t, "wrong-platform")
	for value, data := range wrongBlobs {
		if err = content.WriteBlob(ctx, client.ContentStore(), value, bytes.NewReader(data), ocispec.Descriptor{Digest: digest.Digest(value), Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
	}
	wrongTarget := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromBytes(wrongManifest), Size: int64(len(wrongManifest))}
	if err = content.WriteBlob(ctx, client.ContentStore(), "wrong-manifest", bytes.NewReader(wrongManifest), wrongTarget); err != nil {
		t.Fatal(err)
	}
	if _, err = client.ImageService().Update(ctx, images.Image{Name: ref, Target: wrongTarget}, "target"); err != nil {
		t.Fatal(err)
	}
	wrongImage, wrongErr := client.GetImage(ctx, ref)
	if wrongErr != nil {
		t.Fatal(wrongErr)
	}
	if wrongErr = validateImagePlatform(ctx, wrongImage, ocispec.Platform{OS: "linux", Architecture: runtime.GOARCH}); wrongErr == nil {
		t.Fatal("wrong-platform setup was not foreign-platform")
	}
	beforeRepair := mirrorRequests.Load()
	assertResult("pulled")
	if mirrorRequests.Load() <= beforeRepair {
		t.Fatal("wrong platform was not repaired")
	}
	daemonRef := sourceHost + "/test/image:daemon-policy"
	beforeDaemon := mirrorRequests.Load()
	daemonOutput, err := exec.CommandContext(ctx, crictl, "--runtime-endpoint", "unix://"+filepath.Join(root, "c.sock"), "pull", daemonRef).CombinedOutput()
	if err != nil {
		t.Fatalf("daemon registry policy pull: %v: %s", err, daemonOutput)
	}
	daemonImage, err := client.GetImage(namespaces.WithNamespace(ctx, "k8s.io"), daemonRef)
	if err != nil {
		t.Fatal(err)
	}
	daemonUnpacked, err := daemonImage.IsUnpacked(namespaces.WithNamespace(ctx, "k8s.io"), snapshotter)
	if err != nil || !daemonUnpacked || mirrorRequests.Load() <= beforeDaemon {
		t.Fatalf("daemon policy divergence: unpacked=%t snapshotter=%s mirror=%d err=%v", daemonUnpacked, snapshotter, mirrorRequests.Load()-beforeDaemon, err)
	}
	t.Logf("independent-daemon pull=success mirror=%d origin=%d snapshotter=%s unpacked=true", mirrorRequests.Load()-beforeDaemon, sourceRequests.Load(), snapshotter)
	denyRequests.Store(true)
	if _, err := pullAndUnpackImage(ctx, client, sourceHost+"/test/image:denied"); err == nil {
		t.Fatal("denied registry credentials must not report readiness")
	}
	if sourceRequests.Load() != 0 {
		t.Fatal("mirror-only runtime fixture contacted the source registry")
	}
}

func startRegistryTestRuntime(t *testing.T, root, config string) *containerd.Client {
	t.Helper()
	binary, err := exec.LookPath("containerd")
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "config.toml")
	if err = os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(root, "containerd.log")
	log, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "--config", configPath)
	cmd.Stdout, cmd.Stderr = log, log
	if err = cmd.Start(); err != nil {
		_ = log.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = log.Close()
		if t.Failed() {
			data, _ := os.ReadFile(logPath)
			t.Logf("isolated containerd log:\n%s", data)
		}
		if output := os.Getenv("IMAGE_FETCHER_RUNTIME_EVIDENCE"); output != "" {
			data, _ := os.ReadFile(logPath)
			if writeErr := os.WriteFile(filepath.Join(output, strings.ReplaceAll(t.Name(), "/", "-")+"-daemon.log"), data, 0600); writeErr != nil {
				t.Error(writeErr)
			}
		}
	})
	binDir := filepath.Join(root, "bin")
	if err = os.Mkdir(binDir, 0700); err != nil {
		t.Fatal(err)
	}
	shim := fmt.Sprintf("#!/bin/sh\nexec %q --config %q \"$@\"\n", binary, configPath)
	if err = os.WriteFile(filepath.Join(binDir, "containerd"), []byte(shim), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	client, err := containerd.New(filepath.Join(root, "c.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		if _, err := client.Version(ctx); err == nil {
			return client
		}
		select {
		case <-ctx.Done():
			t.Fatal("isolated containerd failed readiness")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func registryTestImage(t *testing.T) (map[string][]byte, []byte, digest.Digest) {
	return registryTestImagePlatform(t, runtime.GOARCH)
}

func registryTestImagePlatform(t *testing.T, architecture string) (map[string][]byte, []byte, digest.Digest) {
	t.Helper()
	var raw, compressed bytes.Buffer
	writer := tar.NewWriter(&raw)
	if err := writer.WriteHeader(&tar.Header{Name: "hello.txt", Mode: 0644, Size: 5}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	gzipWriter := gzip.NewWriter(&compressed)
	if _, err := gzipWriter.Write(raw.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	layer := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageLayerGzip, Digest: digest.FromBytes(compressed.Bytes()), Size: int64(compressed.Len()),
	}
	config, err := json.Marshal(ocispec.Image{
		Platform: ocispec.Platform{OS: "linux", Architecture: architecture},
		RootFS:   ocispec.RootFS{Type: "layers", DiffIDs: []digest.Digest{digest.FromBytes(raw.Bytes())}},
	})
	if err != nil {
		t.Fatal(err)
	}
	configDesc := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageConfig, Digest: digest.FromBytes(config), Size: int64(len(config))}
	manifest, err := json.Marshal(ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: ocispec.MediaTypeImageManifest,
		Config: configDesc, Layers: []ocispec.Descriptor{layer},
	})
	if err != nil {
		t.Fatal(err)
	}
	return map[string][]byte{configDesc.Digest.String(): config, layer.Digest.String(): compressed.Bytes()}, manifest, layer.Digest
}
