package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
)

// Component is a platform-authorized registration. Desired state can only choose
// a revision and configuration values; it cannot supply units, commands or paths.
type Component struct {
	Name string
	Unit string
	// OwnerMarker must exist before the manager acts, so nodes whose component is
	// owned by something else (e.g. the AKS VM extension) are never touched.
	OwnerMarker    string
	ConfigPath     string
	HealthURL      string
	HealthContains string
	ValidateConfig func(string) error
}

var components = map[string]Component{
	"node-problem-detector": {
		Name:           "node-problem-detector",
		Unit:           "node-problem-detector.service",
		OwnerMarker:    "/etc/node-problem-detector.d/skip_vhd_npd",
		ConfigPath:     "/etc/node-problem-detector.d/public-settings.json",
		HealthURL:      "http://127.0.0.1:20256/healthz",
		HealthContains: "ok",
		ValidateConfig: validateNPDPublicSettings,
	},
}

var revisionRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// npdToggles are the public-settings.json keys read by node-problem-detector-startup.sh
// (node-problem-detector-aks-config package). All are booleans.
var npdToggles = map[string]bool{
	"npd-validate-in-prod": true,
}

func validateNPDPublicSettings(content string) error {
	dec := json.NewDecoder(bytes.NewReader([]byte(content)))
	dec.UseNumber()
	var settings map[string]any
	if err := dec.Decode(&settings); err != nil {
		return fmt.Errorf("public settings must be a JSON object: %w", err)
	}
	if dec.More() {
		return fmt.Errorf("public settings must be a single JSON object")
	}
	if settings == nil {
		return fmt.Errorf("public settings must be a JSON object, not null")
	}
	keys := make([]string, 0, len(settings))
	for k := range settings {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !npdToggles[k] {
			return fmt.Errorf("key %q is not an allowed node-problem-detector setting", k)
		}
		if _, ok := settings[k].(bool); !ok {
			return fmt.Errorf("key %q must be a boolean", k)
		}
	}
	return nil
}
