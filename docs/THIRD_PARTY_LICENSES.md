# Third-Party Licenses & Project License

## Project License

The project license for `gdtm` is to be selected by the repository owner. No license (such as MIT or GPL) is assumed.

## Direct Go Dependencies (`go.mod`)

| Module | Version | Purpose |
|---|---|---|
| `github.com/wailsapp/wails/v2` | `v2.9.2` | Desktop application framework (WebView2) |
| `modernc.org/sqlite` | `v1.29.10` | Pure-Go SQLite driver |
| `github.com/google/uuid` | `v1.6.0` | Job UUID generation |
| `github.com/pkg/browser` | `v0.0.0-20240102092130-5ac0b6a4141c` | System browser launch for OAuth |
| `golang.org/x/sys` | `v0.48.0` | Windows DPAPI & mutex syscalls |

To inspect full license texts for all Go dependencies:
```powershell
go list -m -f '{{.Path}} {{.Version}} -> {{.Dir}}' all
```

## Direct Frontend Dependencies (`frontend/package.json`)

| Package | Version | Purpose |
|---|---|---|
| `react` / `react-dom` | `18.3.1` | UI rendering |
| `typescript` | `5.6.3` | Type checking (build-time) |
| `vite` / `@vitejs/plugin-react` | `5.4.11` / `4.3.4` | Bundler (build-time) |
| `vitest` / `@testing-library/react` / `jsdom` | `2.1.8` / `16.1.0` / `25.0.1` | Unit testing (build-time) |

To inspect frontend dependency licenses:
```powershell
cd frontend
npm ls --all
```
