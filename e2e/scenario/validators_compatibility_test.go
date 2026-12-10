package scenario

import (
	"strings"
	"testing"

	"github.com/Azure/agentbaker/pkg/agent/datamodel"
	"github.com/stretchr/testify/require"
)

func TestParseFailedSystemdUnits(t *testing.T) {
	tests := []struct {
		name    string
		output  string
		want    []systemdUnit
		wantErr bool
	}{
		{
			name:   "legacy systemd",
			output: "  example.service loaded failed failed Example service\n",
			want:   []systemdUnit{{Name: "example.service"}},
		},
		{
			name: "multiple units including missing initrd unit",
			output: "initrd-core-tmpfiles-setup.service not-found failed failed initrd-core-tmpfiles-setup.service\n" +
				"run-cloud\\x2dinit-tmp-tmp123456.mount loaded failed failed Temporary mount\n",
			want: []systemdUnit{
				{Name: "initrd-core-tmpfiles-setup.service"},
				{Name: `run-cloud\x2dinit-tmp-tmp123456.mount`},
			},
		},
		{name: "no failed units", output: ""},
		{name: "blank lines", output: " \n\t\n"},
		{name: "unexpected header", output: "UNIT LOAD ACTIVE SUB DESCRIPTION\n", wantErr: true},
		{name: "truncated entry", output: "example.service loaded failed\n", wantErr: true},
		{name: "unexpected active state", output: "example.service loaded active running Example\n", wantErr: true},
	}
	for _, distro := range datamodel.AvailableUbuntu2004Distros {
		t.Run(string(distro), func(t *testing.T) {
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					units, err := parseFailedSystemdUnits(tt.output, distro)
					if tt.wantErr {
						require.Error(t, err)
						require.Nil(t, units)
					} else {
						require.NoError(t, err)
						require.Equal(t, tt.want, units)
					}
				})
			}
		})
	}
}

func TestParseFailedSystemdUnitsJSON(t *testing.T) {
	tests := []struct {
		name    string
		distro  datamodel.Distro
		output  string
		want    []systemdUnit
		wantErr bool
	}{
		{
			name:   "Ubuntu 22.04",
			distro: datamodel.AKSUbuntuContainerd2204Gen2,
			output: `[{"unit":"example.service","load":"loaded","active":"failed","sub":"failed"}]`,
			want:   []systemdUnit{{Name: "example.service"}},
		},
		{
			name:   "Ubuntu 24.04 CVM",
			distro: datamodel.AKSUbuntuContainerd2404CVMGen2,
			output: `[{"unit":"run-cloud\\x2dinit-tmp-tmp123456.mount"}]`,
			want:   []systemdUnit{{Name: `run-cloud\x2dinit-tmp-tmp123456.mount`}},
		},
		{
			name:   "Ubuntu 26.04 CVM with no failed units",
			distro: datamodel.AKSUbuntuMinimalContainerd2604CVMGen2,
			output: `[]`,
			want:   []systemdUnit{},
		},
		{
			name:   "Azure Linux",
			distro: datamodel.AKSAzureLinuxV3Gen2,
			output: `[{"unit":"example.service"}]`,
			want:   []systemdUnit{{Name: "example.service"}},
		},
		{
			name:    "malformed JSON",
			distro:  datamodel.AKSUbuntuContainerd2204Gen2,
			output:  `[{"unit":`,
			wantErr: true,
		},
		{
			name:    "newer image rejects legacy output",
			distro:  datamodel.AKSUbuntuContainerd2404CVMGen2,
			output:  "example.service loaded failed failed Example service\n",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			units, err := parseFailedSystemdUnits(tt.output, tt.distro)
			if tt.wantErr {
				require.Error(t, err)
				require.Nil(t, units)
			} else {
				require.NoError(t, err)
				require.Equal(t, tt.want, units)
			}
		})
	}
}

func TestFindKernelLogIssuesPanic(t *testing.T) {
	vblankWarning := `[   23.490776] ------------[ cut here ]------------
[   23.490784] [CRTC:36:crtc-0] vblank wait timed out
[   23.490787] WARNING: drivers/gpu/drm/drm_atomic_helper.c:1921 at drm_atomic_helper_wait_for_vblanks.part.0+0x232/0x250, CPU#1: kworker/1:1/45
[   23.493596] RIP: 0010:drm_atomic_helper_wait_for_vblanks.part.0+0x23a/0x250
[   23.494055] Call Trace:
[   23.496290]  drm_fb_helper_damage_work+0x2c/0x40
[   23.497210] ---[ end trace 0000000000000000 ]---`
	otherWarning := `[   30.000000] ------------[ cut here ]------------
[   30.000001] WARNING: fs/ext4/inode.c:100 at ext4_foo+0x1/0x2
[   30.000002] RIP: 0010:ext4_foo+0x1/0x2
[   30.000003] Call Trace:
[   30.000004] ---[ end trace 0000000000000000 ]---`
	tests := []struct {
		name    string
		message string
		want    string
	}{
		{"ramoops module load", "systemd[1]: Starting Load Kernel Module ramoops...", ""},
		{"ramoops initialization", "ramoops: using 0x100000 at 0x40000000", ""},
		{"kernel oops", "kernel: Oops: 0000 [#1] SMP", "kernel: Oops: 0000 [#1] SMP"},
		{"kernel oops mentioning ramoops", "kernel: Oops: fatal exception in ramoops", "kernel: Oops: fatal exception in ramoops"},
		{"kernel panic", "kernel: Kernel panic - not syncing: Fatal exception", "kernel: Kernel panic - not syncing: Fatal exception"},
		{"kernel bug", "kernel: BUG: unable to handle page fault", "kernel: BUG: unable to handle page fault"},
		{"call trace", "kernel: Call Trace:", "kernel: Call Trace:"},
		{"hyperv_drm vblank timeout warning", vblankWarning, ""},
		{"other warning after vblank timeout warning", vblankWarning + "\n" + otherWarning,
			"[   30.000002] RIP: 0010:ext4_foo+0x1/0x2\n[   30.000003] Call Trace:"},
		{"second call trace inside vblank timeout warning", strings.Replace(vblankWarning, "Call Trace:", "Call Trace:\n[   23.495000] Call Trace:", 1),
			"[   23.493596] RIP: 0010:drm_atomic_helper_wait_for_vblanks.part.0+0x23a/0x250\n[   23.494055] Call Trace:\n[   23.495000] Call Trace:"},
		{"panic logged inside vblank timeout warning", strings.Replace(vblankWarning, "Call Trace:", "Call Trace:\n[   23.495000] Kernel panic - not syncing: Fatal exception", 1),
			"[   23.495000] Kernel panic - not syncing: Fatal exception"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, findKernelLogIssues(tt.message+"\n", nil)["PANIC/CRASH"])
		})
	}
}
