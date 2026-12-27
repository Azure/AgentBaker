package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const containerdNamespace = "aks-node-service"

// Desired is the fleet-supplied desired state for one component.
type Desired struct {
	Component string `json:"component"`
	Revision  string `json:"revision"`
	Config    string `json:"config"`
	// Image is empty for the host service; otherwise a digest-pinned OCI reference.
	Image string `json:"image,omitempty"`
}

// Revision is an immutable config/image tuple that can be activated or restored.
type Revision struct {
	Revision     string `json:"revision"`
	Config       string `json:"config"`
	ConfigAbsent bool   `json:"configAbsent,omitempty"`
	Image        string `json:"image,omitempty"`
}

type Pending struct {
	From    Revision  `json:"from"`
	To      Revision  `json:"to"`
	Started time.Time `json:"started"`
}

type Event struct {
	Time     time.Time `json:"time"`
	Revision string    `json:"revision"`
	Outcome  string    `json:"outcome"`
	Detail   string    `json:"detail,omitempty"`
}

type State struct {
	Applied   *Revision `json:"applied,omitempty"`
	Previous  *Revision `json:"previous,omitempty"`
	Pending   *Pending  `json:"pending,omitempty"`
	LastError string    `json:"lastError,omitempty"`
	History   []Event   `json:"history,omitempty"`
}

type Runner func(ctx context.Context, name string, args ...string) ([]byte, error)

type Manager struct {
	Root              string // filesystem prefix for managed files; "" in production, a temp dir in tests
	StateDir          string
	Run               Runner
	HTTP              *http.Client
	NodeIP            string
	HealthURL         string // overrides the URL derived from NodeIP
	AllowedRegistries []string
	HealthTimeout     time.Duration
	HealthInterval    time.Duration
	Log               io.Writer
}

func execRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func (m *Manager) logf(format string, args ...any) {
	if m.Log != nil {
		fmt.Fprintf(m.Log, format+"\n", args...)
	}
}

func lookup(name string) (Component, error) {
	c, ok := components[name]
	if !ok {
		return Component{}, fmt.Errorf("component %q is not registered", name)
	}
	return c, nil
}

// Apply runs one stage -> validate -> activate -> health -> commit/recover transaction.
func (m *Manager) Apply(ctx context.Context, d Desired) error {
	comp, err := lookup(d.Component)
	if err != nil {
		return err
	}
	if !revisionRe.MatchString(d.Revision) {
		return fmt.Errorf("invalid revision %q", d.Revision)
	}
	if err := comp.ValidateConfig(d.Config); err != nil {
		return fmt.Errorf("config rejected, active configuration untouched: %w", err)
	}
	if d.Image != "" {
		if err := validateImage(d.Image, m.AllowedRegistries); err != nil {
			return fmt.Errorf("image rejected, active configuration untouched: %w", err)
		}
	}
	return m.withState(comp, func(st *State) error {
		if err := m.prepare(ctx, comp, st); err != nil {
			return err
		}
		to := Revision{Revision: d.Revision, Config: d.Config, Image: d.Image}
		if *st.Applied == to {
			m.logf("%s: revision %s already applied", comp.Name, to.Revision)
			return nil
		}
		return m.transition(ctx, comp, st, to)
	})
}

// Rollback re-applies the previously committed revision through the same transaction.
func (m *Manager) Rollback(ctx context.Context, name string) error {
	comp, err := lookup(name)
	if err != nil {
		return err
	}
	return m.withState(comp, func(st *State) error {
		if err := m.prepare(ctx, comp, st); err != nil {
			return err
		}
		if st.Previous == nil {
			return errors.New("no previous revision to roll back to")
		}
		return m.transition(ctx, comp, st, *st.Previous)
	})
}

// Recover resolves a transaction interrupted by a crash or reboot.
func (m *Manager) Recover(ctx context.Context, name string) error {
	comp, err := lookup(name)
	if err != nil {
		return err
	}
	return m.withState(comp, func(st *State) error { return m.prepare(ctx, comp, st) })
}

