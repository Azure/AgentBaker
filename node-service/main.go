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
	component := fs.String("component", "node-problem-detector", "component name")
	stateDir := fs.String("state-dir", "/var/lib/aks-node-service", "state directory")
	timeout := fs.Duration("health-timeout", 90*time.Second, "health check deadline per activation")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	m := &Manager{
		StateDir:       *stateDir,
		Run:            execRunner,
		HTTP:           &http.Client{Timeout: 5 * time.Second},
		HealthTimeout:  *timeout,
		HealthInterval: 2 * time.Second,
		Log:            os.Stderr,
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
