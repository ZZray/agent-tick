# Build the NSH payload first. Go embeds the current architecture's DLL.
[CmdletBinding()]
param(
    [ValidateSet('amd64','arm64')][string]$Arch = (go env GOARCH),
    [int]$Jobs = 4
)
$ErrorActionPreference = 'Stop'
$target = @{amd64='x86_64-pc-windows-msvc'; arm64='aarch64-pc-windows-msvc'}[$Arch]
$root = Split-Path -Parent $PSScriptRoot
Push-Location $root
try {
    $hostTriple = ((rustc -vV | Select-String '^host: ').Line -replace '^host: ', '')
    $extra = @()
    if ($target -ne $hostTriple) { $extra = @('--target', $target) }
    # Read Cargo's actual artifact path, including custom CARGO_TARGET_DIR setups.
    $artifact = cargo build --manifest-path native/Cargo.toml --release --locked -j $Jobs @extra --message-format=json-render-diagnostics |
        ForEach-Object { ConvertFrom-Json -InputObject $_ } |
        Where-Object { $_.reason -eq 'compiler-artifact' -and $_.target.name -eq 'tick_nsh' }
    if ($LASTEXITCODE -ne 0) { throw "NSH build failed ($LASTEXITCODE)" }
    $dll = @($artifact.filenames | Where-Object { $_.EndsWith('.dll') })
    if ($dll.Count -ne 1) { throw "Expected one tick_nsh.dll for $target" }
    Copy-Item -LiteralPath $dll[0] -Destination "native/bin/tick_nsh_$Arch.dll" -Force
} finally {
    Pop-Location
}