func (m *Manager) Status(name string) (*State, error) {
	comp, err := lookup(name)
	if err != nil {
		return nil, err
	}
	return m.load(comp)
}

// prepare recovers any interrupted transaction and snapshots the VHD baseline on first use.
func (m *Manager) prepare(ctx context.Context, comp Component, st *State) error {
	if st.Pending != nil {
		p := st.Pending
		m.logf("%s: found interrupted transaction %s -> %s; restoring %s", comp.Name, p.From.Revision, p.To.Revision, p.From.Revision)
		if err := m.activate(ctx, comp, p.From); err != nil {
			st.LastError = fmt.Sprintf("crash recovery to %s failed: %v", p.From.Revision, err)
			m.record(st, p.From.Revision, "recovery-failed", err.Error())
			return m.saveErr(comp, st, errors.New(st.LastError))
		}
		st.Applied, st.Pending = &p.From, nil
		m.record(st, p.From.Revision, "recovered", "interrupted update to "+p.To.Revision)
		if err := m.save(comp, st); err != nil {
			return err
		}
	}
	if st.Applied == nil {
		base, err := m.baseline(comp)
		if err != nil {
			return err
		}
		st.Applied = &base
		m.record(st, base.Revision, "baseline", "captured existing configuration")
		return m.save(comp, st)
	}
	return nil
}

func (m *Manager) transition(ctx context.Context, comp Component, st *State, to Revision) error {
	if to.Image != "" {
		m.logf("%s: pulling %s", comp.Name, to.Image)
		if _, err := m.Run(ctx, "ctr", "-n", containerdNamespace, "images", "pull",
			"--platform", "linux/"+runtime.GOARCH, to.Image); err != nil {
			return fmt.Errorf("image pull failed, active configuration untouched: %w", err)
		}
	}
	from := *st.Applied
	st.Pending = &Pending{From: from, To: to, Started: time.Now().UTC()}
	if err := m.save(comp, st); err != nil {
		return err
	}
	m.logf("%s: activating %s (from %s)", comp.Name, to.Revision, from.Revision)
	if err := m.activate(ctx, comp, to); err != nil {
		m.logf("%s: %s failed: %v; restoring %s", comp.Name, to.Revision, err, from.Revision)
		st.Pending = nil
		if rerr := m.activate(ctx, comp, from); rerr != nil {
			st.LastError = fmt.Sprintf("update to %s failed (%v) and recovery to %s failed (%v)", to.Revision, err, from.Revision, rerr)
			m.record(st, to.Revision, "recovery-failed", st.LastError)
			return m.saveErr(comp, st, errors.New(st.LastError))
		}
		st.LastError = fmt.Sprintf("update to %s failed and was rolled back to %s: %v", to.Revision, from.Revision, err)
		m.record(st, to.Revision, "rolled-back", err.Error())
		return m.saveErr(comp, st, errors.New(st.LastError))
	}
	st.Previous, st.Applied, st.Pending, st.LastError = &from, &to, nil, ""
	m.record(st, to.Revision, "applied", "")
	m.logf("%s: %s applied and healthy", comp.Name, to.Revision)
	return m.save(comp, st)
}

