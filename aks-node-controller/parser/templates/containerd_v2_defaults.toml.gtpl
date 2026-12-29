{{- define "containerd-v2-defaults" }}
state = "/run/containerd"
temp = ""
disabled_plugins = []
required_plugins = []

[grpc]
  address = "/run/containerd/containerd.sock"
  tcp_address = ""
  tcp_tls_ca = ""
  tcp_tls_cert = ""
  tcp_tls_key = ""
  uid = 0
  gid = 0
  max_recv_message_size = 16777216
  max_send_message_size = 16777216

[ttrpc]
  address = ""
  uid = 0
  gid = 0

[debug]
  address = ""
  uid = 0
  gid = 0
  level = ""
  format = ""
  log_trace_id = false

[plugins."io.containerd.cri.v1.runtime"]
  enable_selinux = false
  selinux_category_range = 1024
  max_container_log_line_size = 16384
  disable_apparmor = false
  restrict_oom_score_adj = false
  disable_proc_mount = false
  unset_seccomp_profile = ""
  tolerate_missing_hugetlb_controller = true
  disable_hugetlb_controller = true
  device_ownership_from_security_context = false
  ignore_image_defined_volumes = false
  netns_mounts_under_state_dir = false
  enable_unprivileged_ports = true
  enable_unprivileged_icmp = true
  enable_cdi = true
  cdi_spec_dirs = ["/etc/cdi", "/var/run/cdi"]
  drain_exec_sync_io_timeout = "0s"
  ignore_deprecation_warnings = []
  stats_collect_period = ""
  stats_retention_period = ""
  enable_criu = true
  enable_experimental_restore_via_create = false

[plugins."io.containerd.gc.v1.scheduler"]
  pause_threshold = 0.02
  deletion_threshold = 0
  mutation_threshold = 100
  schedule_delay = "0s"
  startup_delay = "100ms"

[plugins."io.containerd.grpc.v1.cri"]
  disable_tcp_service = true
  stream_server_address = "127.0.0.1"
  stream_server_port = "0"
  stream_idle_timeout = "4h0m0s"
  enable_tls_streaming = false
  [plugins."io.containerd.grpc.v1.cri".x509_key_pair_streaming]
    tls_cert_file = ""
    tls_key_file = ""

[plugins."io.containerd.image-verifier.v1.bindir"]
  bin_dir = "/opt/containerd/image-verifier/bin"
  max_verifiers = 10
  per_verifier_timeout = "10s"

[plugins."io.containerd.internal.v1.opt"]
  path = "/opt/containerd"

[plugins."io.containerd.internal.v1.tracing"]

[plugins."io.containerd.metadata.v1.bolt"]
  content_sharing_policy = "shared"
  no_sync = false

[plugins."io.containerd.monitor.container.v1.restart"]
  interval = "10s"

[plugins."io.containerd.monitor.task.v1.cgroups"]
  no_prometheus = false

[plugins."io.containerd.mount-handler.v1.erofs"]

[plugins."io.containerd.nri.v1.nri"]
  disable = false
  socket_path = "/var/run/nri/nri.sock"
  plugin_path = "/opt/nri/plugins"
  plugin_config_path = "/etc/nri/conf.d"
  plugin_registration_timeout = "5s"
  plugin_request_timeout = "2s"
  disable_connections = false
  [plugins."io.containerd.nri.v1.nri".default_validator]
    enable = false
    reject_oci_hook_adjustment = false
    reject_runtime_default_seccomp_adjustment = false
    reject_unconfined_seccomp_adjustment = false
    reject_custom_seccomp_adjustment = false
    reject_namespace_adjustment = false
    reject_sysctl_adjustment = false
    required_plugins = []
    tolerate_missing_plugins_annotation = ""

[plugins."io.containerd.service.v1.tasks-service"]
  blockio_config_file = ""
  rdt_config_file = ""

[plugins."io.containerd.shim.v1.manager"]
  env = []
  socket_dir = ""

[plugins."io.containerd.snapshotter.v1.blockfile"]
  root_path = ""
  scratch_file = ""
  fs_type = ""
  mount_options = []
  recreate_scratch = false

[plugins."io.containerd.snapshotter.v1.btrfs"]
  root_path = ""

[plugins."io.containerd.snapshotter.v1.devmapper"]
  root_path = ""
  pool_name = ""
  base_image_size = ""
  async_remove = false
  discard_blocks = false
  fs_type = ""
  fs_options = ""

[plugins."io.containerd.snapshotter.v1.native"]
  root_path = ""

[plugins."io.containerd.snapshotter.v1.overlayfs"]
  root_path = ""
  upperdir_label = false
  sync_remove = false
  slow_chown = false
  mount_options = []

[plugins."io.containerd.snapshotter.v1.zfs"]
  root_path = ""

[plugins."io.containerd.tracing.processor.v1.otlp"]

[cgroup]
  path = ""

[timeouts]
  "io.containerd.timeout.bolt.open" = "0s"
  "io.containerd.timeout.cri.defercleanup" = "1m0s"
  "io.containerd.timeout.metrics.shimstats" = "2s"
  "io.containerd.timeout.shim.cleanup" = "5s"
  "io.containerd.timeout.shim.load" = "5s"
  "io.containerd.timeout.shim.shutdown" = "3s"
  "io.containerd.timeout.task.state" = "2s"

[stream_processors."io.containerd.ocicrypt.decoder.v1.tar"]
  accepts = ["application/vnd.oci.image.layer.v1.tar+encrypted"]
  returns = "application/vnd.oci.image.layer.v1.tar"
  path = "ctd-decoder"
  args = ["--decryption-keys-path", "/etc/containerd/ocicrypt/keys"]
  env = ["OCICRYPT_KEYPROVIDER_CONFIG=/etc/containerd/ocicrypt/ocicrypt_keyprovider.conf"]

[stream_processors."io.containerd.ocicrypt.decoder.v1.tar.gzip"]
  accepts = ["application/vnd.oci.image.layer.v1.tar+gzip+encrypted"]
  returns = "application/vnd.oci.image.layer.v1.tar+gzip"
  path = "ctd-decoder"
  args = ["--decryption-keys-path", "/etc/containerd/ocicrypt/keys"]
  env = ["OCICRYPT_KEYPROVIDER_CONFIG=/etc/containerd/ocicrypt/ocicrypt_keyprovider.conf"]
{{- end }}
