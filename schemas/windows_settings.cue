
#WindowsRegistryKey: {
  Comment:            string
  WindowsSkuMatch:    string
  Path:               string
  Name:               string
  Value:              string
  Operation?:         string // default is "replace". Options are "bor" (bitwise or) and "replace".
  Type:               string
}

#WindowsRegistryKeys: [...#WindowsRegistryKey]

#WindowsPatch: {
  id: string
  url: string
  windowsDownloadRequiresAzCopy: *false | bool
  sha256?: string & =~"^[0-9a-fA-F]{64}$"
  if windowsDownloadRequiresAzCopy {
    url: =~"^https://[^?#@]+[.]msu$"
    sha256!: string
  }
}

#WindowsPatches: [...#WindowsPatch]

#WindowsBaseVersion: {
  comment?:              string
  os_disk_size:          string
  base_image_publisher: string
  base_image_offer:     string
  base_image_sku:        string
  base_image_version:    string
  windows_image_name:    string
  patches_to_apply:      #WindowsPatches
  sig_source_gallery_name?:      string
  skip_vhd?:                     bool
}

#WindowsComments: [...string]

#WindowsBaseVersions: {
  "2022-containerd": #WindowsBaseVersion
  "2022-containerd-gen2": #WindowsBaseVersion
  "2025": #WindowsBaseVersion
  "2025-gen2": #WindowsBaseVersion
  "2025-gen2-tl": #WindowsBaseVersion
}

#WindowsDefenderInfo: {
  DefenderUpdateUrl:     string,
  DefenderUpdateInfoUrl: string
}

#WindowsSettings: {
  WindowsComments?:    #WindowsComments
  WindowsDefenderInfo: #WindowsDefenderInfo
  WindowsRegistryKeys: #WindowsRegistryKeys
  WindowsBaseVersions: #WindowsBaseVersions
}

#WindowsSettings
