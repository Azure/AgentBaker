package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testDigest = "quay.io/prometheus/node-exporter@sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type fakeRunner struct {
	calls []string
	fail  map[string]error // keyed by joined command prefix
}

func (f *fakeRunner) run(_ context.Context, name string, args ...string) ([]byte, error) {
	call := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, call)
	for prefix, err := range f.fail {
		if strings.HasPrefix(call, prefix) {
			return nil, err
		}
	}
	return nil, nil
}

func (f *fakeRunner) called(prefix string) bool {
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func newTestManager(t *testing.T, healthy *atomic.Bool) (*Manager, *fakeRunner) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if healthy.Load() {
			_, _ = w.Write([]byte("node_cpu_seconds_total 1\n"))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	root := t.TempDir()
	fr := &fakeRunner{fail: map[string]error{}}
	return &Manager{
		Root:              root,
		StateDir:          filepath.Join(root, "state"),
		Run:               fr.run,
		HTTP:              srv.Client(),
		HealthURL:         srv.URL,
		AllowedRegistries: []string{"quay.io"},
		HealthTimeout:     200 * time.Millisecond,
		HealthInterval:    10 * time.Millisecond,
	}, fr
}

func readConfig(t *testing.T, m *Manager) string {
	t.Helper()
	data, err := os.ReadFile(m.path(components["node-exporter"].ConfigPath))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writeBaseline(t *testing.T, m *Manager, content string) {
	t.Helper()
	if err := atomicWrite(m.path(components["node-exporter"].ConfigPath), []byte(content)); err != nil {
		t.Fatal(err)
	}
}

func TestApplyCommitsHealthyConfigAndRollbackRestoresBaseline(t *testing.T) {
	healthy := &atomic.Bool{}
	healthy.Store(true)
	m, fr := newTestManager(t, healthy)
	writeBaseline(t, m, "NODE_EXPORTER_EXTRA_ARGS=\n")

	cfg := "NODE_EXPORTER_EXTRA_ARGS=--collector.systemd\n"
	if err := m.Apply(context.Background(), Desired{Component: "node-exporter", Revision: "b", Config: cfg}); err != nil {
		t.Fatal(err)
	}
	if got := readConfig(t, m); got != cfg {
		t.Fatalf("config = %q, want %q", got, cfg)
	}
	if !fr.called("systemctl restart node-exporter.service") {
		t.Fatalf("host unit not restarted: %v", fr.calls)
	}
	st, _ := m.Status("node-exporter")
	if st.Applied.Revision != "b" || st.Previous.Revision != "baseline" || st.Pending != nil {
		t.Fatalf("unexpected state: %+v", st)
	}

	if err := m.Rollback(context.Background(), "node-exporter"); err != nil {
		t.Fatal(err)
	}
	if got := readConfig(t, m); got != "NODE_EXPORTER_EXTRA_ARGS=\n" {
		t.Fatalf("rollback config = %q", got)
	}
}

func TestApplyRollsBackWhenHealthCheckFails(t *testing.T) {
	healthy := &atomic.Bool{}
	m, fr := newTestManager(t, healthy)
	writeBaseline(t, m, "NODE_EXPORTER_EXTRA_ARGS=\n")
	// Unhealthy after the candidate restart, healthy again after recovery restart.
	restarts := 0
	inner := fr.run
	m.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if strings.Join(args, " ") == "restart node-exporter.service" {
			restarts++
			healthy.Store(restarts > 1)
		}
		return inner(ctx, name, args...)
	}

	err := m.Apply(context.Background(), Desired{Component: "node-exporter", Revision: "bad", Config: "NODE_EXPORTER_EXTRA_ARGS=--collector.systemd\n"})
	if err == nil || !strings.Contains(err.Error(), "rolled back to baseline") {
		t.Fatalf("err = %v, want rolled back", err)
	}
	if got := readConfig(t, m); got != "NODE_EXPORTER_EXTRA_ARGS=\n" {
		t.Fatalf("config not restored: %q", got)
	}
	st, _ := m.Status("node-exporter")
	if st.Applied.Revision != "baseline" || st.Pending != nil || st.LastError == "" {
		t.Fatalf("unexpected state: %+v", st)
	}
}

func TestApplyRejectsInvalidInputWithoutTouchingNode(t *testing.T) {
	healthy := &atomic.Bool{}
	healthy.Store(true)
	m, fr := newTestManager(t, healthy)
	writeBaseline(t, m, "NODE_EXPORTER_EXTRA_ARGS=\n")

	cases := []Desired{
		{Component: "node-exporter", Revision: "x", Config: "NODE_EXPORTER_EXTRA_ARGS=--web.listen-address=0.0.0.0:1\n"},
		{Component: "node-exporter", Revision: "x", Config: "LD_PRELOAD=/tmp/evil.so\n"},
		{Component: "node-exporter", Revision: "x", Config: "", Image: "quay.io/prometheus/node-exporter:latest"},
		{Component: "node-exporter", Revision: "x", Config: "", Image: strings.Replace(testDigest, "quay.io", "evil.example", 1)},
		{Component: "unknown", Revision: "x"},
	}
	for _, d := range cases {
		if err := m.Apply(context.Background(), d); err == nil {
			t.Errorf("expected rejection for %+v", d)
		}
	}
	if len(fr.calls) != 0 {
		t.Fatalf("rejected input ran commands: %v", fr.calls)
	}
	if got := readConfig(t, m); got != "NODE_EXPORTER_EXTRA_ARGS=\n" {
		t.Fatalf("config modified: %q", got)
	}
}

func TestRecoverRestoresInterruptedTransaction(t *testing.T) {
	healthy := &atomic.Bool{}
	healthy.Store(true)
	m, _ := newTestManager(t, healthy)
	comp := components["node-exporter"]
	writeBaseline(t, m, "NODE_EXPORTER_EXTRA_ARGS=--collector.half-written\n")
	from := Revision{Revision: "a", Config: "NODE_EXPORTER_EXTRA_ARGS=\n"}
	st := &State{Applied: &from, Pending: &Pending{From: from, To: Revision{Revision: "b"}}}
	if err := m.save(comp, st); err != nil {
		t.Fatal(err)
	}

	if err := m.Recover(context.Background(), "node-exporter"); err != nil {
		t.Fatal(err)
	}
	if got := readConfig(t, m); got != from.Config {
		t.Fatalf("config = %q, want %q", got, from.Config)
	}
	got, _ := m.Status("node-exporter")
	if got.Pending != nil || got.Applied.Revision != "a" {
		t.Fatalf("unexpected state: %+v", got)
	}
}

func TestApplyContainerImageSwitchesOwnershipAndPullFailureIsSafe(t *testing.T) {
	healthy := &atomic.Bool{}
	healthy.Store(true)
	m, fr := newTestManager(t, healthy)
	writeBaseline(t, m, "NODE_EXPORTER_EXTRA_ARGS=\n")
	comp := components["node-exporter"]

	fr.fail["ctr"] = errors.New("registry unreachable")
	if err := m.Apply(context.Background(), Desired{Component: "node-exporter", Revision: "c1", Config: "NODE_EXPORTER_EXTRA_ARGS=\n", Image: testDigest}); err == nil {
		t.Fatal("expected pull failure")
	}
	if fr.called("systemctl") {
		t.Fatalf("pull failure touched services: %v", fr.calls)
	}

	delete(fr.fail, "ctr")
	if err := m.Apply(context.Background(), Desired{Component: "node-exporter", Revision: "c1", Config: "NODE_EXPORTER_EXTRA_ARGS=\n", Image: testDigest}); err != nil {
		t.Fatal(err)
	}
	env, err := os.ReadFile(m.path(comp.ContainerEnvPath))
	if err != nil || string(env) != "IMAGE="+testDigest+"\n" {
		t.Fatalf("container env = %q, %v", env, err)
	}
	for _, want := range []string{
		"ctr -n aks-node-service images pull",
		"systemctl disable --now node-exporter-restart.path node-exporter.service",
		"systemctl reset-failed aks-node-service-node-exporter.service",
		"systemctl restart aks-node-service-node-exporter.service",
	} {
		if !fr.called(want) {
			t.Errorf("missing call %q in %v", want, fr.calls)
		}
	}
}
