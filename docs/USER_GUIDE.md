# User Guide (`gdtm` — Google Drive Transfer Manager)

Welcome to **gdtm**! This guide walks you through everything from first-time Google Cloud OAuth setup to daily large-file transfers, bandwidth throttling, and recovery.

---

## 1. Installation, System Tray & Single-Instance Behavior

- **Prerequisites:** Windows 11 x64 (or Windows 10 x64 with Microsoft Edge WebView2 Runtime).
- **Standalone executable:** Place `gdtm.exe` in any folder and double-click to launch. No installer is required.
- **System Tray:** Clicking the window close button (`X`) **hides `gdtm` to the Windows system tray** so active uploads, downloads, and hashing continue uninterrupted in the background.
  - Double-click the tray icon (or right-click → **Show**) to restore the window.
  - Right-click the tray icon → **Quit** to shut down `gdtm` cleanly.
- **Single-Instance Guard:** `gdtm` prevents launching a second copy at the same time to protect your SQLite checkpoint database.

---

## 2. First-Time Google Cloud OAuth Setup (Step-by-Step)

`gdtm` does **not** ship with built-in Google API keys. Instead, you create your own personal **Desktop app** OAuth 2.0 client in Google Cloud Console. This is **100% free** and does **not** require a credit card or billing account.

