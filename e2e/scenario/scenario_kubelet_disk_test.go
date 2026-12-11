package scenario

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWaitForKubeletAfterRebootScriptRequiresStableKubelet(t *testing.T) {
	// Each line is "<systemctl is-active state> <kubelet MainPID>" for one check.
	tests := []struct {
		name     string
		states   string
		wantExit int
	}{
		{
			name:     "kubelet exits after a short active period then recovers",
			states:   "active 1\nactivating 0\n" + strings.Repeat("active 2\n", 5),
			wantExit: 0,
		},
		{
			name:     "kubelet restarts repeatedly",
			states:   strings.Repeat("active 1\nactivating 0\n", 30),
			wantExit: 1,
		},
		{
			name:     "every check sees a new kubelet process",
			states:   strings.Repeat("active 1\nactive 2\n", 30),
			wantExit: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			statesFile := filepath.Join(dir, "states")
			require.NoError(t, os.WriteFile(statesFile, []byte(tt.states), 0o600))
			fakeSystemctl := `#!/bin/sh
case "$1" in
is-active)
    set -- $(head -n 1 "$STATES_FILE")
    sed -i.bak 1d "$STATES_FILE"
    echo "$2" >"$STATES_FILE.pid"
    [ "$1" = "active" ]
    ;;
show) cat "$STATES_FILE.pid" ;;
esac
`
			require.NoError(t, os.WriteFile(filepath.Join(dir, "systemctl"), []byte(fakeSystemctl), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "sleep"), []byte("#!/bin/sh\n"), 0o700))

			cmd := exec.Command("bash", "-c", waitForKubeletAfterRebootScript)
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "STATES_FILE="+statesFile)
			out, err := cmd.CombinedOutput()

			exitCode := 0
			if err != nil {
				var exitErr *exec.ExitError
				require.ErrorAs(t, err, &exitErr, string(out))
				exitCode = exitErr.ExitCode()
			}
			require.Equal(t, tt.wantExit, exitCode, string(out))
			remaining, err := os.ReadFile(statesFile)
			require.NoError(t, err)
			require.Empty(t, strings.TrimSpace(string(remaining)), "script must check kubelet until it is stable")
		})
	}
}
