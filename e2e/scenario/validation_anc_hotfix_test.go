package scenario

import (
	"strings"
	"testing"
)

func TestANCHotfixValidationCommand(t *testing.T) {
	for _, tt := range []struct {
		name      string
		candidate string
		wantError bool
	}{
		{name: "strict"},
		{name: "candidate", candidate: "202612.08.1"},
		{name: "malformed", candidate: "202612.8.1", wantError: true},
		{name: "shell injection", candidate: "202612.08.1'; touch /tmp/injected; '", wantError: true},
		{name: "newline", candidate: "202612.08.1\n", wantError: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			command, err := ancHotfixValidationCommand("echo script", tt.candidate)
			if (err != nil) != tt.wantError {
				t.Fatalf("error = %v, wantError = %v", err, tt.wantError)
			}
			if !tt.wantError && !strings.Contains(command, "-s -- '"+tt.candidate+"' <<'ANC_HOTFIX_VALIDATION'") {
				t.Fatalf("candidate not safely passed as an argument: %q", command)
			}
		})
	}
}
