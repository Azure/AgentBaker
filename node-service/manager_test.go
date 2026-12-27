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

const (
	npd      = "node-problem-detector"
	settings = `{"npd-validate-in-prod": false}` + "\n"
)

type fakeRunner struct {
	calls []string
}

func (f *fakeRunner) run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, strings.Join(append([]string{name}, args...), " "))
	return nil, nil
}

func newTestManager(t *testing.T, healthy *atomic.Bool) (*Manager, *fakeRunner) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if healthy.Load() {
			_, _ = w.Write([]byte("ok"))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	root := t.TempDir()
	fr := &fakeRunner{}
	m := &Manager{
		Root:           root,
		StateDir:       filepath.Join(root, "state"),
		Run:            fr.run,
		HTTP:           srv.Client(),
		HealthURL:      srv.URL,
		HealthTimeout:  200 * time.Millisecond,
		HealthInterval: 10 * time.Millisecond,
	}
	if err := atomicWrite(m.path(components[npd].OwnerMarker), nil); err != nil {
		t.Fatal(err)
	}
	return m, fr
}

func configPath(m *Manager) string { return m.path(components[npd].ConfigPath) }

func readConfig(t *testing.T, m *Manager) (string, bool) {
	t.Helper()
	data, err := os.ReadFile(configPath(m))
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data), true
}

func TestApplyCommitsHealthyConfigAndRollbackRestoresAbsentBaseline(t *testing.T) {
	healthy := &atomic.Bool{}
	healthy.Store(true)
	m, fr := newTestManager(t, healthy)

	if err := m.Apply(context.Background(), Desired{Component: npd, Revision: "b", Config: settings}); err != nil {
		t.Fatal(err)
	}
	if got, _ := readConfig(t, m); got != settings {
		t.Fatalf("config = %q, want %q", got, settings)
	}
	want := []string{"systemctl reset-failed node-problem-detector.service", "systemctl restart node-problem-detector.service"}
	if len(fr.calls) < 2 || strings.Join(fr.calls[:2], "|") != strings.Join(want, "|") {
		t.Fatalf("calls = %v, want %v (start-limit reset before restart)", fr.calls, want)
	}
	st, _ := m.Status(npd)
	if st.Applied.Revision != "b" || !st.Previous.ConfigAbsent || st.Pending != nil {
		t.Fatalf("unexpected state: %+v", st)
	}

	if err := m.Rollback(context.Background(), npd); err != nil {
		t.Fatal(err)
	}
	if _, exists := readConfig(t, m); exists {
		t.Fatal("rollback to baseline should remove public-settings.json")
	}
}

func TestApplyRollsBackWhenHealthCheckFails(t *testing.T) {
	healthy := &atomic.Bool{}
	m, fr := newTestManager(t, healthy)
	// Unhealthy after the candidate restart, healthy again after the recovery restart.
	restarts := 0
	inner := fr.run
	m.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if strings.Join(args, " ") == "restart node-problem-detector.service" {
			restarts++
			healthy.Store(restarts > 1)
		}
		return inner(ctx, name, args...)
	}

	err := m.Apply(context.Background(), Desired{Component: npd, Revision: "bad", Config: settings})
	if err == nil || !strings.Contains(err.Error(), "rolled back to baseline") {
		t.Fatalf("err = %v, want rolled back", err)
	}
	if _, exists := readConfig(t, m); exists {
		t.Fatal("absent baseline not restored")
	}
	st, _ := m.Status(npd)
	if st.Applied.Revision != "baseline" || st.Pending != nil || st.LastError == "" {
		t.Fatalf("unexpected state: %+v", st)
	}
}

func TestApplyRejectsInvalidInputWithoutTouchingNode(t *testing.T) {
	healthy := &atomic.Bool{}
	healthy.Store(true)
	m, fr := newTestManager(t, healthy)

	cases := []Desired{
		{Component: npd, Revision: "x", Config: `{"unknown-toggle": true}`},
		{Component: npd, Revision: "x", Config: `{"npd-validate-in-prod": "true"}`},
		{Component: npd, Revision: "x", Config: `not json`},
		{Component: npd, Revision: "x", Config: `null`},
		{Component: npd, Revision: "x", Config: `{} {}`},
		{Component: npd, Revision: "../x", Config: settings},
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
	if _, exists := readConfig(t, m); exists {
		t.Fatal("config written for rejected input")
	}
}

func TestUnownedNodeIsNeverTouched(t *testing.T) {
	healthy := &atomic.Bool{}
	healthy.Store(true)
	m, fr := newTestManager(t, healthy)
	if err := os.Remove(m.path(components[npd].OwnerMarker)); err != nil {
		t.Fatal(err)
	}

	if err := m.Apply(context.Background(), Desired{Component: npd, Revision: "b", Config: settings}); err == nil {
		t.Fatal("apply on extension-managed node should fail")
	}
	if err := m.Recover(context.Background(), npd); err != nil {
		t.Fatalf("recover on unowned node should be a no-op: %v", err)
	}
	if len(fr.calls) != 0 {
		t.Fatalf("unowned node ran commands: %v", fr.calls)
	}
	if _, err := os.Stat(m.StateDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unowned node got state: %v", err)
	}
}

func TestRecoverRestoresInterruptedTransaction(t *testing.T) {
	healthy := &atomic.Bool{}
	healthy.Store(true)
	m, _ := newTestManager(t, healthy)
	comp := components[npd]
	if err := atomicWrite(configPath(m), []byte(`{"npd-validate-in-prod": true}`)); err != nil {
		t.Fatal(err)
	}
	from := Revision{Revision: "a", Config: settings}
	st := &State{Applied: &from, Pending: &Pending{From: from, To: Revision{Revision: "b"}}}
	if err := m.save(comp, st); err != nil {
		t.Fatal(err)
	}

	if err := m.Recover(context.Background(), npd); err != nil {
		t.Fatal(err)
	}
	if got, _ := readConfig(t, m); got != from.Config {
		t.Fatalf("config = %q, want %q", got, from.Config)
	}
	got, _ := m.Status(npd)
	if got.Pending != nil || got.Applied.Revision != "a" {
		t.Fatalf("unexpected state: %+v", got)
	}
}
