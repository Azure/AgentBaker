package scenario

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWindowsPISCustomizationVersion(t *testing.T) {
	for _, tc := range []struct {
		name     string
		versions []string
		want     string
	}{
		{"newest compatible patch", []string{"v1.33.9", "v1.34.11", "1.33.13", "v1.33.13", "v1.33.14-rc.1", "invalid"}, "1.33.13"},
		{"only bake version", []string{"v1.33.1"}, ""},
		{"older patches and other minors", []string{"v1.33.0", "v1.32.12", "v1.34.11"}, ""},
		{"empty cache metadata", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			version, err := windowsPISCustomizationVersion(tc.versions)
			if tc.want == "" {
				require.ErrorContains(t, err, "requires a cached Kubernetes 1.33 patch newer")
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, version)
		})
	}
}
