version = 3
oom_score = -999{{if getHasDataDir .KubeletConfig}}
root = "{{.KubeletConfig.GetContainerDataDir}}"{{- else}}
root = "/var/lib/containerd"{{- end}}
{{- template "containerd-v2-defaults" . }}
{{- if .GetIsKata }}
[plugins."io.containerd.snapshotter.v1.erofs"]
  default_size = "10G"
  enable_fsverity = false
  ovl_mount_options = []

[plugins."io.containerd.service.v1.diff-service"]
  default = ["erofs", "walking"]

[plugins."io.containerd.differ.v1.erofs"]
  mkfs_options = ["-T0", "--mkfs-time", "--sort=none"]
  enable_tar_index = false
{{- else}}
[plugins."io.containerd.snapshotter.v1.erofs"]
  root_path = ""
  ovl_mount_options = []
  enable_fsverity = false
  set_immutable = false
  default_size = ""
  dmverity_mode = ""

[plugins."io.containerd.service.v1.diff-service"]
  default = ["walking"]
  sync_fs = false

[plugins."io.containerd.differ.v1.erofs"]
  mkfs_options = []
  enable_tar_index = false
  enable_dmverity = false
{{- end}}
[plugins."io.containerd.cri.v1.images"]
  discard_unpacked_layers = false
  max_concurrent_downloads = 3
  concurrent_layer_fetch_buffer = 0
  stats_collect_period = 10
  use_local_image_pull = false
  image_pull_with_sync_fs = {{ .GetContainerdConfig.GetImagePullWithSyncFs }}
{{- $imagePullProgressTimeout := "5m0s" }}
{{- with .GetContainerdConfig }}
  {{- if ne .ImagePullProgressTimeout nil }}
    {{- $imagePullProgressTimeout = .GetImagePullProgressTimeout }}
  {{- end }}
{{- end }}
  image_pull_progress_timeout = "{{ $imagePullProgressTimeout }}"
{{- if .GetEnableArtifactStreaming }}
  snapshotter = "overlaybd"
  disable_snapshot_annotations = false
{{- else}}
  snapshotter = "overlayfs"
  disable_snapshot_annotations = true
{{- end}}
  [plugins."io.containerd.cri.v1.images".image_decryption]
    key_model = "node"
  [plugins."io.containerd.cri.v1.images".pinned_images]
    sandbox = "{{ .KubeBinaryConfig.GetPodInfraContainerImageUrl }}"
  {{- if isKubernetesVersionGe .GetKubernetesVersion "1.22.0"}}
  [plugins."io.containerd.cri.v1.images".registry]
    config_path = "/etc/containerd/certs.d"
  {{- end}}
  [plugins."io.containerd.cri.v1.images".registry.headers]
    X-Meta-Source-Client = ["azure/aks"]
[plugins."io.containerd.cri.v1.runtime".containerd]
    ignore_blockio_not_enabled_errors = false
    ignore_rdt_not_enabled_errors = false
    {{- if getEnableNvidia . }}
    default_runtime_name = "nvidia-container-runtime"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.nvidia-container-runtime]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.nvidia-container-runtime.options]
      BinaryName = "/usr/bin/nvidia-container-runtime"
      SystemdCgroup = true
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.untrusted]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.untrusted.options]
      BinaryName = "/usr/bin/nvidia-container-runtime"
    {{- else}}
    default_runtime_name = "runc"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.runc]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.runc.options]
      BinaryName = "/usr/bin/runc"
      SystemdCgroup = true
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.untrusted]
      runtime_type = "io.containerd.runc.v2"
    [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.untrusted.options]
      BinaryName = "/usr/bin/runc"
    {{- end}}
  [plugins."io.containerd.cri.v1.runtime".cni]
    bin_dirs = ["/opt/cni/bin"]
    conf_dir = "/etc/cni/net.d"
    max_conf_num = 1
    setup_serially = false
    ip_pref = ""
    use_internal_loopback = false
  {{- if getEnsureNoDupePromiscuousBridge .GetNetworkConfig }}
    conf_template = "/etc/containerd/kubenet_template.conf"
  {{- else}}
    conf_template = ""
  {{- end}}
{{- template "containerd-v2-transferConfig" . }}
[metrics]
  address = "0.0.0.0:10257"
  grpc_histogram = false
{{- if .GetEnableArtifactStreaming }}
[proxy_plugins]
  [proxy_plugins.overlaybd]
    type = "snapshot"
    address = "/run/overlaybd-snapshotter/overlaybd.sock"
{{- end}}
{{- if .GetIsKata }}
[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata]
  runtime_type = "io.containerd.kata.v2"
  privileged_without_host_devices = true
  snapshotter = "overlayfs"
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata.options]
    ConfigPath = "/usr/share/defaults/kata-containers/configuration.toml"
[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata-v2]
  runtime_path = "/usr/local/bin/containerd-shim-kata-v2-rs"
  runtime_type = "io.containerd.kata.v2"
  privileged_without_host_devices = true
  pod_annotations = ["io.katacontainers.snapshot-name"]
  snapshotter = "erofs"
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata-v2.options]
    ConfigPath = "/usr/share/defaults/kata-containers/configuration-clh-azure-runtime-rs-v2.toml"
[proxy_plugins]
  [proxy_plugins.tardev]
    type = "snapshot"
    address = "/run/containerd/tardev-snapshotter.sock"
[plugins."io.containerd.cri.v1.runtime".containerd.runtimes.kata-cc]
  snapshotter = "tardev"
  runtime_type = "io.containerd.kata-cc.v2"
  privileged_without_host_devices = true
  pod_annotations = ["io.katacontainers.*"]
  [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.kata-cc.options]
    ConfigPath = "/opt/confidential-containers/share/defaults/kata-containers/configuration-clh-snp.toml"
[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata-cc]
  snapshotter = "tardev"
  runtime_type = "io.containerd.kata-cc.v2"
  privileged_without_host_devices = true
  pod_annotations = ["io.katacontainers.*"]
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.kata-cc.options]
    ConfigPath = "/opt/confidential-containers/share/defaults/kata-containers/configuration-clh-snp.toml"
{{- end}}
