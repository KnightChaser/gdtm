$ErrorActionPreference = "Stop"

Write-Host "Running Go tests..."
go test ./...

Write-Host "Running Go vet..."
go vet ./...

Write-Host "Running frontend unit tests..."
npm --prefix frontend test
