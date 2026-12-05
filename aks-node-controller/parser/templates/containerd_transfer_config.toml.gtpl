{{- define "containerd-transferConfig" -}}
{{- with .GetContainerdConfig.GetTransferConfig }}
[plugins."io.containerd.transfer.v1.local"]
  {{- if ne .MaxConcurrentDownloads nil }}
  max_concurrent_downloads = {{ .GetMaxConcurrentDownloads }}
  {{- end }}
  {{- if ne .ConcurrentLayerFetchBuffer nil }}
  concurrent_layer_fetch_buffer = {{ .GetConcurrentLayerFetchBuffer }}
  {{- end }}
  {{- if ne .MaxConcurrentUploadedLayers nil }}
  max_concurrent_uploaded_layers = {{ .GetMaxConcurrentUploadedLayers }}
  {{- end }}
  {{- if ne .CheckPlatformSupported nil }}
  check_platform_supported = {{ .GetCheckPlatformSupported }}
  {{- end }}
  {{- if ne .ConfigPath nil }}
  config_path = "{{ .GetConfigPath }}"
  {{- end }}
  {{- if ne .MaxConcurrentUnpacks nil }}
  max_concurrent_unpacks = {{ .GetMaxConcurrentUnpacks }}
  {{- end }}
  {{- range .GetUnpackConfig }}
  [[plugins."io.containerd.transfer.v1.local".unpack_config]]
    platform = "{{ .GetPlatform }}"
    snapshotter = "{{ .GetSnapshotter }}"
    {{- if .GetDiffer }}
    differ = "{{ .GetDiffer }}"
    {{- end }}
    {{- if .GetConfigType }}
    config_type = "{{ .GetConfigType }}"
    {{- end }}
    {{- if .GetLayerTypes }}
    layer_types = [{{ range $i, $value := .GetLayerTypes }}{{ if $i }}, {{ end }}"{{ $value }}"{{ end }}]
    {{- end }}
    {{- if ne .Optional nil }}
    optional = {{ .GetOptional }}
    {{- end }}
  {{- end }}
{{- end }}
{{- end }}