### Step 1: Create a Google Cloud Project
1. Open the [Google Cloud Console](https://console.cloud.google.com/) and sign in with your Google account.
2. Click the project dropdown at the top-left (next to the Google Cloud logo) and click **New Project**.
3. Enter a name (for example, `gdtm-personal`) and click **Create**.
4. Make sure your new project is selected in the top-left project dropdown.

### Step 2: Enable the Google Drive API
1. Open the left navigation menu (`☰`) → **APIs & Services → Library**.
2. Search for **`Google Drive API`**, click it, and click **Enable**.

### Step 3: Configure the OAuth Consent Screen
> Depending on when you visit Google Cloud Console, the menu may be labeled **APIs & Services → OAuth consent screen** or **Google Auth Platform** (**Branding / Audience / Data Access**). Both configure the same settings:

1. **App Information / Branding:**
   - **App name:** `gdtm` (or any name you like)
   - **User support email:** Select your email address
   - **Developer contact information:** Enter your email address
2. **Audience / User Type:**
   - Choose **External** (unless you have a Google Workspace organization and want **Internal**).
3. **Test Users (Very Important!):**
   - While your app is in **Testing** mode, **only listed Test users can sign in**.
   - Under **Audience → Test users** (or **OAuth consent screen → Test users**), click **+ Add users** and add **your own Google account email address**, then click **Save**.
   - *If you skip this step, signing in will fail with `Error 403: access_denied`.*
4. **Scopes / Data Access:**
   - Click **Add or remove scopes**, search for `https://www.googleapis.com/auth/drive` (full Google Drive access), check it, and click **Update → Save**.

### Step 4: Create a Desktop App OAuth Client & Download JSON
1. Go to **APIs & Services → Credentials** (or **Google Auth Platform → Clients**).
2. Click **+ Create Credentials → OAuth client ID**.
3. For **Application type**, select **Desktop app** *(do **not** choose Web application)*.
4. Name it (e.g., `gdtm-desktop`) and click **Create**.
5. In the confirmation popup, click **Download JSON** (you can also download it anytime from the Credentials list).

### Step 5: Import JSON & Sign In Inside `gdtm`
1. Open `gdtm` and click **Settings** (top-right).
2. Open the downloaded `.json` file in Notepad, copy its entire contents, and paste it into the **Account & OAuth** text box.
3. Click **Import OAuth JSON**.
4. Click **Sign in with Google**. Your default browser will open.
5. **Normal "Unverified App" Warning:** Because this is your own personal Testing-mode project, Google will show *"Google hasn't verified this app"*.
   - Click **Continue** (or **Advanced → Go to gdtm (unsafe)**).
   - Check the box granting Google Drive access and click **Continue**.
6. Once the browser says you can close the tab, return to `gdtm` — the top-right pill will show **Connected • your-email**.

> **Note on 7-Day Testing Token Expiry:** For personal projects in **Testing** status, Google expires refresh tokens after **7 days**. When that happens, `gdtm` pauses transfers cleanly without losing any progress — simply click **Sign in with Google** again with the same account and click **Resume**.

---

## 3. Uploading & Downloading Files

- **Upload:**
  - Drag and drop files directly onto the **Transfers** tab, or click **↑ Upload files**.
  - `gdtm` streams directly from disk without making a temporary copy.
- **Download:**
  - Open the **Google Drive** tab, select one or more files, and click **Download** (or **Download selected (N)**).
  - Before starting, `gdtm` checks local free disk space and FAT32 4 GiB limits.
  - If a file with the same name already exists in your destination folder, single-file downloads prompt you to **Rename & Download**, **Replace Existing**, or **Cancel**. Batch downloads follow your configured **Batch download conflict policy** in **Settings** (`Auto-rename`, `Skip`, or `Replace` with batch-scoped file identity verification) and report exact `queued / skipped / rejected / unattempted` counts.
  - Downloads write to `<filename>.<jobId>.part`, verify content under a protected Windows NTFS handle, and atomically rename to the final filename only after checksum verification passes.

---

## 4. Google Drive Explorer

- **Search & Highlight:** Type in **Search in this folder...** to filter by filename; matching substrings are highlighted in bold.
- **Sort:** Use the sort dropdown (`Name (A–Z)`, `Name (Z–A)`, `Largest`, `Smallest`, `Newest modified`, `Oldest modified`).
- **Multi-Select:** Use `Click`, `Ctrl+Click`, `Shift+Click`, `Ctrl+A`, or drag a selection box (marquee) to select multiple files for batch download or trashing.
- **On-Demand Preview:** Click the **eye icon** on supported files (images, videos, PDFs, Docs) to fetch a single thumbnail on demand. Use `←` / `→` arrow keys to browse other previewable files in the folder, and `Esc` to close.
- **Right-Click Context Menu:**
  - **On a file:** `Preview`, `Download` / `Download selected (N)`, `Open in Google Drive`, `Rename`, `Move to trash`.
  - **On a folder:** `Open folder`, `Set as Upload Destination`, `Rename`, `Move to trash`.
  - **On empty space:** `New folder`, `Set as Upload Destination`, `Refresh`.
- **Persistent Upload Destination:** Setting an upload destination remembers that folder across restarts. If the folder is later deleted or inaccessible, `gdtm` automatically falls back to `My Drive`.

---

## 5. Transfers, Queue, Speed Graph & History

- **Transfers:** Runs small files (`<= 4 MiB` by default) in bounded parallel (default `4` concurrent slots) and larger files exclusively in strict FIFO order. Shows server-confirmed progress + live buffered local I/O, 1-second live ETA countdown, `Pause`, `Resume`, `Cancel`, `Remove`, and `Details`.
- **Queue Tab:** Visualizes the live FIFO pipeline (`Dequeue ← Front/Head ... Back/Tail ← Enqueue`), multi-active execution slots, global `Pause all` / `Resume all`, bulk `Cancel` / `Remove` / `Clear queue` (paused-only safety gate), and safe `Queued`/`Paused` reordering.
- **Speed Tab:** Global upload/download throughput chart with `1 min`, `5 min`, `30 min`, and `3 hours` windows and hover inspection.
- **History Tab:** Displays **Lifetime Statistics** (`Total Uploaded`, `Total Downloaded`, `Completed Transfers`), `Date` column, keyword search, Direction/Status filters, Unicode sorting, bulk delete, and a copyable `Details` modal.

---

## 6. Settings, Concurrency, Bandwidth Throttle & Local Data

- **Parallel Small Files & Retry Policy (`v1.4.0`):** Configure `Max concurrent small files` (`1–16`, default `4`), `Parallel file size threshold` (`1–64 MiB`, default `4 MiB`), `Max request retries` (`0–8`, default `3`), and retry backoff bounds (`Retry base` `1–10s`, `Retry cap` `1–300s`).
- **Upload / Download Speed Limit:** Cap upload and download speeds independently (`KiB/s` or `MiB/s`, `0` = Unlimited). Changes apply immediately to active transfers; an amber **Throttle** badge appears in **Transfers** when active.
- **Units & Formatting:** Configure `Unit system` (`IEC` vs `SI`), `Size unit`, `Speed unit`, `Percent/Byte/Speed precision`, `ETA format`, `Digit grouping (1,000 vs 1000)`, `Chunk size` (`4–256 MiB`, new jobs only), `Batch download conflict policy`, `Queue completion notifications`, `Theme` (`System`/`Dark`/`Light`), and `Animate numbers (rolling counter)` (default off).
- **Local Data:** Click **Open data folder** to inspect `%LOCALAPPDATA%\gdtm\`, or **Clear local data** (with confirmation; requires no active transfers and no unresolved recovery journals/cleanup items) to reset everything and sign out without affecting your Google Drive files or completed downloads.
- **About:** View the current version and click **Check for updates** to check GitHub Releases.

---

## 7. Troubleshooting

| Issue | Cause & Fix |
|---|---|
| `Error 403: access_denied` during Sign In | Your Google account email was not added under **Test users** in Google Cloud Console. Add it and retry. |
| `redirect_uri_mismatch` | Your OAuth Client ID was created as **Web application** instead of **Desktop app**. Create a **Desktop app** client and re-import its JSON. |
| Disconnected / `401 invalid_grant` | Testing-mode 7-day token expired or was revoked. Click **Sign in with Google** with the **same** account, then **Resume** paused jobs. |
| Window disappeared when clicking `X` | `gdtm` minimized to the Windows system tray. Double-click the tray icon to restore it, or right-click → **Quit** to exit. |
| Upload `session_expired` | Google Drive resumable upload sessions expire after ~7 days of inactivity. Click **Restart** to approve restarting from byte 0. |
| Replacement / Cleanup `Recovery Required` | A download replacement or cleanup was interrupted mid-flight (e.g., crash or third-party file appeared at the destination). `gdtm` preserves all candidate files (original backup, `.part`, and destination) and blocks unsafe job removal or `Clear local data` until the conflict is inspected and resolved. |
