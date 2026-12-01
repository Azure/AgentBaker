BeforeAll {
    . "$PSScriptRoot/windows_pis_binaries.ps1"
}

Describe 'Windows PIS binary preservation' {
    BeforeEach {
        $script:kubeDir = Join-Path $TestDrive 'kube'
        $script:runtimeDir = Join-Path $TestDrive 'runtime'
        New-Item -ItemType Directory -Path $script:kubeDir, $script:runtimeDir -Force | Out-Null
        foreach ($fileName in @('kubelet.exe', 'kubectl.exe')) {
            Set-Content (Join-Path $script:kubeDir $fileName) "customer $fileName"
        }
        foreach ($fileName in @('containerd.exe', 'containerd-shim-runhcs-v1.exe')) {
            Set-Content (Join-Path $script:runtimeDir $fileName) "customer $fileName"
        }
        $script:expected = Get-WindowsPISBinaryHashes -KubeDir $script:kubeDir -ContainerdDir $script:runtimeDir |
            ConvertTo-Json | ConvertFrom-Json
    }

    It 'accepts unchanged binaries after a manifest round trip' {
        $actual = Get-WindowsPISBinaryHashes -KubeDir $script:kubeDir -ContainerdDir $script:runtimeDir
        Assert-WindowsPISBinaryHashes -Expected $script:expected -Actual $actual
        $actual.Count | Should -Be 4
    }

    It 'rejects replacement of <Name>' -ForEach @(
        @{ Name = 'kubelet.exe'; Directory = 'kube' }
        @{ Name = 'kubectl.exe'; Directory = 'kube' }
        @{ Name = 'containerd.exe'; Directory = 'runtime' }
        @{ Name = 'containerd-shim-runhcs-v1.exe'; Directory = 'runtime' }
    ) {
        Set-Content (Join-Path (Join-Path $TestDrive $Directory) $Name) 'reinstalled by NodePrep'
        $actual = Get-WindowsPISBinaryHashes -KubeDir $script:kubeDir -ContainerdDir $script:runtimeDir
        { Assert-WindowsPISBinaryHashes -Expected $script:expected -Actual $actual } |
            Should -Throw "*PIS binary $Name changed*"
    }

    It 'fails when a required binary is missing' {
        Remove-Item (Join-Path $script:kubeDir 'kubelet.exe')
        { Get-WindowsPISBinaryHashes -KubeDir $script:kubeDir -ContainerdDir $script:runtimeDir } | Should -Throw
    }

    It 'rejects an incomplete baked manifest' {
        $script:expected.PSObject.Properties.Remove('containerd-shim-runhcs-v1.exe')
        $actual = Get-WindowsPISBinaryHashes -KubeDir $script:kubeDir -ContainerdDir $script:runtimeDir
        { Assert-WindowsPISBinaryHashes -Expected $script:expected -Actual $actual } |
            Should -Throw '*PIS binary containerd-shim-runhcs-v1.exe changed*'
    }
}

Describe 'Windows PIS cached installers' {
    It 'fails instead of downloading a missing installer' {
        { Get-WindowsPISCachedPackage $TestDrive 'missing.zip' } | Should -Throw '*found 0*'
    }

    It 'rejects an ambiguous installer selection' {
        Set-Content (Join-Path $TestDrive 'one.zip') 'one'
        Set-Content (Join-Path $TestDrive 'two.zip') 'two'
        { Get-WindowsPISCachedPackage $TestDrive '*.zip' } | Should -Throw '*found 2*'
    }
}
