$ErrorActionPreference = "Stop"

Write-Host "Building frontend..."
npm --prefix frontend run build

Write-Host "Building Wails desktop binary..."
wails build

Write-Host "Build complete: build/bin/gdtm.exe"
