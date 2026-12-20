$ErrorActionPreference = 'Stop'
Push-Location (Join-Path $PSScriptRoot '..')
try {
    Write-Host 'Building frontend...'
    npm --prefix frontend run build
    if ($LASTEXITCODE -ne 0) { throw "Frontend build failed ($LASTEXITCODE)" }

    Write-Host 'Running Go race test suite...'
    go test -race -count=1 ./...
    if ($LASTEXITCODE -ne 0) { throw "Race suite failed ($LASTEXITCODE)" }

    Write-Host 'Building Wails desktop binary...'
    wails build
    if ($LASTEXITCODE -ne 0) { throw "Wails build failed ($LASTEXITCODE)" }
    Write-Host 'Build complete: build/bin/gdtm.exe'
} finally {
    Pop-Location
}
