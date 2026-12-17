# Test placement

Keep the project root free of test files. Place Go tests beside the implementation in its owning package. Application and runner integration tests belong in `internal/app/`, and cross-package end-to-end tests belong in `internal/e2e/`. Keep shared static fixtures in `testdata/` and use temporary directories for runtime data.

Run the default suite with `go test ./...`. Use `go test ./internal/app` for application tests. Historical commands in the stabilization log that target `.` for app tests now target `./internal/app`, including runs with `-tags r01`.
