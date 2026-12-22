import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { App } from "./App";
import { BackendAPI } from "./api";

afterEach(() => {
  cleanup();
});

function makeMockAPI(overrides: Partial<BackendAPI> = {}): BackendAPI {
  return {
    subscribeTransfers: vi.fn(() => () => {}),
    subscribeFileDrop: vi.fn(() => () => {}),
    getAuthStatus: vi.fn().mockResolvedValue({ connected: false }),
    importOAuthClientJSON: vi.fn().mockResolvedValue(undefined),
    signIn: vi.fn().mockResolvedValue({ connected: true, displayEmail: "u@example.com" }),
    disconnect: vi.fn().mockResolvedValue(undefined),
    listDriveFolder: vi.fn().mockResolvedValue({ entries: [], nextPageToken: "" }),
    createDriveFolder: vi.fn(),
    renameDriveEntry: vi.fn(),
    trashDriveEntry: vi.fn().mockResolvedValue(undefined),
    getDriveThumbnail: vi.fn().mockResolvedValue({ dataUrl: "data:image/png;base64,AA==", mimeType: "image/png" }),
    openDriveFile: vi.fn().mockResolvedValue(undefined),
    openDataFolder: vi.fn().mockResolvedValue(undefined),
    clearLocalData: vi.fn().mockResolvedValue(undefined),
    appInfo: vi.fn().mockResolvedValue({ name: "gdtm", version: "1.0.0", status: "ready" }),
    checkForUpdates: vi.fn().mockResolvedValue({
      currentVersion: "1.0.0",
      latestVersion: "1.0.0",
      hasUpdate: false,
      releaseUrl: "https://github.com/KnightChaser/gdtm/releases/latest",
      checkedAt: "2026-12-19 22:00:00"
    }),
    openExternalURL: vi.fn().mockResolvedValue(undefined),
    getLifetimeStats: vi.fn().mockResolvedValue({
      uploadedBytes: 0,
      downloadedBytes: 0,
      uploadedFiles: 0,
      downloadedFiles: 0,
      totalFiles: 0,
      uploadedText: "0 B",
      downloadedText: "0 B"
    }),
    pickLocalFiles: vi.fn().mockResolvedValue([]),
    pickLocalDirectory: vi.fn().mockResolvedValue(""),
    enqueueUpload: vi.fn(),
    enqueueDownload: vi.fn(),
    checkDownloadConflict: vi.fn().mockResolvedValue({ exists: false, targetPath: "" }),
    enqueueDownloadWithPolicy: vi.fn(),
    listJobs: vi.fn().mockResolvedValue([]),
    pauseJob: vi.fn().mockResolvedValue(undefined),
    restartExpiredUpload: vi.fn().mockResolvedValue(undefined),
    acknowledgeUnverified: vi.fn().mockResolvedValue(undefined),
    resumeJob: vi.fn().mockResolvedValue(undefined),
    cancelJob: vi.fn().mockResolvedValue(undefined),
    removeJob: vi.fn().mockResolvedValue(undefined),
    cancelJobs: vi.fn().mockResolvedValue(undefined),
    removeJobs: vi.fn().mockResolvedValue(undefined),
    pauseAllJobs: vi.fn().mockResolvedValue(undefined),
    resumeAllJobs: vi.fn().mockResolvedValue(undefined),
    moveJob: vi.fn().mockResolvedValue(undefined),
    getPreferences: vi.fn().mockResolvedValue({
      unitSystem: "iec",
      speedUnit: "mib_s",
      percentPrecision: 2,
      bytePrecision: 2,
      speedPrecision: 2,
      localeGrouping: true,
      etaFormat: "hhmmss",
      chunkSizeBytes: 64 * 1024 * 1024,
      theme: "system"
    }),
    savePreferences: vi.fn().mockResolvedValue(undefined),
    ...overrides
  };
}

