# Security Model (`gdtm`)

- **No Embedded Credentials:** No developer OAuth client secrets or tokens are embedded in the repository or compiled binaries.
- **No External Servers or Telemetry:** `gdtm` communicates only with Google OAuth (`accounts.google.com`, `oauth2.googleapis.com`) and Google Drive (`www.googleapis.com`).
- **Windows DPAPI Secret Storage:** OAuth client configuration, access/refresh tokens, and resumable upload session URIs are encrypted with Windows DPAPI (`CryptProtectData` / `CryptUnprotectData`, `CRYPTPROTECT_UI_FORBIDDEN`, current-user scope) before being stored in `%LOCALAPPDATA%\gdtm\gdtm.db`.
- **OAuth 2.0 PKCE S256:** Sign-in uses the system browser (never an embedded WebView), Authorization Code + PKCE S256, random `state`, and an ephemeral loopback listener bound strictly to `127.0.0.1`.
- **Redirect & Credential Protection:** `drive.Client` refuses cross-host redirects (`ErrCrossHostRedirect`) so `Authorization: Bearer` headers are never forwarded to untrusted hosts.
- **Redaction:** `integrity.Redact` and `Job.String()` / `Token.String()` strip bearer tokens, OAuth secrets, and resumable upload session URIs from logs, UI, and error messages.
- **Account Binding:** Jobs are bound to the Google Drive `permissionId`; resuming a job under a different Google account is rejected (`ErrAccountMismatch`).
