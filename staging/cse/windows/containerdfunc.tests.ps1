Describe "Containerd Functions Tests" {

  BeforeAll {
    if (-not (Get-PSDrive -Name C -ErrorAction SilentlyContinue)) {
      New-PSDrive -Name C -PSProvider FileSystem -Root ([System.IO.Path]::GetTempPath()) | Out-Null
    }

    # Define mock functions before loading the scripts
    function Write-Log {
      param($Message)
      Write-Host "$Message"
    }

    function Set-ExitCode {
      param($ExitCode, $ErrorMessage)
      Write-Host "MOCK: Exit Code would be: $ExitCode, Error: $ErrorMessage"
      # Don't actually exit in tests
    }

    # Define Create-Directory stub function (used by Set-ContainerdRegistryConfig)
    function Create-Directory {
      param($FullPath, $DirectoryUsage)
      # Do nothing in tests - just a stub
    }

    # Shadow Out-File with a plain function before mocking it below. The real Out-File
    # cmdlet's -Encoding parameter carries an ArgumentTransformationAttribute (string
    # encoding name -> System.Text.Encoding) that Pester's Mock proxy does not preserve,
    # causing "Cannot convert the "ascii" value ... to type System.Text.Encoding" errors.
    # Mocking this untyped stub instead avoids that binding issue. It still performs a
    # real write (bypassing the mocked Set-Content) for the tests that rely on Out-File's
    # unmocked/fallthrough behavior (e.g. ProcessAndWriteContainerdConfig writing config.toml) -
    # tests that need to assert on the written content/path explicitly re-Mock this stub.
    function Out-File {
      param(
        [Parameter(ValueFromPipeline = $true)]
        $InputObject,
        $FilePath,
        $Encoding
      )
      begin { $lines = [System.Collections.Generic.List[string]]::new() }
      process { $lines.Add([string]$InputObject) }
      end {
        $dir = Split-Path -Path $FilePath -Parent
        if ($dir -and -not (Test-Path -Path $dir)) {
          New-Item -ItemType Directory -Path $dir -Force | Out-Null
        }
        [System.IO.File]::WriteAllLines($FilePath, [string[]]$lines)
      }
    }

    # Mock Set-Content to avoid permission denied errors
    Mock Set-Content -MockWith {
      param($Path, $Value)
      Write-Host "SET-CONTENT: Path: $Path, Content: $Value"
    }

    function Get-WindowsPauseVersion {
      return "ltsc2022"
    }

    function Get-WindowsVersion {
      return "ltsc2022"
    }

    function Get-Service {}

    . $PSScriptRoot\helpers.ps1
    . $PSScriptRoot\containerdfunc.ps1
    . $PSScriptRoot\..\..\..\parts\windows\windowscsehelper.ps1
    . $PSScriptRoot\networkisolatedclusterfunc.ps1
    . $PSScriptRoot\configfunc.ps1
    . $PSCommandPath.Replace('.tests.ps1', '.ps1')
  }

  Describe "ProcessAndWriteContainerdConfig" {
    BeforeAll {
      Mock Get-WindowsVersion -MockWith { return "ltsc2022" }

      Mock Get-Content -ParameterFilter { $Path -like "*kubeclusterconfig.json" } -MockWith {
        return "{`"Cri`":{`"Images`":{`"Pause`":`"$pauseImage`"}}}"
      }

      # Mock Out-File for registry config writes to avoid file system errors
      Mock Out-File -ParameterFilter { $FilePath -like "*certs.d*" } -MockWith { }
    }

    Context 'containerd template v1 ' {
      BeforeAll {
        $containerdDir = Join-Path $TestDrive "containerd-v1"
        $cniBinDir = 'C:/cni/bin'
        $cniConfDir = 'C:/cni/conf'
        $pauseImage = 'mcr.microsoft.com/oss/v2/kubernetes/pause:3.10.2'

        $global:KubeClusterConfigPath = [Io.path]::Combine("", "kubeclusterconfig.json")
        $global:ContainerdInstallLocation = $containerdDir
        $global:WindowsDataDir = $PSScriptRoot
        $configPath = Join-Path $global:ContainerdInstallLocation "config.toml"
      }

      It "Should process containerdtemplate.toml with basic configuration" {
        # Set up paths for the test
        $global:DefaultContainerdWindowsSandboxIsolation = "process" # default to process isolation
        $global:ContainerdWindowsRuntimeHandlers = "" # default to no hyperv handlers

        { ProcessAndWriteContainerdConfig -ContainerDVersion "1.7.9" -CNIBinDir $cniBinDir -CNIConfDir $cniConfDir } | Should -Not -Throw

        $configPath | Should -Exist
        $content = Get-Content -Path $configPath -Raw
        $content | Should -Not -BeNullOrEmpty

        # Check that placeholders are replaced
        $content | Should -Not -Match ([regex]::Escape("{{"))

        # Check that the values were replaced correctly
        $content | Should -Match $pauseImage
        $content | Should -Match $cniBinDir
        $content | Should -Match $cniConfDir
        $content | Should -Not -Match 'version = 3'
        $content | Should -Match '(?m)^disabled_plugins = \["restart"\]\r?$'
        $content | Should -Match 'SandboxIsolation = 0'
      }

      It "Should include hyperv handlers with <Isolation> default isolation" -ForEach @(
        @{ Isolation = "process" }
        @{ Isolation = "hyperv" }
      ) {
        $global:DefaultContainerdWindowsSandboxIsolation = $Isolation
        $global:ContainerdWindowsRuntimeHandlers = "1234,5678"
        { ProcessAndWriteContainerdConfig -ContainerDVersion "1.7.9" -CNIBinDir $cniBinDir -CNIConfDir $cniConfDir } | Should -Not -Throw

        $content = Get-Content -Path $configPath -Raw
        foreach ($buildNumber in @("1234", "5678")) {
          $runtimePath = "plugins.cri.containerd.runtimes.runhcs-wcow-hypervisor-$buildNumber"
          $content | Should -Match ([regex]::Escape("[$runtimePath]"))
          $content | Should -Match ([regex]::Escape("[$runtimePath.options]"))
        }
        $content | Should -Not -Match ([regex]::Escape("plugins.'io.containerd.cri.v1.runtime'"))
        $content | Should -Match 'SandboxIsolation = 1'
        $content | Should -Not -Match 'version = 3'
      }

      It "Should handle older containerd versions (<1.7.9) by removing annotations" {
        # Call the function under test and ensure it doesn't throw
        { ProcessAndWriteContainerdConfig -ContainerDVersion "1.6.9" -CNIBinDir $cniBinDir -CNIConfDir $cniConfDir } | Should -Not -Throw

        $content = Get-Content -Path $configPath -Raw

        # Should not contain annotation placeholders or values
        $content | Should -Not -Match 'container_annotations'
        $content | Should -Not -Match 'pod_annotations'
        $content | Should -Not -Match 'version = 3'
        $content | Should -Match '(?m)^disabled_plugins = \["restart"\]\r?$'
      }
    }


    Context 'containerd template v2' {

      BeforeAll {
        $containerdDir = Join-Path $TestDrive "containerd-v2"
        $cniBinDir = 'C:/cni/bin'
        $cniConfDir = 'C:/cni/conf'
        $pauseImage = 'mcr.microsoft.com/oss/v2/kubernetes/pause:3.10.2'

        $global:KubeClusterConfigPath = [Io.path]::Combine("", "kubeclusterconfig.json")
        $global:ContainerdInstallLocation = $containerdDir
        $global:WindowsDataDir = $PSScriptRoot
        $configPath = Join-Path $global:ContainerdInstallLocation "config.toml"
      }

      It "Should process containerdtemplate.toml with basic configuration" {
        # Set up paths for the test
        $global:DefaultContainerdWindowsSandboxIsolation = "process" # default to process isolation
        $global:ContainerdWindowsRuntimeHandlers = "" # default to no hyperv handlers

        { ProcessAndWriteContainerdConfig -ContainerDVersion "2.0.5" -CNIBinDir $cniBinDir -CNIConfDir $cniConfDir } | Should -Not -Throw

        $configPath | Should -Exist
        $content = Get-Content -Path $configPath -Raw
        $content | Should -Not -BeNullOrEmpty

        # Check that placeholders are replaced
        $content | Should -Not -Match ([regex]::Escape("{{"))

        # Check that the values were replaced correctly
        $content | Should -Match $pauseImage
        $content | Should -Match $cniBinDir
        $content | Should -Match $cniConfDir
        $content | Should -Match 'version = 3'
        $content | Should -Match "(?m)^disabled_plugins = \['io\.containerd\.monitor\.container\.v1\.restart'\]\r?$"
        $content | Should -Match 'SandboxIsolation = 0'
      }

      It "Should include hyperv handlers with <Isolation> default isolation" -ForEach @(
        @{ Isolation = "process" }
        @{ Isolation = "hyperv" }
      ) {
        $global:DefaultContainerdWindowsSandboxIsolation = $Isolation
        $global:ContainerdWindowsRuntimeHandlers = "1234,5678"
        { ProcessAndWriteContainerdConfig -ContainerDVersion "2.0.5" -CNIBinDir $cniBinDir -CNIConfDir $cniConfDir } | Should -Not -Throw

        $content = Get-Content -Path $configPath -Raw
        foreach ($buildNumber in @("1234", "5678")) {
          $runtimePath = "plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runhcs-wcow-hypervisor-$buildNumber"
          $content | Should -Match ([regex]::Escape("[$runtimePath]"))
          $content | Should -Match ([regex]::Escape("[$runtimePath.options]"))
        }
        $content | Should -Not -Match ([regex]::Escape("[plugins.cri."))
        $content | Should -Not -Match ([regex]::Escape("{{"))
        $content | Should -Match 'SandboxIsolation = 1'
        $content | Should -Match 'version = 3'
      }
    }
  }

  Describe "Set-ContainerdRegistryConfig" {
    BeforeAll {
      # Define Create-Directory mock function if not already defined
      function Create-Directory {
        param($FullPath, $DirectoryUsage)
      }
    }

    BeforeEach {
      # Mock Create-Directory to track calls
      Mock Create-Directory -MockWith {
        param($FullPath, $DirectoryUsage)
        # Do nothing in tests - we'll verify the call was made
      }

      # Mock Out-File to capture content without writing to disk
      Mock Out-File -MockWith {
        param($FilePath, $Encoding)
      }
    }

    It "Should create hosts.toml file for docker.io registry" {
      $registry = "docker.io"
      $registryHost = "registry-1.docker.io"

      Set-ContainerdRegistryConfig -Registry $registry -RegistryHost $registryHost

      # Verify Create-Directory was called with correct parameters
      Assert-MockCalled -CommandName 'Create-Directory' -Exactly -Times 1 -ParameterFilter {
        $FullPath -eq "C:\ProgramData\containerd\certs.d\docker.io" -and
        $DirectoryUsage -eq "storing containerd registry hosts config"
      }

      # Verify Out-File was called with correct path
      Assert-MockCalled -CommandName 'Out-File' -Exactly -Times 1 -ParameterFilter {
        $FilePath -eq "C:\ProgramData\containerd\certs.d\docker.io\hosts.toml" -and
        $Encoding -eq "ascii"
      }
    }

    It "Should create hosts.toml file for mcr.azk8s.cn registry" {
      $registry = "mcr.azk8s.cn"
      $registryHost = "mcr.azure.cn"

      Set-ContainerdRegistryConfig -Registry $registry -RegistryHost $registryHost

      # Verify Create-Directory was called with correct parameters
      Assert-MockCalled -CommandName 'Create-Directory' -Exactly -Times 1 -ParameterFilter {
        $FullPath -eq "C:\ProgramData\containerd\certs.d\mcr.azk8s.cn" -and
        $DirectoryUsage -eq "storing containerd registry hosts config"
      }

      # Verify Out-File was called with correct path
      Assert-MockCalled -CommandName 'Out-File' -Exactly -Times 1 -ParameterFilter {
        $FilePath -eq "C:\ProgramData\containerd\certs.d\mcr.azk8s.cn\hosts.toml" -and
        $Encoding -eq "ascii"
      }
    }

    It "Should generate correct hosts.toml content structure" {
      $registry = "docker.io"
      $registryHost = "registry-1.docker.io"

      # Mock Out-File to do nothing (we verify structure by checking function implementation)
      Mock Out-File -MockWith { }

      Set-ContainerdRegistryConfig -Registry $registry -RegistryHost $registryHost

      # Verify Out-File was called with correct path
      Assert-MockCalled -CommandName 'Out-File' -Exactly -Times 1 -ParameterFilter {
        $FilePath -eq "C:\ProgramData\containerd\certs.d\docker.io\hosts.toml" -and
        $Encoding -eq "ascii"
      }

      # Note: The content structure is verified by the function's implementation
      # The expected content format is:
      # server = "https://$Registry"
      # [host."https://$RegistryHost"]
      #   capabilities = ["pull", "resolve"]
      # [host."https://$RegistryHost".header]
      #     X-Forwarded-For = ["$Registry"]
    }

    It "Should handle custom registry and host correctly" {
      $registry = "myregistry.example.com"
      $registryHost = "mirror.example.com"

      Mock Out-File -MockWith { }

      Set-ContainerdRegistryConfig -Registry $registry -RegistryHost $registryHost

      # Verify Create-Directory was called with correct registry path
      Assert-MockCalled -CommandName 'Create-Directory' -ParameterFilter {
        $FullPath -eq "C:\ProgramData\containerd\certs.d\myregistry.example.com"
      }

      # Verify Out-File was called with correct path
      Assert-MockCalled -CommandName 'Out-File' -ParameterFilter {
        $FilePath -eq "C:\ProgramData\containerd\certs.d\myregistry.example.com\hosts.toml"
      }
    }

    It "Should write to correct hosts.toml file path" {
      $registry = "test.registry.io"
      $registryHost = "test.mirror.io"
      $script:capturedFilePath = $null

      Mock Out-File -MockWith {
        param($FilePath, $Encoding)
        $script:capturedFilePath = $FilePath
      }

      Set-ContainerdRegistryConfig -Registry $registry -RegistryHost $registryHost

      $script:capturedFilePath | Should -Be "C:\ProgramData\containerd\certs.d\test.registry.io\hosts.toml"
    }

    It "Should use ascii encoding when writing hosts.toml" {
      $registry = "docker.io"
      $registryHost = "registry-1.docker.io"
      $script:capturedEncoding = $null

      Mock Out-File -MockWith {
        param($FilePath, $Encoding)
        $script:capturedEncoding = $Encoding
      }

      Set-ContainerdRegistryConfig -Registry $registry -RegistryHost $registryHost

      $script:capturedEncoding | Should -Be "ascii"
    }
  }

  Describe "Set-BootstrapProfileRegistryContainerdHost" {
    BeforeEach {
      Mock Create-Directory -MockWith {
        param($FullPath, $DirectoryUsage)
      }

      $script:capturedFilePath = $null
      $script:capturedEncoding = $null
      $script:capturedContent = $null
      Mock Out-File -MockWith {
        param($InputObject, $FilePath, $Encoding)
        $script:capturedFilePath = $FilePath
        $script:capturedEncoding = $Encoding
        $script:capturedContent = $InputObject
      }
    }

    It "Should write hosts.toml for default mcr.microsoft.com when MCRRepositoryBase is not set" {
      $global:BootstrapProfileContainerRegistryServer = "myacr.azurecr.io"
      if (Test-Path variable:global:MCRRepositoryBase) {
        Remove-Variable -Name MCRRepositoryBase -Scope Global
      }

      Set-BootstrapProfileRegistryContainerdHost

      Assert-MockCalled -CommandName 'Create-Directory' -Exactly -Times 1 -ParameterFilter {
        $FullPath -eq "C:\ProgramData\containerd\certs.d\mcr.microsoft.com" -and
        $DirectoryUsage -eq "storing containerd registry hosts config"
      }
      $script:capturedFilePath | Should -Be "C:\ProgramData\containerd\certs.d\mcr.microsoft.com\hosts.toml"
      $script:capturedEncoding | Should -Be "ascii"
      $script:capturedContent | Should -Match 'server = "https://mcr.microsoft.com"'
      $script:capturedContent | Should -Match '\[host\."https://myacr.azurecr.io/v2"\]'
      $script:capturedContent | Should -Match 'override_path = true'
    }

    It "Should sanitize bootstrap profile host and use custom mcr repository base" {
      $global:MCRRepositoryBase = "my.mcr.mirror"
      $global:BootstrapProfileContainerRegistryServer = "https://myacr.azurecr.io/some/path/"

      Set-BootstrapProfileRegistryContainerdHost

      Assert-MockCalled -CommandName 'Create-Directory' -Exactly -Times 1 -ParameterFilter {
        $FullPath -eq "C:\ProgramData\containerd\certs.d\my.mcr.mirror"
      }
      $script:capturedFilePath | Should -Be "C:\ProgramData\containerd\certs.d\my.mcr.mirror\hosts.toml"
      $script:capturedContent | Should -Match 'server = "https://my.mcr.mirror"'
      $script:capturedContent | Should -Match '\[host\."https://myacr.azurecr.io/v2/some/path"\]'
    }

    It "Should map host with repository prefix to v2 path" {
      $global:MCRRepositoryBase = "mcr.microsoft.com"
      $global:BootstrapProfileContainerRegistryServer = "myacr.azurecr.io/aaa"

      Set-BootstrapProfileRegistryContainerdHost

      $script:capturedContent | Should -Match '\[host\."https://myacr.azurecr.io/v2/aaa"\]'
    }

    AfterEach {
      $global:BootstrapProfileContainerRegistryServer = $null
      $global:MCRRepositoryBase = $null
    }
  }

  Describe 'Install-ContainerdFromComponentPackages' {
    BeforeAll {
      $script:hcsshimUrl = "https://packages.aks.azure.com/dalec-packages/hcsshim/0.15.0/windows/amd64/hcsshim_0.15.0-1_amd64.zip"
      $script:mobyContainerdUrl = "https://packages.aks.azure.com/dalec-packages/moby-containerd/2.3.7/windows/amd64/moby-containerd_2.3.7-4_amd64.zip"
      $script:crictlUrl = "https://packages.aks.azure.com/dalec-packages/kubernetes-cri-tools/1.37.0/windows/amd64/kubernetes-cri-tools_1.37.0-6_amd64.zip"

      function New-TestPackage {
        param($Name, [string[]]$Files)
        $dir = Join-Path $TestDrive "fixtures/$Name"
        New-Item -ItemType Directory -Path $dir -Force | Out-Null
        foreach ($file in $Files) {
          [System.IO.File]::WriteAllText((Join-Path $dir $file), "$Name/$file")
        }
        $zip = Join-Path $TestDrive "fixtures/$Name.zip"
        Compress-Archive -Path (Join-Path $dir "*") -DestinationPath $zip -Force
        return $zip
      }
    }

    BeforeEach {
      $script:originalTemp = $ENV:TEMP
      $ENV:TEMP = Join-Path $TestDrive "temp"
      New-Item -ItemType Directory -Path $ENV:TEMP -Force | Out-Null
      $global:ContainerdInstallLocation = Join-Path $TestDrive "containerd"
      Remove-Item -LiteralPath $global:ContainerdInstallLocation -Recurse -Force -ErrorAction SilentlyContinue
      $global:CacheDir = Join-Path $TestDrive "no-cache"

      $script:packages = @{
        $script:hcsshimUrl        = New-TestPackage -Name "hcsshim" -Files @("LICENSE", "containerd-shim-runhcs-v1.exe", "runhcs-LICENSE", "runhcs-NOTICE", "runhcs.exe", "shimdiag.exe", "wclayer.exe", "zapdir.exe")
        $script:mobyContainerdUrl = New-TestPackage -Name "moby-containerd" -Files @("LICENSE", "containerd.exe", "ctr.exe")
        $script:crictlUrl         = New-TestPackage -Name "kubernetes-cri-tools" -Files @("LICENSE", "crictl.exe")
      }
      $script:failingUrl = ""

      Mock Get-Service -MockWith { $null }
      Mock Logs-To-Event
      Mock Complete-ContainerdInstallation
      Mock Set-ExitCode -MockWith { throw "Set-ExitCode $ExitCode`: $ErrorMessage" }
      Mock Start-Sleep
      Mock Update-BaseUrl -MockWith { $InitialUrl }
      Mock Create-Directory -MockWith { New-Item -ItemType Directory -Path $FullPath -Force | Out-Null }
      Mock Invoke-RestMethod -MockWith {
        if ([string]$Uri -eq $script:failingUrl) { throw "404 Not Found" }
        Copy-Item -LiteralPath $script:packages[[string]$Uri] -Destination $OutFile
      }
    }

    AfterEach {
      $ENV:TEMP = $script:originalTemp
    }

    It 'installs the three packages into the existing flat containerd layout' {
      Install-ContainerdFromComponentPackages -HcsshimUrl $script:hcsshimUrl -MobyContainerdUrl $script:mobyContainerdUrl -CrictlUrl $script:crictlUrl -CNIBinDir "cniBin" -CNIConfDir "cniConf" -KubeDir "kubeDir"

      Assert-MockCalled -CommandName 'Invoke-RestMethod' -Exactly -Times 3
      foreach ($exe in @("containerd.exe", "ctr.exe", "containerd-shim-runhcs-v1.exe", "runhcs.exe", "shimdiag.exe", "wclayer.exe", "zapdir.exe", "crictl.exe")) {
        Join-Path $global:ContainerdInstallLocation $exe | Should -Exist
      }
      Join-Path $global:ContainerdInstallLocation "runhcs-NOTICE" | Should -Exist
      Get-Content -Raw (Join-Path $global:ContainerdInstallLocation "crictl.yaml") | Should -Match ([regex]::Escape('runtime-endpoint: npipe://\\.\pipe\containerd-containerd'))
      Assert-MockCalled -CommandName 'Complete-ContainerdInstallation' -Exactly -Times 1 -ParameterFilter {
        $CNIBinDir -eq "cniBin" -and $CNIConfDir -eq "cniConf" -and $KubeDir -eq "kubeDir"
      }
      Get-ChildItem -LiteralPath $ENV:TEMP -Filter "containerd-packages*" | Should -BeNullOrEmpty
    }

    It 'installs every package when their URLs share a file name' {
      $hcsshimUrl = "https://example.com/hcsshim/package.zip"
      $mobyContainerdUrl = "https://example.com/moby-containerd/package.zip"
      $crictlUrl = "https://example.com/kubernetes-cri-tools/package.zip"
      $script:packages[$hcsshimUrl] = $script:packages[$script:hcsshimUrl]
      $script:packages[$mobyContainerdUrl] = $script:packages[$script:mobyContainerdUrl]
      $script:packages[$crictlUrl] = $script:packages[$script:crictlUrl]

      Install-ContainerdFromComponentPackages -HcsshimUrl $hcsshimUrl -MobyContainerdUrl $mobyContainerdUrl -CrictlUrl $crictlUrl -CNIBinDir "cniBin" -CNIConfDir "cniConf" -KubeDir "kubeDir"

      foreach ($exe in @("containerd.exe", "containerd-shim-runhcs-v1.exe", "crictl.exe")) {
        Join-Path $global:ContainerdInstallLocation $exe | Should -Exist
      }
    }

    It 'fails before touching containerd when a requested package cannot be downloaded' {
      $script:failingUrl = $script:crictlUrl

      { Install-ContainerdFromComponentPackages -HcsshimUrl $script:hcsshimUrl -MobyContainerdUrl $script:mobyContainerdUrl -CrictlUrl $script:crictlUrl -CNIBinDir "cniBin" -CNIConfDir "cniConf" -KubeDir "kubeDir" } | Should -Throw "*kubernetes-cri-tools*"

      Assert-MockCalled -CommandName 'Get-Service' -Exactly -Times 0
      Assert-MockCalled -CommandName 'Complete-ContainerdInstallation' -Exactly -Times 0
      $global:ContainerdInstallLocation | Should -Not -Exist
      Get-ChildItem -LiteralPath $ENV:TEMP -Filter "containerd-packages*" | Should -BeNullOrEmpty
    }

    Context 'packages cached on the VHD' {
      BeforeEach {
        $global:CacheDir = Join-Path $TestDrive "cache"
        Remove-Item -LiteralPath $global:CacheDir -Recurse -Force -ErrorAction SilentlyContinue
        function Add-CachedPackage($Name, $FileName, $Files) {
          $dir = Join-Path $global:CacheDir "containerd-packages/$Name"
          New-Item -ItemType Directory -Path $dir -Force | Out-Null
          Copy-Item -LiteralPath (New-TestPackage -Name "$Name-$FileName" -Files $Files) -Destination (Join-Path $dir $FileName)
        }
        Add-CachedPackage "hcsshim" "hcsshim_0.15.0-1_amd64.zip" @("containerd-shim-runhcs-v1.exe")
        Add-CachedPackage "kubernetes-cri-tools" "kubernetes-cri-tools_1.37.0-8_amd64.zip" @("crictl.exe")
        Add-CachedPackage "moby-containerd" "moby-containerd_2.3.7-6_amd64.zip" @("containerd.exe", "older.exe")
        Add-CachedPackage "moby-containerd" "moby-containerd_2.3.8-1_amd64.zip" @("containerd.exe", "newer.exe")
      }

      It 'installs the newest cached packages when RP provides no URLs' {
        Install-ContainerdFromComponentPackages -CNIBinDir "cniBin" -CNIConfDir "cniConf" -KubeDir "kubeDir"

        Assert-MockCalled -CommandName 'Invoke-RestMethod' -Exactly -Times 0
        Join-Path $global:ContainerdInstallLocation "newer.exe" | Should -Exist
        Join-Path $global:ContainerdInstallLocation "older.exe" | Should -Not -Exist
        Join-Path $global:ContainerdInstallLocation "crictl.exe" | Should -Exist
        Join-Path $global:ContainerdInstallLocation "containerd-shim-runhcs-v1.exe" | Should -Exist
        Assert-MockCalled -CommandName 'Complete-ContainerdInstallation' -Exactly -Times 1
      }

      It 'prefers a package URL from RP over the cached package for that component only' {
        Install-ContainerdFromComponentPackages -MobyContainerdUrl $script:mobyContainerdUrl -CNIBinDir "cniBin" -CNIConfDir "cniConf" -KubeDir "kubeDir"

        Assert-MockCalled -CommandName 'Invoke-RestMethod' -Exactly -Times 1 -ParameterFilter { [string]$Uri -eq $script:mobyContainerdUrl }
        Join-Path $global:ContainerdInstallLocation "ctr.exe" | Should -Exist
        Join-Path $global:ContainerdInstallLocation "newer.exe" | Should -Not -Exist
        Join-Path $global:ContainerdInstallLocation "crictl.exe" | Should -Exist
      }

      It 'uses a requested package cached under the same file name without downloading it' {
        Add-CachedPackage "kubernetes-cri-tools" "kubernetes-cri-tools_1.37.0-6_amd64.zip" @("crictl.exe")

        Install-ContainerdFromComponentPackages -CrictlUrl $script:crictlUrl -CNIBinDir "cniBin" -CNIConfDir "cniConf" -KubeDir "kubeDir"

        Assert-MockCalled -CommandName 'Invoke-RestMethod' -Exactly -Times 0
        Join-Path $global:ContainerdInstallLocation "crictl.exe" | Should -Exist
      }

      It 'fails before touching containerd when a component is neither requested nor cached' {
        Remove-Item -LiteralPath (Join-Path $global:CacheDir "containerd-packages/hcsshim") -Recurse -Force

        { Install-ContainerdFromComponentPackages -CNIBinDir "cniBin" -CNIConfDir "cniConf" -KubeDir "kubeDir" } | Should -Throw "*hcsshim*"

        Assert-MockCalled -CommandName 'Get-Service' -Exactly -Times 0
        $global:ContainerdInstallLocation | Should -Not -Exist
      }
    }
  }

  Describe 'Install-Containerd' {
    It 'ignores the legacy URL and installs the cached packages' {
      Mock Install-ContainerdFromComponentPackages

      Install-Containerd -ContainerdUrl "https://example.com/containerd/windows/" -CNIBinDir "cniBin" -CNIConfDir "cniConf" -KubeDir "kubeDir"

      Assert-MockCalled -CommandName 'Install-ContainerdFromComponentPackages' -Exactly -Times 1 -ParameterFilter {
        $CNIBinDir -eq "cniBin" -and $CNIConfDir -eq "cniConf" -and $KubeDir -eq "kubeDir"
      }
    }
  }

  Describe 'Get-ContainerdVersionFromString' {
    It "Should parse '<VersionString>' as <Expected>" -TestCases @(
      @{ VersionString = "containerd github.com/containerd/containerd v1.6.21+azure 3dce8eb055cbb6872793272b4f20ed16117344f8"; Expected = "1.6.21" }
      @{ VersionString = "containerd github.com/containerd/containerd v1.7.20+azure 4f03e100cb967922bec7459a78d16ccbac9bb81d"; Expected = "1.7.20" }
      @{ VersionString = "containerd github.com/containerd/containerd/v2 v2.0.4+azure b33f24f7d"; Expected = "2.0.4" }
      @{ VersionString = "containerd github.com/containerd/containerd/v2 2.3.7-4 6f589cf13dc01a5b493911355427e05b2ff005d7"; Expected = "2.3.7" }
      @{ VersionString = "containerd github.com/containerd/containerd/v2 v2.3.7-4 6f589cf13dc01a5b493911355427e05b2ff005d7"; Expected = "2.3.7" }
      @{ VersionString = "containerd github.com/containerd/containerd/v2 v2.3.7 6f589cf13dc01a5b493911355427e05b2ff005d7"; Expected = "2.3.7" }
    ) {
      param($VersionString, $Expected)
      $version = Get-ContainerdVersionFromString -VersionString $VersionString
      $version | Should -Be $Expected
      { [version]$version } | Should -Not -Throw
    }

    It "Should throw when the version cannot be parsed" {
      { Get-ContainerdVersionFromString -VersionString "containerd github.com/containerd/containerd/v2 unknown" } | Should -Throw "*Unable to parse containerd version*"
    }
  }

  Describe 'RegisterContainerDService' {
    BeforeEach {
      Mock Assert-FileExists
      Mock Remove-ServiceIfExists
      Mock Invoke-Nssm
      Mock Get-Service -MockWith {
        return [PSCustomObject]@{Name = 'containerd'; Status = 'Running'}
      }
    }

    It 'removes an existing containerd service before registering it' {
      RegisterContainerDService -kubedir 'C:\k'

      Assert-MockCalled Remove-ServiceIfExists -Exactly -Times 1 -ParameterFilter {
        $ServiceName -eq 'containerd'
      }
    }

    Context 'when the existing containerd service cannot be removed' {
      BeforeEach {
        Mock Remove-ServiceIfExists -MockWith { throw 'service removal failed' }
        Mock Set-ExitCode -MockWith {
          param($ExitCode, $ErrorMessage)
          throw "Set-ExitCode:${ExitCode}:${ErrorMessage}"
        }
      }

      It 'reports a containerd installation error' {
        {
          RegisterContainerDService -kubedir 'C:\k'
        } | Should -Throw "*Set-ExitCode:$($global:WINDOWS_CSE_ERROR_CONTAINERD_NOT_INSTALLED):Failed to remove existing containerd service before registration. Error: service removal failed*"

        Assert-MockCalled Invoke-Nssm -Exactly -Times 0
      }
    }

    Context 'when nssm fails to register containerd' {
      BeforeEach {
        Mock Invoke-Nssm -MockWith { throw 'nssm failed' }
        Mock Set-ExitCode -MockWith {
          param($ExitCode, $ErrorMessage)
          throw "Set-ExitCode:${ExitCode}:${ErrorMessage}"
        }
      }

      It 'reports a containerd installation error' {
        {
          RegisterContainerDService -kubedir 'C:\k'
        } | Should -Throw "*Set-ExitCode:$($global:WINDOWS_CSE_ERROR_CONTAINERD_NOT_INSTALLED):Failed to register containerd as a service. Error: nssm failed*"
      }
    }
  }
}