describe("App", () => {
  it("renders disconnected default state with no fake progress", async () => {
    const api = makeMockAPI();
    render(<App api={api} />);

    await waitFor(() => expect(screen.getByText("Not connected")).toBeTruthy());
    expect(screen.getByText("No active transfers queued.")).toBeTruthy();
  });

  it("renders real backend job snapshot and saves preferences", async () => {
    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      listJobs: vi.fn().mockResolvedValue([
        {
          id: "j1",
          revision: 1,
          direction: "upload",
          originalName: "backup.img",
          localPath: "D:\\Backups\\backup.img",
          state: "Transferring",
          totalBytes: "322122547200",
          confirmedBytes: "220331822285",
          inFlightBytes: 0,
          activityText: "0 B",
          percentText: "68.40%",
          percentValue: 68.4,
          fractionText: "205.20 / 300.00 GiB",
          speedText: "28.40 MiB/s",
          etaText: "00:56:58",
          chunkSizeText: "64 MiB",
          chunksText: "3283 / 4800",
          currentChunkText: "3284",
          checkpointText: "12:00:00",
          retryCount: 0
        }
      ])
    });
    render(<App api={api} />);

    await waitFor(() => expect(screen.getByText("205.20 / 300.00 GiB")).toBeTruthy());
    expect(screen.getByText("Connected • owner@example.com")).toBeTruthy();

    fireEvent.click(screen.getAllByText("Settings")[0]);
    fireEvent.click(screen.getByText("Save Preferences"));
    await waitFor(() => expect(api.savePreferences).toHaveBeenCalledTimes(1));
  });

  it("shows active throttle badge and max speed indicator when bandwidth limit is set", async () => {
    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      getPreferences: vi.fn().mockResolvedValue({
        unitSystem: "iec",
        speedUnit: "mib_s",
        percentPrecision: 2,
        bytePrecision: 2,
        speedPrecision: 2,
        localeGrouping: true,
        etaFormat: "hhmmss",
        chunkSizeBytes: 64 * 1024 * 1024,
        uploadLimitBps: 4 * 1024 * 1024,
        downloadLimitBps: 0,
        theme: "system"
      }),
      listJobs: vi.fn().mockResolvedValue([
        {
          id: "j-limit",
          revision: 1,
          direction: "upload",
          originalName: "throttled.bin",
          localPath: "D:\\throttled.bin",
          state: "Transferring",
          totalBytes: "104857600",
          confirmedBytes: "52428800",
          inFlightBytes: 0,
          activityText: "0 B",
          percentText: "50.00%",
          percentValue: 50,
          fractionText: "50.00 / 100.00 MiB",
          speedText: "3.95 MiB/s",
          speedLimitText: "4.00 MiB/s",
          etaText: "00:00:13",
          chunkSizeText: "64 MiB",
          chunksText: "1 / 2",
          currentChunkText: "2",
          checkpointText: "12:00:00",
          retryCount: 0
        }
      ])
    });

    render(<App api={api} />);
    await waitFor(() => expect(screen.getByText(/Throttle:/)).toBeTruthy());
    expect(screen.getAllByText(/\(4\.00 MiB\/s max\)/).length).toBeGreaterThanOrEqual(1);
  });

  it("filters Drive folder by filename and navigates preview modal with keyboard", async () => {
    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      listDriveFolder: vi.fn().mockResolvedValue({
        entries: [
          {
            id: "f1",
            name: "alpha.png",
            mimeType: "image/png",
            size: 2048,
            modifiedTime: "2026-12-19T10:00:00Z",
            canDownload: true,
            isFolder: false,
            isGoogleNative: false,
            isShortcut: false,
            hasThumbnail: true
          },
          {
            id: "f2",
            name: "beta.jpg",
            mimeType: "image/jpeg",
            size: 4096,
            modifiedTime: "2026-12-19T11:00:00Z",
            canDownload: true,
            isFolder: false,
            isGoogleNative: false,
            isShortcut: false,
            hasThumbnail: true
          },
          {
            id: "f3",
            name: "archive.7z",
            mimeType: "application/x-7z-compressed",
            size: 8192,
            modifiedTime: "2026-12-19T12:00:00Z",
            canDownload: true,
            isFolder: false,
            isGoogleNative: false,
            isShortcut: false,
            hasThumbnail: false
          }
        ],
        nextPageToken: ""
      })
    });

    render(<App api={api} />);
    await waitFor(() => expect(screen.getByText(/Connected/)).toBeTruthy());
    fireEvent.click(screen.getByText("Google Drive"));
    fireEvent.click(screen.getByText("Refresh"));
    await waitFor(() => expect(screen.getByText("alpha.png")).toBeTruthy());

    const searchInput = screen.getByPlaceholderText("Search in this folder...");
    fireEvent.change(searchInput, { target: { value: "beta" } });
    expect(screen.queryByText("alpha.png")).toBeNull();
    const highlighted = document.querySelector("strong.search-match");
    expect(highlighted?.textContent).toBe("beta");

    fireEvent.change(searchInput, { target: { value: "" } });
    const previewButtons = screen.getAllByRole("button", { name: "Preview" });
    expect(previewButtons).toHaveLength(2);

    fireEvent.click(previewButtons[0]);
    await waitFor(() => expect(api.getDriveThumbnail).toHaveBeenCalledWith("f1"));
    await waitFor(() => expect(screen.getByAltText("alpha.png")).toBeTruthy());

    fireEvent.keyDown(window, { key: "ArrowRight" });
    await waitFor(() => expect(api.getDriveThumbnail).toHaveBeenCalledWith("f2"));
    await waitFor(() => expect(screen.getByAltText("beta.jpg")).toBeTruthy());

    fireEvent.keyDown(window, { key: "Escape" });
    await waitFor(() => expect(screen.queryByAltText("beta.jpg")).toBeNull());
  });

  it("auto-navigates to saved upload destination on startup and falls back to root on failure", async () => {
    const listDriveFolder = vi.fn().mockImplementation((folderID: string) => {
      if (folderID === "folder-99") {
        return Promise.reject(new Error("not found"));
      }
      return Promise.resolve({ entries: [], nextPageToken: "" });
    });
    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      getPreferences: vi.fn().mockResolvedValue({
        unitSystem: "iec",
        speedUnit: "mib_s",
        percentPrecision: 2,
        bytePrecision: 2,
        speedPrecision: 2,
        localeGrouping: true,
        etaFormat: "hhmmss",
        chunkSizeBytes: 64 * 1024 * 1024,
        uploadDestId: "folder-99",
        uploadDestPath: "My Drive / Projects",
        uploadDestBreadcrumbs: [
          { id: "root", name: "My Drive" },
          { id: "folder-99", name: "Projects" }
        ],
        theme: "system"
      }),
      listDriveFolder
    });

    render(<App api={api} />);
    await waitFor(() => expect(listDriveFolder).toHaveBeenCalledWith("folder-99", ""));
    await waitFor(() => expect(listDriveFolder).toHaveBeenCalledWith("root", ""));
    await waitFor(() => expect(screen.getByText("Destination: My Drive")).toBeTruthy());
  });

  it("sorts Drive entries and creates a new folder", async () => {
    const createDriveFolder = vi.fn().mockResolvedValue({
      id: "new-1",
      name: "Reports",
      mimeType: "application/vnd.google-apps.folder",
      size: 0,
      modifiedTime: "2026-12-20T00:00:00Z",
      canDownload: false,
      isFolder: true,
      isGoogleNative: false,
      isShortcut: false
    });
    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      createDriveFolder,
      listDriveFolder: vi.fn().mockResolvedValue({
        entries: [
          {
            id: "f-small",
            name: "a-small.txt",
            mimeType: "text/plain",
            size: 100,
            modifiedTime: "2026-12-19T10:00:00Z",
            canDownload: true,
            isFolder: false,
            isGoogleNative: false,
            isShortcut: false
          },
          {
            id: "f-large",
            name: "z-large.bin",
            mimeType: "application/octet-stream",
            size: 50000,
            modifiedTime: "2026-12-19T11:00:00Z",
            canDownload: true,
            isFolder: false,
            isGoogleNative: false,
            isShortcut: false
          }
        ],
        nextPageToken: ""
      })
    });

    render(<App api={api} />);
    await waitFor(() => expect(screen.getByText(/Connected/)).toBeTruthy());
    fireEvent.click(screen.getByText("Google Drive"));
    fireEvent.click(screen.getByText("Refresh"));
    await waitFor(() => expect(screen.getByText("a-small.txt")).toBeTruthy());

    fireEvent.change(screen.getByLabelText("Sort Drive items"), { target: { value: "size_desc" } });
    const rows = Array.from(document.querySelectorAll("tbody tr"));
    expect(rows[0].textContent).toContain("z-large.bin");

    fireEvent.click(screen.getByText("+ New Folder"));
    fireEvent.change(screen.getByPlaceholderText("Folder name..."), { target: { value: "Reports" } });
    fireEvent.click(screen.getByText("Create"));
    await waitFor(() => expect(createDriveFolder).toHaveBeenCalledWith("root", "Reports"));
  });

  it("opens right-click context menu to rename and move Drive file to trash", async () => {
    const renameDriveEntry = vi.fn().mockResolvedValue({
      id: "f-1",
      name: "renamed.txt",
      mimeType: "text/plain",
      size: 100,
      modifiedTime: "2026-12-19T10:00:00Z",
      canDownload: true,
      isFolder: false,
      isGoogleNative: false,
      isShortcut: false
    });
    const trashDriveEntry = vi.fn().mockResolvedValue(undefined);
    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      renameDriveEntry,
      trashDriveEntry,
      listDriveFolder: vi.fn().mockResolvedValue({
        entries: [
          {
            id: "f-1",
            name: "draft.txt",
            mimeType: "text/plain",
            size: 100,
            modifiedTime: "2026-12-19T10:00:00Z",
            canDownload: true,
            isFolder: false,
            isGoogleNative: false,
            isShortcut: false
          }
        ],
        nextPageToken: ""
      })
    });

    render(<App api={api} />);
    await waitFor(() => expect(screen.getByText(/Connected/)).toBeTruthy());
    fireEvent.click(screen.getByText("Google Drive"));
    fireEvent.click(screen.getByText("Refresh"));
    await waitFor(() => expect(screen.getByText("draft.txt")).toBeTruthy());

    const row = document.querySelector("tbody tr")!;
    fireEvent.contextMenu(row);
    fireEvent.click(screen.getByRole("menuitem", { name: "Rename" }));
    const input = screen.getByDisplayValue("draft.txt");
    fireEvent.change(input, { target: { value: "renamed.txt" } });
    fireEvent.click(screen.getByRole("button", { name: "Rename" }));
    await waitFor(() => expect(renameDriveEntry).toHaveBeenCalledWith("f-1", "renamed.txt"));

    fireEvent.contextMenu(document.querySelector("tbody tr")!);
    fireEvent.click(screen.getByRole("menuitem", { name: "Move to trash" }));
    fireEvent.click(screen.getByRole("button", { name: "Move to trash" }));
    await waitFor(() => expect(trashDriveEntry).toHaveBeenCalledWith("f-1"));
  });

  it("renders Task Queue summary and FIFO pipeline chips and selects queued job on click", async () => {
    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      listJobs: vi.fn().mockResolvedValue([
        {
          id: "q1",
          revision: 1,
          direction: "upload",
          originalName: "first.bin",
          localPath: "D:\\first.bin",
          state: "Transferring",
          totalBytes: "10485760",
          confirmedBytes: "5242880",
          inFlightBytes: 0,
          activityText: "0 B",
          percentText: "50.00%",
          percentValue: 50,
          fractionText: "5.00 / 10.00 MiB",
          speedText: "5.00 MiB/s",
          etaText: "00:00:01",
          chunkSizeText: "4 MiB",
          chunksText: "1 / 3",
          currentChunkText: "2",
          checkpointText: "12:00:00",
          retryCount: 0
        },
        {
          id: "q2",
          revision: 1,
          direction: "download",
          originalName: "second.zip",
          localPath: "D:\\second.zip",
          state: "Queued",
          totalBytes: "20971520",
          confirmedBytes: "0",
          inFlightBytes: 0,
          activityText: "0 B",
          percentText: "0.00%",
          percentValue: 0,
          fractionText: "0.00 / 20.00 MiB",
          speedText: "—",
          etaText: "—",
          chunkSizeText: "4 MiB",
          chunksText: "0 / 5",
          currentChunkText: "1",
          checkpointText: "—",
          retryCount: 0
        }
      ])
    });

    render(<App api={api} />);
    fireEvent.click(screen.getByRole("button", { name: /^Queue/ }));
    await waitFor(() => expect(screen.getByLabelText("Task queue overview")).toBeTruthy());
    expect(screen.getByText("Front / Head")).toBeTruthy();
    expect(screen.getByText("Back / Tail")).toBeTruthy();
    expect(screen.getAllByText("Dequeue").length).toBeGreaterThanOrEqual(1);
    expect(screen.getByText("Enqueue")).toBeTruthy();
    const secondCell = document.querySelector(".queue-cell.is-front")!;
    fireEvent.click(secondCell);
    await waitFor(() => expect(screen.getByLabelText("Active transfer")).toBeTruthy());
  });

  it("requires paused state for bulk remove/cancel and supports Pause all / Resume all", async () => {
    const cancelJobs = vi.fn().mockResolvedValue(undefined);
    const removeJobs = vi.fn().mockResolvedValue(undefined);
    const pauseAllJobs = vi.fn().mockResolvedValue(undefined);
    const resumeAllJobs = vi.fn().mockResolvedValue(undefined);
    let currentJobs = [
      {
        id: "b1",
        revision: 1,
        direction: "upload",
        originalName: "one.bin",
        localPath: "D:\\one.bin",
        state: "Transferring",
        totalBytes: "100",
        confirmedBytes: "50",
        inFlightBytes: 0,
        activityText: "0 B",
        percentText: "50%",
        percentValue: 50,
        fractionText: "50 / 100 B",
        speedText: "10 B/s",
        etaText: "00:00:05",
        chunkSizeText: "100 B",
        chunksText: "0 / 1",
        currentChunkText: "1",
        checkpointText: "—",
        retryCount: 0
      },
      {
        id: "b2",
        revision: 1,
        direction: "upload",
        originalName: "two.bin",
        localPath: "D:\\two.bin",
        state: "Queued",
        totalBytes: "100",
        confirmedBytes: "0",
        inFlightBytes: 0,
        activityText: "0 B",
        percentText: "0%",
        percentValue: 0,
        fractionText: "0 / 100 B",
        speedText: "—",
        etaText: "—",
        chunkSizeText: "100 B",
        chunksText: "0 / 1",
        currentChunkText: "1",
        checkpointText: "—",
        retryCount: 0
      }
    ];
    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      cancelJobs,
      removeJobs,
      pauseAllJobs,
      resumeAllJobs,
      listJobs: vi.fn().mockImplementation(() => Promise.resolve(currentJobs))
    });

    render(<App api={api} />);
    await waitFor(() => expect(screen.getByLabelText("Select all transfers")).toBeTruthy());
    expect((screen.getByText("Clear queue") as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByText("Cancel all") as HTMLButtonElement).disabled).toBe(true);

    currentJobs = currentJobs.map((j) => ({ ...j, state: "Paused" }));
    fireEvent.click(screen.getByText("Pause all"));
    await waitFor(() => expect(pauseAllJobs).toHaveBeenCalledTimes(1));
    await waitFor(() => expect((screen.getByText("Clear queue") as HTMLButtonElement).disabled).toBe(false));

    fireEvent.click(screen.getByText("Resume all"));
    await waitFor(() => expect(resumeAllJobs).toHaveBeenCalledTimes(1));

    fireEvent.click(screen.getByText("Cancel all"));
    fireEvent.click(screen.getByText("Confirm Cancel"));
    await waitFor(() => expect(cancelJobs).toHaveBeenCalledWith(["b1", "b2"]));

    fireEvent.click(screen.getByLabelText("Select all transfers"));
    fireEvent.click(screen.getByText("Remove selected (2)"));
    fireEvent.click(screen.getByText("Confirm Remove"));
    await waitFor(() => expect(removeJobs).toHaveBeenCalledWith(["b1", "b2"]));
  });

  it("includes subfolder in saved path when setting upload destination from folder context menu", async () => {
    const savePreferences = vi.fn().mockResolvedValue(undefined);
    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      savePreferences,
      listDriveFolder: vi.fn().mockResolvedValue({
        entries: [
          {
            id: "sub-1",
            name: "Backups",
            mimeType: "application/vnd.google-apps.folder",
            size: 0,
            modifiedTime: "2026-12-19T10:00:00Z",
            canDownload: false,
            isFolder: true,
            isGoogleNative: false,
            isShortcut: false
          }
        ],
        nextPageToken: ""
      })
    });

    render(<App api={api} />);
    await waitFor(() => expect(screen.getByText(/Connected/)).toBeTruthy());
    fireEvent.click(screen.getByText("Google Drive"));
    fireEvent.click(screen.getByText("Refresh"));
    await waitFor(() => expect(screen.getByText(/Backups/)).toBeTruthy());

    fireEvent.contextMenu(document.querySelector("tbody tr")!);
    fireEvent.click(screen.getByRole("menuitem", { name: "Set as Upload Destination" }));
    await waitFor(() =>
      expect(savePreferences).toHaveBeenCalledWith(
        expect.objectContaining({
          uploadDestId: "sub-1",
          uploadDestPath: "My Drive / Backups",
          uploadDestBreadcrumbs: [
            { id: "root", name: "My Drive" },
            { id: "sub-1", name: "Backups" }
          ]
        })
      )
    );
  });

  it("toggles animateNumbers preference (default off) and renders animated metrics safely", async () => {
    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      listJobs: vi.fn().mockResolvedValue([
        {
          id: "j-anim",
          revision: 1,
          direction: "upload",
          originalName: "anim.bin",
          localPath: "D:\\anim.bin",
          state: "Transferring",
          totalBytes: "104857600",
          confirmedBytes: "52428800",
          inFlightBytes: 0,
          activityText: "0 B",
          percentText: "50.00%",
          percentValue: 50,
          fractionText: "50.00 / 100.00 MiB",
          speedText: "10.00 MiB/s",
          etaText: "00:00:05",
          chunkSizeText: "64 MiB",
          chunksText: "1 / 2",
          currentChunkText: "2",
          checkpointText: "12:00:00",
          retryCount: 0
        }
      ])
    });

    render(<App api={api} />);
    await waitFor(() => expect(screen.getAllByText("50.00%").length).toBeGreaterThanOrEqual(1));

    fireEvent.click(screen.getAllByText("Settings")[0]);
    const checkbox = screen.getByLabelText("Animate numbers (rolling counter)") as HTMLInputElement;
    expect(checkbox.checked).toBe(false);
    fireEvent.click(checkbox);
    expect(checkbox.checked).toBe(true);
    fireEvent.click(screen.getByText("Save Preferences"));
    await waitFor(() =>
      expect(api.savePreferences).toHaveBeenCalledWith(expect.objectContaining({ animateNumbers: true }))
    );
  });

  it("paginates Transfers at 20 items per page and supports direct page jump", async () => {
    const jobs = Array.from({ length: 25 }, (_, i) => ({
      id: `t-${i + 1}`,
      revision: 1,
      direction: "upload" as const,
      originalName: `item-${String(i + 1).padStart(2, "0")}.bin`,
      localPath: `D:\\item-${i + 1}.bin`,
      state: "Queued" as const,
      totalBytes: "1048576",
      confirmedBytes: "0",
      inFlightBytes: 0,
      activityText: "0 B",
      percentText: "0.00%",
      percentValue: 0,
      fractionText: "0 / 1.00 MiB",
      speedText: "—",
      etaText: "—",
      chunkSizeText: "4 MiB",
      chunksText: "0 / 1",
      currentChunkText: "1",
      checkpointText: "—",
      retryCount: 0
    }));

    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      listJobs: vi.fn().mockResolvedValue(jobs)
    });

    render(<App api={api} />);
    await waitFor(() => expect(screen.getByText("Showing 1–20 of 25")).toBeTruthy());
    expect(screen.getByText("item-20.bin")).toBeTruthy();
    expect(screen.queryByText("item-21.bin")).toBeNull();

    const pageInput = screen.getByLabelText("Page number") as HTMLInputElement;
    fireEvent.change(pageInput, { target: { value: "2" } });
    fireEvent.click(screen.getByRole("button", { name: "Go" }));

    await waitFor(() => expect(screen.getByText("Showing 21–25 of 25")).toBeTruthy());
    expect(screen.getByText("item-21.bin")).toBeTruthy();
    expect(screen.queryByText("item-20.bin")).toBeNull();
  });

  it("reorders Queued jobs in Queue tab and protects active Transferring job", async () => {
    const moveJob = vi.fn().mockResolvedValue(undefined);
    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      moveJob,
      listJobs: vi.fn().mockResolvedValue([
        {
          id: "active-1",
          revision: 1,
          direction: "upload",
          originalName: "running.bin",
          localPath: "D:\\running.bin",
          state: "Transferring",
          totalBytes: "1048576",
          confirmedBytes: "524288",
          inFlightBytes: 0,
          activityText: "0 B",
          percentText: "50.00%",
          percentValue: 50,
          fractionText: "0.50 / 1.00 MiB",
          speedText: "1.00 MiB/s",
          etaText: "00:00:01",
          chunkSizeText: "4 MiB",
          chunksText: "1 / 2",
          currentChunkText: "2",
          checkpointText: "12:00:00",
          retryCount: 0
        },
        {
          id: "q-1",
          revision: 1,
          direction: "upload",
          originalName: "queued-a.bin",
          localPath: "D:\\queued-a.bin",
          state: "Queued",
          totalBytes: "1048576",
          confirmedBytes: "0",
          inFlightBytes: 0,
          activityText: "0 B",
          percentText: "0.00%",
          percentValue: 0,
          fractionText: "0 / 1.00 MiB",
          speedText: "—",
          etaText: "—",
          chunkSizeText: "4 MiB",
          chunksText: "0 / 1",
          currentChunkText: "1",
          checkpointText: "—",
          retryCount: 0
        },
        {
          id: "q-2",
          revision: 1,
          direction: "upload",
          originalName: "queued-b.bin",
          localPath: "D:\\queued-b.bin",
          state: "Queued",
          totalBytes: "1048576",
          confirmedBytes: "0",
          inFlightBytes: 0,
          activityText: "0 B",
          percentText: "0.00%",
          percentValue: 0,
          fractionText: "0 / 1.00 MiB",
          speedText: "—",
          etaText: "—",
          chunkSizeText: "4 MiB",
          chunksText: "0 / 1",
          currentChunkText: "1",
          checkpointText: "—",
          retryCount: 0
        }
      ])
    });

    render(<App api={api} />);
    fireEvent.click(screen.getByRole("button", { name: /^Queue/ }));
    await waitFor(() => expect(screen.getByLabelText("Move queued-b.bin up")).toBeTruthy());

    expect(screen.queryByLabelText("Move running.bin up")).toBeNull();
    expect(screen.queryByLabelText("Move running.bin down")).toBeNull();
    expect(screen.getByText("Running")).toBeTruthy();

    fireEvent.click(screen.getByLabelText("Move queued-b.bin up"));
    await waitFor(() => expect(moveJob).toHaveBeenCalledWith("q-2", -1));
  });

  it("respects batchDownloadConflictPolicy when downloading multiple Drive files", async () => {
    const enqueueDownload = vi.fn().mockResolvedValue({});
    const enqueueDownloadWithPolicy = vi.fn().mockResolvedValue({});
    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      getPreferences: vi.fn().mockResolvedValue({
        unitSystem: "iec",
        sizeUnit: "auto",
        speedUnit: "mib_s",
        percentPrecision: 2,
        bytePrecision: 2,
        speedPrecision: 2,
        localeGrouping: true,
        etaFormat: "hhmmss",
        chunkSizeBytes: 64 * 1024 * 1024,
        batchDownloadConflictPolicy: "skip",
        theme: "system"
      }),
      listDriveFolder: vi.fn().mockResolvedValue({
        entries: [
          { id: "d1", name: "exists.txt", mimeType: "text/plain", sizeText: "100 B", isFolder: false, canDownload: true },
          { id: "d2", name: "fresh.txt", mimeType: "text/plain", sizeText: "200 B", isFolder: false, canDownload: true }
        ],
        nextPageToken: ""
      }),
      pickLocalDirectory: vi.fn().mockResolvedValue("D:\\Downloads"),
      checkDownloadConflict: vi.fn().mockImplementation(async (_dir: string, name: string) => ({
        exists: name === "exists.txt",
        targetPath: `D:\\Downloads\\${name}`,
        suggestedName: `exists (1).txt`
      })),
      enqueueDownload,
      enqueueDownloadWithPolicy
    });

    render(<App api={api} />);
    await waitFor(() => expect(screen.getByText(/Connected/)).toBeTruthy());
    fireEvent.click(screen.getByText("Google Drive"));
    await waitFor(() => expect(screen.getByText("exists.txt")).toBeTruthy());

    const rows = document.querySelectorAll("tbody tr");
    fireEvent.click(rows[0]);
    fireEvent.click(rows[1], { ctrlKey: true });
    fireEvent.click(screen.getByRole("button", { name: /Download selected \(2\)/ }));

    await waitFor(() => expect(enqueueDownload).toHaveBeenCalledWith("d2", "D:\\Downloads"));
    expect(enqueueDownloadWithPolicy).not.toHaveBeenCalled();
  });

  it("uses EnqueueDownloadBatch with per-item outcomes and reports partial/skipped results accurately", async () => {
    const enqueueDownloadBatch = vi.fn().mockResolvedValue({
      jobs: [{ id: "j-1", originalName: "a.txt", state: "Queued" }],
      outcomes: [
        { remoteFileId: "d1", name: "a.txt", status: "admitted", jobId: "j-1" },
        { remoteFileId: "d2", name: "b.txt", status: "skipped" },
        { remoteFileId: "d3", name: "c.txt", status: "rejected", error: "unsupported" }
      ],
      selected: 3,
      admitted: 1,
      skipped: 1,
      rejected: 1,
      unattempted: 0
    });
    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      getPreferences: vi.fn().mockResolvedValue({
        unitSystem: "iec",
        sizeUnit: "auto",
        speedUnit: "mib_s",
        percentPrecision: 2,
        bytePrecision: 2,
        speedPrecision: 2,
        localeGrouping: true,
        etaFormat: "hhmmss",
        chunkSizeBytes: 64 * 1024 * 1024,
        batchDownloadConflictPolicy: "skip",
        theme: "system"
      }),
      listDriveFolder: vi.fn().mockResolvedValue({
        entries: [
          { id: "d1", name: "a.txt", mimeType: "text/plain", sizeText: "100 B", isFolder: false, canDownload: true },
          { id: "d2", name: "b.txt", mimeType: "text/plain", sizeText: "100 B", isFolder: false, canDownload: true },
          { id: "d3", name: "c.txt", mimeType: "text/plain", sizeText: "100 B", isFolder: false, canDownload: true }
        ],
        nextPageToken: ""
      }),
      pickLocalDirectory: vi.fn().mockResolvedValue("D:\\Downloads"),
      enqueueDownloadBatch
    });

    render(<App api={api} />);
    await waitFor(() => expect(screen.getByText(/Connected/)).toBeTruthy());
    fireEvent.click(screen.getByText("Google Drive"));
    await waitFor(() => expect(screen.getByText("a.txt")).toBeTruthy());

    const rows = document.querySelectorAll("tbody tr");
    fireEvent.click(rows[0]);
    fireEvent.click(rows[1], { ctrlKey: true });
    fireEvent.click(rows[2], { ctrlKey: true });
    fireEvent.click(screen.getByRole("button", { name: /Download selected \(3\)/ }));

    await waitFor(() =>
      expect(enqueueDownloadBatch).toHaveBeenCalledWith(
        [
          { remoteFileId: "d1", name: "a.txt", approvalToken: "" },
          { remoteFileId: "d2", name: "b.txt", approvalToken: "" },
          { remoteFileId: "d3", name: "c.txt", approvalToken: "" }
        ],
        "D:\\Downloads",
        "skip"
      )
    );
    await waitFor(() =>
      expect(screen.getByText(/Batch download incomplete \(1 queued, 1 skipped, 1 rejected\)/)).toBeTruthy()
    );
  });

  it("prepares batch-scoped replace approvals in one call and cancels unconsumed scope on enqueue error", async () => {
    const checkDownloadConflict = vi.fn();
    const prepareDownloadBatchReplace = vi.fn().mockResolvedValue({
      batchId: "batch-scope-1",
      items: [
        { remoteFileId: "d1", name: "a.txt", approvalToken: "tok-1", batchId: "batch-scope-1" },
        { remoteFileId: "d2", name: "b.txt", approvalToken: "tok-2", batchId: "batch-scope-1" }
      ]
    });
    const enqueueDownloadBatch = vi.fn().mockResolvedValue({
      jobs: [
        { id: "j-1", originalName: "a.txt", state: "Queued" },
        { id: "j-2", originalName: "b.txt", state: "Queued" }
      ],
      outcomes: [
        { remoteFileId: "d1", name: "a.txt", status: "admitted", jobId: "j-1" },
        { remoteFileId: "d2", name: "b.txt", status: "admitted", jobId: "j-2" }
      ],
      selected: 2,
      admitted: 2,
      skipped: 0,
      rejected: 0,
      unattempted: 0
    });
    const cancelDownloadBatchApprovals = vi.fn().mockResolvedValue(undefined);

    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      getPreferences: vi.fn().mockResolvedValue({
        unitSystem: "iec",
        sizeUnit: "auto",
        speedUnit: "mib_s",
        percentPrecision: 2,
        bytePrecision: 2,
        speedPrecision: 2,
        localeGrouping: true,
        etaFormat: "hhmmss",
        chunkSizeBytes: 64 * 1024 * 1024,
        batchDownloadConflictPolicy: "replace",
        theme: "system"
      }),
      listDriveFolder: vi.fn().mockResolvedValue({
        entries: [
          { id: "d1", name: "a.txt", mimeType: "text/plain", sizeText: "100 B", isFolder: false, canDownload: true },
          { id: "d2", name: "b.txt", mimeType: "text/plain", sizeText: "100 B", isFolder: false, canDownload: true }
        ],
        nextPageToken: ""
      }),
      pickLocalDirectory: vi.fn().mockResolvedValue("D:\\Downloads"),
      checkDownloadConflict,
      prepareDownloadBatchReplace,
      enqueueDownloadBatch,
      cancelDownloadBatchApprovals
    });

    const { unmount } = render(<App api={api} />);
    await waitFor(() => expect(screen.getByText(/Connected/)).toBeTruthy());
    fireEvent.click(screen.getByText("Google Drive"));
    await waitFor(() => expect(screen.getByText("a.txt")).toBeTruthy());

    const rows = document.querySelectorAll("tbody tr");
    fireEvent.click(rows[0]);
    fireEvent.click(rows[1], { ctrlKey: true });
    fireEvent.click(screen.getByRole("button", { name: /Download selected \(2\)/ }));

    await waitFor(() =>
      expect(prepareDownloadBatchReplace).toHaveBeenCalledWith(
        [
          { remoteFileId: "d1", name: "a.txt", approvalToken: "" },
          { remoteFileId: "d2", name: "b.txt", approvalToken: "" }
        ],
        "D:\\Downloads"
      )
    );
    expect(checkDownloadConflict).not.toHaveBeenCalled();
    expect(enqueueDownloadBatch).toHaveBeenCalledWith(
      [
        { remoteFileId: "d1", name: "a.txt", approvalToken: "tok-1", batchId: "batch-scope-1" },
        { remoteFileId: "d2", name: "b.txt", approvalToken: "tok-2", batchId: "batch-scope-1" }
      ],
      "D:\\Downloads",
      "replace"
    );
    expect(cancelDownloadBatchApprovals).not.toHaveBeenCalled();
    unmount();

    // If enqueueDownloadBatch rejects, cancelDownloadBatchApprovals must release the prepared scope.
    const failingEnqueue = vi.fn().mockRejectedValue(new Error("bridge failure"));
    const cancelSpy = vi.fn().mockResolvedValue(undefined);
    const failApi = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      getPreferences: vi.fn().mockResolvedValue({
        unitSystem: "iec",
        sizeUnit: "auto",
        speedUnit: "mib_s",
        percentPrecision: 2,
        bytePrecision: 2,
        speedPrecision: 2,
        localeGrouping: true,
        etaFormat: "hhmmss",
        chunkSizeBytes: 64 * 1024 * 1024,
        batchDownloadConflictPolicy: "replace",
        theme: "system"
      }),
      listDriveFolder: vi.fn().mockResolvedValue({
        entries: [
          { id: "d1", name: "a.txt", mimeType: "text/plain", sizeText: "100 B", isFolder: false, canDownload: true }
        ],
        nextPageToken: ""
      }),
      pickLocalDirectory: vi.fn().mockResolvedValue("D:\\Downloads"),
      prepareDownloadBatchReplace: vi.fn().mockResolvedValue({
        batchId: "batch-scope-fail",
        items: [{ remoteFileId: "d1", name: "a.txt", approvalToken: "tok-f", batchId: "batch-scope-fail" }]
      }),
      enqueueDownloadBatch: failingEnqueue,
      cancelDownloadBatchApprovals: cancelSpy
    });
    render(<App api={failApi} />);
    await waitFor(() => expect(screen.getByText(/Connected/)).toBeTruthy());
    fireEvent.click(screen.getByText("Google Drive"));
    await waitFor(() => expect(screen.getByText("a.txt")).toBeTruthy());
    fireEvent.click(document.querySelectorAll("tbody tr")[0]);
    fireEvent.click(screen.getByRole("button", { name: /Download selected \(1\)/ }));
    await waitFor(() => expect(cancelSpy).toHaveBeenCalledWith("batch-scope-fail"));
  });

  it("passes backend approvalToken on single-file Replace and disables Replace when token is absent", async () => {
    const enqueueDownloadWithPolicy = vi.fn().mockResolvedValue({});
    const apiWithToken = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      listDriveFolder: vi.fn().mockResolvedValue({
        entries: [
          { id: "d-tok", name: "report.txt", mimeType: "text/plain", sizeText: "100 B", isFolder: false, canDownload: true }
        ],
        nextPageToken: ""
      }),
      pickLocalDirectory: vi.fn().mockResolvedValue("D:\\Downloads"),
      checkDownloadConflict: vi.fn().mockResolvedValue({
        exists: true,
        targetPath: "D:\\Downloads\\report.txt",
        suggestedName: "report (1).txt",
        approvalToken: "opaque-approval-1"
      }),
      enqueueDownloadWithPolicy
    });

    const { unmount } = render(<App api={apiWithToken} />);
    await waitFor(() => expect(screen.getByText(/Connected/)).toBeTruthy());
    fireEvent.click(screen.getByText("Google Drive"));
    await waitFor(() => expect(screen.getByText("report.txt")).toBeTruthy());
    fireEvent.click(screen.getByTitle("Download"));

    const replaceBtn = await screen.findByRole("button", { name: "Replace Existing" });
    expect((replaceBtn as HTMLButtonElement).disabled).toBe(false);
    fireEvent.click(replaceBtn);
    await waitFor(() =>
      expect(enqueueDownloadWithPolicy).toHaveBeenCalledWith("d-tok", "D:\\Downloads", "replace", "opaque-approval-1")
    );
    unmount();

    const apiNoToken = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      listDriveFolder: vi.fn().mockResolvedValue({
        entries: [
          { id: "d-notok", name: "ambiguous.txt", mimeType: "text/plain", sizeText: "100 B", isFolder: false, canDownload: true }
        ],
        nextPageToken: ""
      }),
      pickLocalDirectory: vi.fn().mockResolvedValue("D:\\Downloads"),
      checkDownloadConflict: vi.fn().mockResolvedValue({
        exists: true,
        targetPath: "D:\\Downloads\\ambiguous.txt",
        suggestedName: "ambiguous (1).txt"
      })
    });
    render(<App api={apiNoToken} />);
    await waitFor(() => expect(screen.getByText(/Connected/)).toBeTruthy());
    fireEvent.click(screen.getByText("Google Drive"));
    await waitFor(() => expect(screen.getByText("ambiguous.txt")).toBeTruthy());
    fireEvent.click(screen.getByTitle("Download"));

    const disabledReplace = await screen.findByRole("button", { name: "Replace Existing" });
    expect((disabledReplace as HTMLButtonElement).disabled).toBe(true);
  });

  it("shows completion toast when the last running transfer finishes", async () => {
    let listener: ((event: any) => void) | null = null;
    const runningJob = {
      id: "done-1",
      revision: 1,
      direction: "upload" as const,
      originalName: "final.bin",
      localPath: "D:\\final.bin",
      state: "Transferring" as const,
      totalBytes: "1048576",
      confirmedBytes: "524288",
      inFlightBytes: 0,
      activityText: "0 B",
      percentText: "50.00%",
      percentValue: 50,
      fractionText: "0.50 / 1.00 MiB",
      speedText: "1.00 MiB/s",
      etaText: "00:00:01",
      chunkSizeText: "4 MiB",
      chunksText: "1 / 2",
      currentChunkText: "2",
      checkpointText: "12:00:00",
      retryCount: 0
    };
    const api = makeMockAPI({
      subscribeTransfers: vi.fn((cb) => {
        listener = cb;
        return () => {};
      }),
      listJobs: vi.fn().mockResolvedValue([runningJob])
    });

    render(<App api={api} />);
    await waitFor(() => expect(screen.getByText("final.bin")).toBeTruthy());

    (listener as ((event: any) => void) | null)?.({
      jobId: "done-1",
      state: "Completed",
      confirmedBytes: 1048576,
      totalBytes: 1048576,
      job: { ...runningJob, revision: 2, state: "Completed", confirmedBytes: "1048576", percentText: "100.00%", percentValue: 100 }
    });

    await waitFor(() => expect(screen.getByText("All 1 transfer(s) in queue completed.")).toBeTruthy());
  });

  it("loads all pages of a Google Drive folder using nextPageToken", async () => {
    const listDriveFolder = vi
      .fn()
      .mockResolvedValueOnce({
        entries: [
          { id: "p1", name: "page1.txt", mimeType: "text/plain", sizeText: "10 B", isFolder: false, canDownload: true }
        ],
        nextPageToken: "tok-2"
      })
      .mockResolvedValueOnce({
        entries: [
          { id: "p2", name: "page2.txt", mimeType: "text/plain", sizeText: "20 B", isFolder: false, canDownload: true }
        ],
        nextPageToken: ""
      });

    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      listDriveFolder
    });

    render(<App api={api} />);
    await waitFor(() => expect(screen.getByText(/Connected/)).toBeTruthy());
    fireEvent.click(screen.getByText("Google Drive"));

    await waitFor(() => expect(screen.getByText("page1.txt")).toBeTruthy());
    expect(screen.getByText("page2.txt")).toBeTruthy();
    expect(listDriveFolder).toHaveBeenNthCalledWith(1, "root", "");
    expect(listDriveFolder).toHaveBeenNthCalledWith(2, "root", "tok-2");
  });

  it("reverts destination to My Drive when validateDriveFolder rejects before upload", async () => {
    const validateDriveFolder = vi.fn().mockRejectedValue(new Error("folder or ancestor is in Trash"));
    const enqueueUpload = vi.fn();
    const savePreferences = vi.fn().mockResolvedValue(undefined);
    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      getPreferences: vi.fn().mockResolvedValue({
        unitSystem: "iec",
        sizeUnit: "auto",
        speedUnit: "mib_s",
        percentPrecision: 2,
        bytePrecision: 2,
        speedPrecision: 2,
        localeGrouping: true,
        etaFormat: "hhmmss",
        chunkSizeBytes: 64 * 1024 * 1024,
        uploadDestId: "trashed-fld",
        uploadDestPath: "My Drive / Gone",
        uploadDestBreadcrumbs: [
          { id: "root", name: "My Drive" },
          { id: "trashed-fld", name: "Gone" }
        ],
        theme: "system"
      }),
      validateDriveFolder,
      enqueueUpload,
      savePreferences
    });

    render(<App api={api} />);
    await waitFor(() => expect(screen.getByText(/My Drive \/ Gone/)).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: /Upload files/ }));
    await waitFor(() =>
      expect(screen.getByText("Upload destination folder was deleted or moved to Trash; reverted to My Drive.")).toBeTruthy()
    );
    expect(enqueueUpload).not.toHaveBeenCalled();
    expect(savePreferences).toHaveBeenCalledWith(expect.objectContaining({ uploadDestId: undefined }));
  });

  it("shows upload queue toast for selected files and skips empty selection", async () => {
    const pickLocalFiles = vi.fn().mockResolvedValueOnce([]).mockResolvedValueOnce(["D:\\a.bin", "D:\\b.bin"]);
    const enqueueUpload = vi.fn().mockResolvedValue({});
    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      pickLocalFiles,
      enqueueUpload
    });

    render(<App api={api} />);
    await waitFor(() => expect(screen.getByText(/Connected/)).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: /Upload files/ }));
    await waitFor(() => expect(pickLocalFiles).toHaveBeenCalledTimes(1));
    expect(enqueueUpload).not.toHaveBeenCalled();
    expect(screen.queryByText("Preferences saved.")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: /Upload files/ }));
    await waitFor(() => expect(screen.getByText("Added 2 file(s) to upload queue")).toBeTruthy());
    expect(enqueueUpload).toHaveBeenCalledTimes(2);
  });

  it("prevents duplicate breadcrumbs on rapid folder clicks and ignores stale loadDrive responses", async () => {
    let resolveFolderA!: (val: { entries: any[]; nextPageToken: string }) => void;
    const folderAPromise = new Promise<{ entries: any[]; nextPageToken: string }>((resolve) => {
      resolveFolderA = resolve;
    });

    const listDriveFolder = vi.fn().mockImplementation((id: string) => {
      if (id === "fld-test") return folderAPromise;
      return Promise.resolve({
        entries: [
          { id: "fld-test", name: "Test", mimeType: "application/vnd.google-apps.folder", sizeText: "—", isFolder: true, canDownload: false },
          { id: "root-file", name: "root-only.txt", mimeType: "text/plain", sizeText: "10 B", isFolder: false, canDownload: true }
        ],
        nextPageToken: ""
      });
    });

    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      listDriveFolder
    });

    render(<App api={api} />);
    await waitFor(() => expect(screen.getByText(/Connected/)).toBeTruthy());
    fireEvent.click(screen.getByText("Google Drive"));
    await waitFor(() => expect(screen.getAllByTitle("Test").length).toBeGreaterThan(0));

    // Rapidly click Test row 3 times while fld-test is still loading.
    const testRow = document.querySelector("tbody tr")!;
    fireEvent.click(testRow);
    fireEvent.click(testRow);
    fireEvent.click(testRow);

    expect(listDriveFolder.mock.calls.filter((c) => c[0] === "fld-test")).toHaveLength(1);
    const breadcrumbButtons = Array.from(document.querySelectorAll(".breadcrumbs button")).map((b) => b.textContent);
    expect(breadcrumbButtons).toEqual(["My Drive", "Test"]);

    // Navigate back to My Drive before fld-test resolves; stale fld-test response must be ignored.
    fireEvent.click(screen.getByRole("button", { name: "My Drive" }));
    await waitFor(() => expect(screen.getByText("root-only.txt")).toBeTruthy());

    resolveFolderA({
      entries: [{ id: "stale-f", name: "stale-file.txt", mimeType: "text/plain", sizeText: "5 B", isFolder: false, canDownload: true }],
      nextPageToken: ""
    });
    await Promise.resolve();
    expect(screen.queryByText("stale-file.txt")).toBeNull();
    expect(screen.getByText("root-only.txt")).toBeTruthy();
  });

  it("paginates DriveBrowser at 50 items per page using PaginationBar", async () => {
    const entries = Array.from({ length: 60 }, (_, i) => ({
      id: `d-${i + 1}`,
      name: `file-${String(i + 1).padStart(2, "0")}.txt`,
      mimeType: "text/plain",
      sizeText: "10 B",
      isFolder: false,
      canDownload: true
    }));
    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      listDriveFolder: vi.fn().mockResolvedValue({ entries, nextPageToken: "" })
    });

    render(<App api={api} />);
    await waitFor(() => expect(screen.getByText(/Connected/)).toBeTruthy());
    fireEvent.click(screen.getByText("Google Drive"));

    await waitFor(() => expect(screen.getByText("Showing 1–50 of 60")).toBeTruthy());
    expect(screen.getByText("file-50.txt")).toBeTruthy();
    expect(screen.queryByText("file-51.txt")).toBeNull();

    const pageInput = screen.getByLabelText("Page number") as HTMLInputElement;
    fireEvent.change(pageInput, { target: { value: "2" } });
    fireEvent.click(screen.getByRole("button", { name: "Go" }));

    await waitFor(() => expect(screen.getByText("Showing 51–60 of 60")).toBeTruthy());
    expect(screen.getByText("file-51.txt")).toBeTruthy();
    expect(screen.queryByText("file-50.txt")).toBeNull();
  });

  it("refreshes folder and reports partial failure when trashing multiple Drive items", async () => {
    const listDriveFolder = vi.fn().mockResolvedValue({
      entries: [
        { id: "t1", name: "trash-ok.txt", mimeType: "text/plain", sizeText: "10 B", isFolder: false, canDownload: true },
        { id: "t2", name: "trash-fail.txt", mimeType: "text/plain", sizeText: "20 B", isFolder: false, canDownload: true }
      ],
      nextPageToken: ""
    });
    const trashDriveEntry = vi
      .fn()
      .mockResolvedValueOnce(undefined)
      .mockRejectedValueOnce(new Error("permission denied"));
    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      listDriveFolder,
      trashDriveEntry
    });

    render(<App api={api} />);
    await waitFor(() => expect(screen.getByText(/Connected/)).toBeTruthy());
    fireEvent.click(screen.getByText("Google Drive"));
    await waitFor(() => expect(screen.getByText("trash-ok.txt")).toBeTruthy());

    const rows = document.querySelectorAll("tbody tr");
    fireEvent.click(rows[0]);
    fireEvent.click(rows[1], { ctrlKey: true });
    fireEvent.contextMenu(rows[1]);
    fireEvent.click(screen.getByRole("menuitem", { name: "Move to trash (2)" }));
    fireEvent.click(screen.getByRole("button", { name: "Move to trash" }));

    await waitFor(() =>
      expect(screen.getByText("Moved 1 item(s) to trash, but failed to trash 1 item(s).")).toBeTruthy()
    );
    expect(listDriveFolder.mock.calls.length).toBeGreaterThanOrEqual(2);
  });

  it("disables Set as Upload Destination, Rename, and Move to trash on read-only Drive folders", async () => {
    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      listDriveFolder: vi.fn().mockResolvedValue({
        entries: [
          {
            id: "ro-fld",
            name: "SharedReadOnly",
            mimeType: "application/vnd.google-apps.folder",
            sizeText: "—",
            isFolder: true,
            canDownload: false,
            canAddChildren: false,
            canRename: false,
            canTrash: false
          }
        ],
        nextPageToken: ""
      })
    });

    render(<App api={api} />);
    await waitFor(() => expect(screen.getByText(/Connected/)).toBeTruthy());
    fireEvent.click(screen.getByText("Google Drive"));
    await waitFor(() => expect(screen.getAllByTitle("SharedReadOnly").length).toBeGreaterThan(0));

    fireEvent.contextMenu(document.querySelector("tbody tr")!);
    expect((screen.getByRole("menuitem", { name: "Set as Upload Destination" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("menuitem", { name: "Rename" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("menuitem", { name: "Move to trash" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("clears Drive thumbnail cache when disconnecting or switching accounts", async () => {
    const getDriveThumbnail = vi.fn().mockResolvedValue({
      dataUrl: "data:image/png;base64,iVBORw0KGgo=",
      mimeType: "image/png"
    });
    const signIn = vi.fn().mockResolvedValue({ connected: true, accountId: "acct-2", displayEmail: "two@example.com" });
    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, accountId: "acct-1", displayEmail: "one@example.com" }),
      signIn,
      listDriveFolder: vi.fn().mockResolvedValue({
        entries: [
          {
            id: "img-1",
            name: "photo.png",
            mimeType: "image/png",
            sizeText: "100 B",
            isFolder: false,
            canDownload: true,
            hasThumbnail: true
          }
        ],
        nextPageToken: ""
      }),
      getDriveThumbnail
    });

    render(<App api={api} />);
    await waitFor(() => expect(screen.getByText(/one@example\.com/)).toBeTruthy());
    fireEvent.click(screen.getByText("Google Drive"));
    await waitFor(() => expect(screen.getByText("photo.png")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    await waitFor(() => expect(getDriveThumbnail).toHaveBeenCalledTimes(1));
    fireEvent.click(screen.getByRole("button", { name: "Close" }));

    // Re-opening preview on same account uses cache.
    fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    expect(getDriveThumbnail).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: "Close" }));

    // Disconnect and sign in as another account -> cache cleared, fetches again.
    fireEvent.click(screen.getByText("Settings"));
    fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
    await waitFor(() => expect(screen.getByRole("button", { name: "Sign in with Google" })).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "Sign in with Google" }));
    await waitFor(() => expect(screen.getByText(/two@example\.com/)).toBeTruthy());

    fireEvent.click(screen.getByText("Google Drive"));
    await waitFor(() => expect(screen.getByText("photo.png")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    await waitFor(() => expect(getDriveThumbnail).toHaveBeenCalledTimes(2));
  });

  it("edits concurrency and retry settings including explicit zero retries", async () => {
    const savePreferences = vi.fn().mockResolvedValue(undefined);
    const api = makeMockAPI({ savePreferences });

    render(<App api={api} />);
    await waitFor(() => expect(screen.getByText("Settings")).toBeTruthy());
    fireEvent.click(screen.getByText("Settings"));

    fireEvent.change(screen.getByLabelText(/Max concurrent small files/), { target: { value: "8" } });
    fireEvent.change(screen.getByLabelText(/Parallel small-file threshold/), { target: { value: "16" } });
    fireEvent.change(screen.getByLabelText(/Max automatic request retries/), { target: { value: "0" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Preferences" }));

    await waitFor(() =>
      expect(savePreferences).toHaveBeenCalledWith(
        expect.objectContaining({
          maxConcurrentFiles: 8,
          parallelFileMaxMiB: 16,
          maxRequestRetries: 0
        })
      )
    );
  });

  it("renders multiple active jobs and combined slot/queue counts in QueueOverview", async () => {
    const api = makeMockAPI({
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "owner@example.com" }),
      listJobs: vi.fn().mockResolvedValue([
        {
          id: "a1",
          revision: 1,
          direction: "upload",
          originalName: "up-1.jpg",
          localPath: "D:\\up-1.jpg",
          state: "Transferring",
          totalBytes: "1048576",
          confirmedBytes: "524288",
          inFlightBytes: 0,
          activityText: "0 B",
          percentText: "50.00%",
          percentValue: 50,
          fractionText: "0.50 / 1.00 MiB",
          speedText: "2.00 MiB/s",
          speedBps: 2 * 1024 * 1024,
          etaText: "00:00:01",
          chunkSizeText: "4 MiB",
          chunksText: "1 / 2",
          currentChunkText: "2",
          checkpointText: "12:00:00",
          retryCount: 0
        },
        {
          id: "a2",
          revision: 1,
          direction: "download",
          originalName: "down-2.jpg",
          localPath: "D:\\down-2.jpg",
          state: "Transferring",
          totalBytes: "1048576",
          confirmedBytes: "262144",
          inFlightBytes: 0,
          activityText: "0 B",
          percentText: "25.00%",
          percentValue: 25,
          fractionText: "0.25 / 1.00 MiB",
          speedText: "1.00 MiB/s",
          speedBps: 1024 * 1024,
          etaText: "00:00:01",
          chunkSizeText: "4 MiB",
          chunksText: "0 / 1",
          currentChunkText: "1",
          checkpointText: "12:00:00",
          retryCount: 0
        },
        {
          id: "q3",
          revision: 1,
          direction: "upload",
          originalName: "wait-3.jpg",
          localPath: "D:\\wait-3.jpg",
          state: "Queued",
          totalBytes: "1048576",
          confirmedBytes: "0",
          inFlightBytes: 0,
          activityText: "0 B",
          percentText: "0.00%",
          percentValue: 0,
          fractionText: "0 / 1.00 MiB",
          speedText: "—",
          etaText: "—",
          chunkSizeText: "4 MiB",
          chunksText: "0 / 1",
          currentChunkText: "1",
          checkpointText: "—",
          retryCount: 0
        }
      ])
    });

    render(<App api={api} />);
    fireEvent.click(screen.getByRole("button", { name: /^Queue/ }));
    await waitFor(() => expect(screen.getByText("Processing (2 / 4)")).toBeTruthy());
    expect(screen.getByText(/2\/4 active/)).toBeTruthy();
    expect(screen.getByText(/1 queued/)).toBeTruthy();
    expect(screen.getByRole("button", { name: "Runnable (3)" })).toBeTruthy();
  });
});
