# gdtm (Google Drive Transfer Manager)

Desktop application for transferring large ordinary binary files between a local Windows filesystem and Google Drive, built with Go, Wails v2, React, TypeScript, and Vite.

See [SPECIFICATION.md](SPECIFICATION.md) for the authoritative software specification.

## Prerequisites (Windows 11 x64)

- **Go**: 1.21+ (`go version`)
- **Node.js & npm**: Node 22+ (`node -v`, `npm -v`)
- **Wails v2 CLI**: `go install github.com/wailsapp/wails/v2/cmd/wails@latest` (`wails version`)
- **Microsoft Edge WebView2 Runtime**: Pre-installed on Windows 11

## Repository Layout

```text
/
  main.go              # Wails v2 desktop entrypoint
  app.go               # Wails-bound application shell
  internal/
    auth/              # Desktop OAuth 2.0 (PKCE) & token store (T03)
    drive/             # Google Drive REST API v3 adapters (T03-T05)
    transfer/          # Job state machine, queue & transfer engine (T02, T04-T07)
    checkpoint/        # SQLite repository & migrations (T02)
    metrics/           # Speed, ETA & progress formatting (T07)
    integrity/         # Streaming checksums & identity checks (T06)
    platform/          # Windows DPAPI, paths & single-instance guard (T02)
  frontend/            # React + TypeScript + Vite UI
  scripts/             # Build and test PowerShell scripts
  testdata/            # Test fixtures
  docs/                # Project documentation
```

## Build & Test

### Run all tests
```powershell
./scripts/test.ps1
```
Or individually:
```powershell
go test ./...
go vet ./...
npm --prefix frontend test
```

### Build desktop application
```powershell
./scripts/build.ps1
```
This builds `frontend/dist/` and compiles `build/bin/gdtm.exe` via `wails build`.

### Development mode
```powershell
wails dev
```

### Package for Windows x64
```powershell
./scripts/package.ps1
```
This runs `npm ci && npm run build`, builds `build/bin/gdtm.exe` via `wails build -clean -platform windows/amd64 -ldflags "-s -w"`, and writes `build/bin/SHA256SUMS.txt`. Pass `-Installer` if NSIS (`makensis`) is installed.

## Local Data & Uninstalling

`gdtm` runs as a standalone executable and stores all local state (SQLite checkpoint database `gdtm.db` / WAL files and DPAPI-encrypted OAuth tokens) strictly under `%LOCALAPPDATA%\gdtm\`, plus temporary `.part` files in your chosen download directory for in-progress downloads. Deleting `gdtm.exe` and `%LOCALAPPDATA%\gdtm\` cleanly removes the application and its local data.

## Documentation

- [Architecture](docs/ARCHITECTURE.md)
- [Stabilization Log (R01–R12)](docs/stabilization-log.md)
- [OAuth Setup Guide](docs/OAUTH_SETUP.md)
- [User Guide](docs/USER_GUIDE.md)
- [Security Model](docs/SECURITY.md)
- [Third-Party Licenses](docs/THIRD_PARTY_LICENSES.md)
- [Release Notes](docs/RELEASE_NOTES.md)
- [T09 Test Report](docs/T09_TEST_REPORT.md)
- [Project Progress](docs/PROGRESS.md)
