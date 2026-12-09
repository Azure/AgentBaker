package scenario

import (
	"strings"
	"testing"
)

func TestANCHotfixValidationCommand(t *testing.T) {
	for _, tt := range []struct {
		name string
		mode bool
		arg  string
	}{
		{name: "strict", arg: "false"},
		{name: "pre-publication", mode: true, arg: "true"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			command := ancHotfixValidationCommand("echo script", tt.mode)
			if !strings.Contains(command, "-s -- "+tt.arg+" <<'ANC_HOTFIX_VALIDATION'") {
				t.Fatalf("mode not passed as an argument: %q", command)
			}
		})
	}
}
