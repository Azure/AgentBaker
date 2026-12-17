package scenario

import (
	"strings"
	"testing"
)

func TestANCHotfixValidationCommand(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode bool
		arg  string
	}{
		{name: "strict", arg: "false"},
		{name: "pre-publication", mode: true, arg: "true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command := ancHotfixValidationCommand("echo script", tc.mode)
			if !strings.Contains(command, "-s -- "+tc.arg+" <<'ANC_HOTFIX_VALIDATION'") {
				t.Fatalf("incorrect mode argument in %q", command)
			}
		})
	}
}
