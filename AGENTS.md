# Test placement

Keep the project root free of test files. Place Go tests beside the implementation in its owning package. Application and runner integration tests belong in `internal/app/`, and cross-package end-to-end tests belong in `internal/e2e/`. Keep shared static fixtures in `testdata/` and use temporary directories for runtime data.

Run the default suite with `go test ./...`. Use `go test ./internal/app` for application tests. Historical commands in the stabilization log that target `.` for app tests now target `./internal/app`, including runs with `-tags r01`.

# Local build verification

For every local application build, prepare frontend/dist first, then run `go test -race -count=1 ./...` from the repository root before compiling or packaging the desktop binary. Use the checked build script once it includes this gate. Check every native command's exit code. Stop on failure, timeout, a race report or an unavailable detector. Report the failing command, first actionable diagnostic and any unverified steps. Never silently substitute ordinary tests, suppress race reports or report a blocked build as passed. Fix in-scope failures and rerun the entire gate. Keep race instrumentation in tests only unless a diagnostic binary is requested.
