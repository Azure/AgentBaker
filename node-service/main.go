// Command aks-node-service is a proof of concept for node-local component
// lifecycle management. See README.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

const usage = `usage: aks-node-service <command> [flags]

commands:
  apply    -f desired.json   stage, validate, activate and health-check a revision
  rollback -component NAME   re-apply the previously committed revision
  recover  -component NAME   resolve an interrupted transaction (run at boot)
  status   -component NAME   print managed state as JSON
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return errors.New("missing command")
	}
	cmd := args[0]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	file := fs.String("f", "", "desired state JSON file (apply)")
	component := fs.String("component", "node-exporter", "component name")
	stateDir := fs.String("state-dir", "/var/lib/aks-node-service", "state directory")
	nodeIP := fs.String("node-ip", "", "node IP for health checks (default: first address from hostname -I)")
	registries := fs.String("allowed-registries", "mcr.microsoft.com", "comma-separated registries allowed for images (POC only; production policy is platform-owned)")
	timeout := fs.Duration("health-timeout", 60*time.Second, "health check deadline per activation")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	m := &Manager{
		StateDir:          *stateDir,
		Run:               execRunner,
		HTTP:              &http.Client{Timeout: 5 * time.Second},
		NodeIP:            *nodeIP,
		AllowedRegistries: strings.Split(*registries, ","),
		HealthTimeout:     *timeout,
		HealthInterval:    2 * time.Second,
		Log:               os.Stderr,
	}
	if m.NodeIP == "" {
		out, err := exec.Command("hostname", "-I").Output()
		if fields := strings.Fields(string(out)); err == nil && len(fields) > 0 {
			m.NodeIP = fields[0]
		} else {
			m.NodeIP = "127.0.0.1"
		}
	}
	ctx := context.Background()

	switch cmd {
	case "apply":
		if *file == "" {
			return errors.New("apply requires -f desired.json")
		}
		data, err := os.ReadFile(*file)
		if err != nil {
			return err
		}
		var d Desired
		dec := json.NewDecoder(strings.NewReader(string(data)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&d); err != nil {
			return fmt.Errorf("parse %s: %w", *file, err)
		}
		return m.Apply(ctx, d)
	case "rollback":
		return m.Rollback(ctx, *component)
	case "recover":
		return m.Recover(ctx, *component)
	case "status":
		st, err := m.Status(*component)
		if err != nil {
			return err
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(st)
	default:
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("unknown command %q", cmd)
	}
}