func (m *Manager) activate(ctx context.Context, comp Component, rev Revision) error {
	if rev.ConfigAbsent {
		if err := os.Remove(m.path(comp.ConfigPath)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else if err := atomicWrite(m.path(comp.ConfigPath), []byte(rev.Config)); err != nil {
		return err
	}
	unit := comp.HostUnit
	if rev.Image == "" {
		// Ignore failure: the container unit may not be installed on this node.
		_, _ = m.Run(ctx, "systemctl", "disable", "--now", comp.ContainerUnit)
		if _, err := m.Run(ctx, "systemctl", append([]string{"enable"}, append([]string{comp.HostUnit}, comp.HostAuxUnits...)...)...); err != nil {
			return err
		}
		for _, aux := range comp.HostAuxUnits {
			if _, err := m.Run(ctx, "systemctl", "start", aux); err != nil {
				return err
			}
		}
	} else {
		if err := atomicWrite(m.path(comp.ContainerEnvPath), []byte("IMAGE="+rev.Image+"\n")); err != nil {
			return err
		}
		// Only one instance may own the metrics endpoint: stop the host service first.
		if _, err := m.Run(ctx, "systemctl", append([]string{"disable", "--now"}, append(comp.HostAuxUnits, comp.HostUnit)...)...); err != nil {
			return err
		}
		if _, err := m.Run(ctx, "systemctl", "enable", comp.ContainerUnit); err != nil {
			return err
		}
		unit = comp.ContainerUnit
	}
	// Deliberate restarts (candidate, then restore) must not trip systemd's start
	// rate limit, or a rollback would leave the service down with start-limit-hit.
	_, _ = m.Run(ctx, "systemctl", "reset-failed", unit)
	if _, err := m.Run(ctx, "systemctl", "restart", unit); err != nil {
		return err
	}
	return m.waitHealthy(ctx, comp, unit)
}

func (m *Manager) waitHealthy(ctx context.Context, comp Component, unit string) error {
	url := m.HealthURL
	if url == "" {
		url = "http://" + net.JoinHostPort(m.NodeIP, strconv.Itoa(comp.HealthPort)) + comp.HealthPath
	}
	ctx, cancel := context.WithTimeout(ctx, m.HealthTimeout)
	defer cancel()
	var last error
	for {
		if _, err := m.Run(ctx, "systemctl", "is-active", "--quiet", unit); err != nil {
			last = fmt.Errorf("%s is not active", unit)
		} else if last = m.probe(ctx, url, comp.HealthContains); last == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("health check failed after %s: %w", m.HealthTimeout, last)
		case <-time.After(m.HealthInterval):
		}
	}
}

func (m *Manager) probe(ctx context.Context, url, contains string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := m.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s returned %d", url, resp.StatusCode)
	}
	if !strings.Contains(string(body), contains) {
		return fmt.Errorf("GET %s did not return %q metrics", url, contains)
	}
	return nil
}

func (m *Manager) baseline(comp Component) (Revision, error) {
	data, err := os.ReadFile(m.path(comp.ConfigPath))
	if errors.Is(err, os.ErrNotExist) {
		return Revision{Revision: "baseline", ConfigAbsent: true}, nil
	}
	if err != nil {
		return Revision{}, err
	}
	return Revision{Revision: "baseline", Config: string(data)}, nil
}

func (m *Manager) record(st *State, rev, outcome, detail string) {
	st.History = append(st.History, Event{Time: time.Now().UTC(), Revision: rev, Outcome: outcome, Detail: detail})
	if n := len(st.History); n > 20 {
		st.History = st.History[n-20:]
	}
}

func (m *Manager) path(p string) string { return filepath.Join(m.Root, p) }

func (m *Manager) statePath(comp Component) string {
	return filepath.Join(m.StateDir, comp.Name, "state.json")
}

// withState serializes operations per component with an exclusive file lock.
func (m *Manager) withState(comp Component, fn func(*State) error) error {
	dir := filepath.Dir(m.statePath(comp))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	st, err := m.load(comp)
	if err != nil {
		return err
	}
	return fn(st)
}

func (m *Manager) load(comp Component) (*State, error) {
	data, err := os.ReadFile(m.statePath(comp))
	if errors.Is(err, os.ErrNotExist) {
		return &State{}, nil
	}
	if err != nil {
		return nil, err
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("corrupt state %s: %w", m.statePath(comp), err)
	}
	return &st, nil
}

func (m *Manager) save(comp Component, st *State) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(m.statePath(comp), data)
}

func (m *Manager) saveErr(comp Component, st *State, err error) error {
	if serr := m.save(comp, st); serr != nil {
		return errors.Join(err, serr)
	}
	return err
}

func atomicWrite(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
