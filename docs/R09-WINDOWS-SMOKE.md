# Windows release smoke test

**NOT RUN. Separate approval is required before using real OAuth, Drive traffic or any account data.** This checklist uses an isolated Windows test profile, a disposable Google test account and disposable files. Confirm approval for the full Drive scope, a 128 MiB + 17 byte upload, a download and possible retries before starting. Do not touch an existing production profile.

## Prepare the candidate and test data

1. Use Windows x64 with WebView2, the approved candidate executable and its recorded SHA-256. Work from the repository root in PowerShell. Keep the session open across application restarts. Verify the executable hash against the approved build. Stop on a mismatch.
2. Verify native DPAPI with a synthetic value under this Windows account. The test checks ciphertext, round trip and rejection of tampering. Require exit code zero.

```powershell
$exe = (Resolve-Path .\build\bin\gdtm.exe).Path
(Get-FileHash -LiteralPath $exe -Algorithm SHA256).Hash
go test -count=1 -run '^TestDPAPIRoundTrip$' ./internal/platform
if ($LASTEXITCODE) { throw "DPAPI test failed" }
```

3. Create an isolated local source and an empty download directory. This script uses a 1 MiB buffer. Use only the new file named by $name.

```powershell
$ErrorActionPreference = 'Stop'
$tag = 'gdtm-' + [guid]::NewGuid().ToString('N')
$dir = Join-Path $env:TEMP $tag
$dest = Join-Path $dir 'download'
New-Item -ItemType Directory -Path $dir | Out-Null
New-Item -ItemType Directory -Path $dest | Out-Null
$name = "$tag.bin"
$src = Join-Path $dir $name
$bytes = New-Object byte[] (1MB)
$rng = [System.Security.Cryptography.RandomNumberGenerator]::Create()
$file = [IO.File]::Open($src, [IO.FileMode]::CreateNew)
try {
    foreach ($i in 1..128) {
        $rng.GetBytes($bytes)
        $file.Write($bytes, 0, $bytes.Length)
    }
    $rng.GetBytes($bytes)
    $file.Write($bytes, 0, 17)
} finally {
    $file.Dispose()
    $rng.Dispose()
}
$expected = (Get-FileHash -LiteralPath $src -Algorithm SHA256).Hash
$process = Start-Process -FilePath $exe -PassThru
```

## Exercise the desktop application

1. In the disposable account, create a unique My Drive folder named by $tag. Follow [OAuth setup](OAUTH_SETUP.md) for the test client. In **Settings**, paste only the disposable Desktop client JSON, choose **Import OAuth JSON**, then **Sign in with Google**. Complete consent in the system browser. Check the connected test account and successful **Google Drive** listing. Do not record client JSON, browser URLs, account identifiers, session URIs or database contents.
2. Set **Chunk size** to **4 MiB** and choose **Save Preferences**. In **Google Drive**, open the unique folder and select **Set as Upload Destination**. In **Transfers**, select **Upload files** and pick $src. Check that local activity and durable progress are separate.
3. Once confirmed bytes are positive and below the total, click **Pause**. Wait for **Paused** and note the exact confirmed count. If it completes too quickly, record the interruption scenario as NOT RUN. Use a slower approved connection for another attempt within the authorized budget.
4. Close the application normally. Run the commands below under the same Windows user. Do not clear the application database or reimport credentials.

```powershell
if (-not $process.WaitForExit(30000)) { throw "Application is still running" }
$process = Start-Process -FilePath $exe -PassThru
```

5. Check that the saved account can refresh the Drive listing and that the paused row shows the same confirmed count before resume. This exercises access to DPAPI-protected credentials and the stored session across process restart. Click **Resume** once. Require a matching digest in **History** and exactly one object with the expected name and size in the chosen folder. Do not accept an unverified result as a pass. Record expiry, reauthentication, duplicates or a mismatch as a failed or blocked check.
6. Refresh **Google Drive**, choose **Download** for that object, and select $dest. Wait for a verified completion. Independently compare both files with the preflight digest.

```powershell
$copy = Join-Path $dest $name
foreach ($path in @($src, $copy)) {
    if ((Get-Item -LiteralPath $path).Length -ne (128MB + 17)) { throw "Size mismatch" }
    if ((Get-FileHash -LiteralPath $path -Algorithm SHA256).Hash -ne $expected) {
        throw "SHA-256 mismatch"
    }
}
if (Get-ChildItem -LiteralPath $dest -Filter '*.part') { throw "Partial file remains" }
Write-Output 'Both files match the preflight SHA-256'
```

7. Record only the build hash, sanitized states, byte counts, digest comparison and pass/fail result. Choose **Disconnect** and close the application. Preserve failed evidence securely. Only remove the exact disposable artifacts if cleanup was separately authorized.
