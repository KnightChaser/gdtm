param(
    [switch]$Installer
)

$ErrorActionPreference = "Stop"

Write-Host "Running frontend clean build..."
Push-Location frontend
try {
    npm ci
    npm run build
} finally {
    Pop-Location
}

$appIcon = Join-Path $PSScriptRoot "..\build\appicon.png"
if (-not (Test-Path $appIcon)) {
    throw "Missing $appIcon. Add a 1024x1024 PNG icon before packaging."
}

$wailsArgs = @("build", "-clean", "-platform", "windows/amd64", "-ldflags", "-s -w")
if ($Installer) {
    if (-not (Get-Command makensis -ErrorAction SilentlyContinue)) {
        throw "NSIS (makensis) is required for -Installer. Install NSIS or omit -Installer."
    }
    $wailsArgs += "-nsis"
}

Write-Host "Running: wails $($wailsArgs -join ' ')"
& wails @wailsArgs

$binDir = Join-Path $PSScriptRoot "..\build\bin"
$artifacts = Get-ChildItem -Path $binDir -Filter "*.exe" | Sort-Object Name
if ($artifacts.Count -eq 0) {
    throw "No .exe artifacts found in $binDir"
}

$sumFile = Join-Path $binDir "SHA256SUMS.txt"
$lines = foreach ($file in $artifacts) {
    $hash = (Get-FileHash -Path $file.FullName -Algorithm SHA256).Hash.ToLowerInvariant()
    "$hash  $($file.Name)"
}
$lines | Set-Content -Path $sumFile -Encoding ascii

Write-Host "Packaging complete. Artifacts and SHA-256 checksums:"
Get-Content -Path $sumFile
