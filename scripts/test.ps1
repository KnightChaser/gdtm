$ErrorActionPreference = 'Stop'
Push-Location (Join-Path $PSScriptRoot '..')
try {
    Write-Host 'Running Go tests...'
    go test ./...
    if ($LASTEXITCODE -ne 0) { throw "Go tests failed ($LASTEXITCODE)" }

    Write-Host 'Running Go vet...'
    go vet ./...
    if ($LASTEXITCODE -ne 0) { throw "Go vet failed ($LASTEXITCODE)" }

    Write-Host 'Running frontend unit tests...'
    npm --prefix frontend test
    if ($LASTEXITCODE -ne 0) { throw "Frontend unit tests failed ($LASTEXITCODE)" }
} finally {
    Pop-Location
}
