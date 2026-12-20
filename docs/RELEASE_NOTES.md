# Release Notes — `gdtm v1.3.0`

**Date:** 2026-12-20  
**Target:** Windows 11 x64 (`windows/amd64`)

`gdtm v1.3.0` adds a dedicated `Queue` tab with live FIFO pipeline visualization, global and bulk queue management with paused-only safety gates, safe queue reordering, configurable batch download conflict policies, queue completion notifications, and comprehensive Google Drive Explorer reliability fixes.

## Highlights

- **Dedicated `Queue` Tab & FIFO Pipeline Visualization:** Live summary cards (`Queue Items`, `Runnable Remaining`, `Queue Progress`), a FIFO `Dequeue ← Front/Head ... Back/Tail ← Enqueue` pipeline strip, and `Runnable` / `On Hold` / `All` order filters.
- **Global & Bulk Queue Controls:** `Pause all` / `Resume all` actions and single-transaction bulk `Cancel` / `Remove` / `Clear queue` with confirmation modals and a paused-only safety gate.
- **Unified `PaginationBar` with Direct Page Jump:** Shared pagination (`First`, `Prev`, `Page [input] / N [Go]`, `Next`, `Last`) across `Transfers` (20/page), `Queue` (20/page), `History` (20/page), and `Google Drive` (50/page).
- **Safe Queue Reordering:** Reorder `Queued` and `Paused` transfers (`↑` / `↓`) backed by SQLite `queue_order` while strictly protecting active/in-flight transfers.
- **Configurable Batch Download Conflict Policy:** Choose `Auto-rename (default)`, `Skip existing files`, or `Replace existing files` in `Settings` for multi-file Drive downloads.
- **Queue Completion Notifications:** Flash the Windows taskbar (`FlashWindowEx`), update the tray tooltip, show an in-app completion toast, and optionally play the Windows system notification chime (`MessageBeep`), configurable in `Settings`.
- **Google Drive Explorer Reliability:** Full multi-page folder loading (`pageSize=1000` + `nextPageToken`), folder and ancestor-chain Trash validation to prevent ghost uploads, stale-response and rapid-click duplicate-breadcrumb guards, partial-failure refresh in multi-trash, Drive `capabilities` enforcement (`canAddChildren`, `canRename`, `canTrash`), and a bounded 40-item LRU thumbnail cache cleared on account switch.

## Reproducible Build

```powershell
./scripts/package.ps1
```

Produces `build/bin/gdtm.exe` and `build/bin/SHA256SUMS.txt`.
