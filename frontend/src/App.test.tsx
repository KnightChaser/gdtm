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
});
