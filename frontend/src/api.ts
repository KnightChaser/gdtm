import { AppInfo, AuthStatus, BatchDownloadItem, BatchDownloadResult, BatchReplacePrep, DownloadConflict, DriveThumbnail, JobView, LifetimeStats, Preferences, RemoteEntry, TransferSnapshot, UpdateCheckResult } from "./types";

export interface BackendAPI {
  subscribeTransfers(listener: (event: TransferSnapshot) => void): () => void;
  subscribeFileDrop(listener: (paths: string[]) => void): () => void;
  getAuthStatus(): Promise<AuthStatus>;
  importOAuthClientJSON(rawJSON: string): Promise<void>;
  signIn(): Promise<AuthStatus>;
  disconnect(): Promise<void>;
  listDriveFolder(parentID: string, pageToken: string): Promise<{ entries: RemoteEntry[]; nextPageToken: string }>;
  validateDriveFolder?(folderID: string): Promise<void>;
  createDriveFolder(parentID: string, name: string): Promise<RemoteEntry>;
  renameDriveEntry(fileID: string, newName: string): Promise<RemoteEntry>;
  trashDriveEntry(fileID: string): Promise<void>;
  getDriveThumbnail(fileID: string): Promise<DriveThumbnail>;
  openDriveFile(fileID: string, isFolder: boolean): Promise<void>;
  pickLocalFiles(): Promise<string[]>;
  pickLocalDirectory(): Promise<string>;
  enqueueUpload(localPath: string, remoteParentID: string): Promise<JobView>;
  enqueueUploadBatch?(
    localPaths: string[],
    remoteParentID: string
  ): Promise<{ jobs: JobView[]; errors?: Array<{ path: string; error: string }> }>;
  enqueueDownload(remoteFileID: string, destDir: string): Promise<JobView>;
  checkDownloadConflict(destDir: string, fileName: string): Promise<DownloadConflict>;
  enqueueDownloadWithPolicy(
    remoteFileID: string,
    destDir: string,
    conflictPolicy: string,
    customName: string
  ): Promise<JobView>;
  enqueueDownloadBatch?(
    items: BatchDownloadItem[],
    destDir: string,
    conflictPolicy: string
  ): Promise<BatchDownloadResult>;
  prepareDownloadBatchReplace?(
    items: BatchDownloadItem[],
    destDir: string
  ): Promise<BatchReplacePrep>;
  cancelDownloadBatchApprovals?(batchID: string): Promise<void>;
  listJobs(): Promise<JobView[]>;
  pauseJob(id: string): Promise<void>;
  restartExpiredUpload(id: string): Promise<void>;
  acknowledgeUnverified(id: string): Promise<void>;
  resumeJob(id: string): Promise<void>;
  cancelJob(id: string): Promise<void>;
  removeJob(id: string): Promise<void>;
  cancelJobs(ids: string[]): Promise<void>;
  removeJobs(ids: string[]): Promise<void>;
  pauseAllJobs(): Promise<void>;
  resumeAllJobs(): Promise<void>;
  moveJob(id: string, delta: number): Promise<void>;
  getPreferences(): Promise<Preferences>;
  savePreferences(p: Preferences): Promise<void>;
  openDataFolder(): Promise<void>;
  clearLocalData(): Promise<void>;
  appInfo(): Promise<AppInfo>;
  checkForUpdates(): Promise<UpdateCheckResult>;
  openExternalURL(url: string): Promise<void>;
  getLifetimeStats(): Promise<LifetimeStats>;
}

declare global {
  interface Window {
    runtime?: {
      EventsOnMultiple(
        event: "transfer:snapshot",
        listener: (event: TransferSnapshot) => void,
        limit: number
      ): () => void;
      OnFileDrop?: (callback: (x: number, y: number, paths: string[]) => void, useDropTarget: boolean) => void;
      OnFileDropOff?: () => void;
    };
    go?: {
      main?: {
        App?: Record<string, (...args: any[]) => Promise<any>>;
      };
    };
  }
}

function wailsApp() {
  return window.go?.main?.App;
}

export const defaultBackend: BackendAPI = {
  subscribeTransfers(listener) {
    // The returned function removes just this listener, including on StrictMode remount.
    return window.runtime?.EventsOnMultiple("transfer:snapshot", listener, -1) ?? (() => {});
  },
  subscribeFileDrop(listener) {
    window.runtime?.OnFileDrop?.((_x, _y, paths) => {
      if (paths && paths.length > 0) listener(paths);
    }, true);
    return () => {
      window.runtime?.OnFileDropOff?.();
    };
  },
  async getAuthStatus() {
    const app = wailsApp();
    if (!app) return { connected: false };
    return app.GetAuthStatus();
  },
  async importOAuthClientJSON(rawJSON: string) {
    const app = wailsApp();
    if (!app) throw new Error("Wails backend unavailable");
    return app.ImportOAuthClientJSON(rawJSON);
  },
  async signIn() {
    const app = wailsApp();
    if (!app) throw new Error("Wails backend unavailable");
    return app.SignIn();
  },
  async disconnect() {
    const app = wailsApp();
    if (!app) return;
    return app.Disconnect();
  },
  async listDriveFolder(parentID: string, pageToken: string) {
    const app = wailsApp();
    if (!app) return { entries: [], nextPageToken: "" };
    const res = await app.ListDriveFolder(parentID, pageToken);
    return { entries: res?.entries ?? [], nextPageToken: res?.nextPageToken ?? "" };
  },
  async validateDriveFolder(folderID: string) {
    const app = wailsApp();
    if (!app?.ValidateDriveFolder) return;
    return app.ValidateDriveFolder(folderID);
  },
  async createDriveFolder(parentID: string, name: string) {
    const app = wailsApp();
    if (!app) throw new Error("Wails backend unavailable");
    return app.CreateDriveFolder(parentID, name);
  },
  async renameDriveEntry(fileID: string, newName: string) {
    const app = wailsApp();
    if (!app?.RenameDriveEntry) throw new Error("Wails backend unavailable");
    return app.RenameDriveEntry(fileID, newName);
  },
  async trashDriveEntry(fileID: string) {
    const app = wailsApp();
    if (!app?.TrashDriveEntry) throw new Error("Wails backend unavailable");
    return app.TrashDriveEntry(fileID);
  },
  async getDriveThumbnail(fileID: string) {
    const app = wailsApp();
    if (!app?.GetDriveThumbnail) throw new Error("Wails backend unavailable");
    return app.GetDriveThumbnail(fileID);
  },
  async openDriveFile(fileID: string, isFolder: boolean) {
    const app = wailsApp();
    if (!app) return;
    return app.OpenDriveFile(fileID, isFolder);
  },
  async openDataFolder() {
    const app = wailsApp();
    if (!app) throw new Error("Wails backend unavailable");
    return app.OpenDataFolder();
  },
  async clearLocalData() {
    const app = wailsApp();
    if (!app) throw new Error("Wails backend unavailable");
    return app.ClearLocalData();
  },
  async appInfo() {
    const app = wailsApp();
    if (!app) return { name: "gdtm", version: "1.4.0", status: "ready" };
    return app.AppInfo();
  },
  async checkForUpdates() {
    const app = wailsApp();
    if (!app) throw new Error("Wails backend unavailable");
    return app.CheckForUpdates();
  },
  async openExternalURL(url: string) {
    const app = wailsApp();
    if (!app) return;
    return app.OpenExternalURL(url);
  },
  async getLifetimeStats() {
    const app = wailsApp();
    if (!app) {
      return {
        uploadedBytes: 0,
        downloadedBytes: 0,
        uploadedFiles: 0,
        downloadedFiles: 0,
        totalFiles: 0,
        uploadedText: "0 B",
        downloadedText: "0 B"
      };
    }
    return app.GetLifetimeStats();
  },
  async pickLocalFiles() {
    const app = wailsApp();
    if (!app) return [];
    return (await app.PickLocalFiles()) ?? [];
  },
  async pickLocalDirectory() {
    const app = wailsApp();
    if (!app) return "";
    return (await app.PickLocalDirectory()) ?? "";
  },
  async enqueueUpload(localPath: string, remoteParentID: string) {
    const app = wailsApp();
    if (!app) throw new Error("Wails backend unavailable");
    return app.EnqueueUpload(localPath, remoteParentID);
  },
  async enqueueUploadBatch(localPaths: string[], remoteParentID: string) {
    const app = wailsApp();
    if (!app) throw new Error("Wails backend unavailable");
    if (app.EnqueueUploadBatch) {
      return app.EnqueueUploadBatch(localPaths, remoteParentID);
    }
    const jobs: JobView[] = [];
    for (const p of localPaths) {
      jobs.push(await app.EnqueueUpload(p, remoteParentID));
    }
    return { jobs };
  },
  async enqueueDownload(remoteFileID: string, destDir: string) {
    const app = wailsApp();
    if (!app) throw new Error("Wails backend unavailable");
    return app.EnqueueDownload(remoteFileID, destDir);
  },
  async checkDownloadConflict(destDir: string, fileName: string) {
    const app = wailsApp();
    if (!app) return { exists: false, targetPath: "" };
    return app.CheckDownloadConflict(destDir, fileName);
  },
  async enqueueDownloadWithPolicy(remoteFileID: string, destDir: string, conflictPolicy: string, customName: string) {
    const app = wailsApp();
    if (!app) throw new Error("Wails backend unavailable");
    return app.EnqueueDownloadWithPolicy(remoteFileID, destDir, conflictPolicy, customName);
  },
  async enqueueDownloadBatch(items: BatchDownloadItem[], destDir: string, conflictPolicy: string) {
    const app = wailsApp();
    if (!app) throw new Error("Wails backend unavailable");
    if (app.EnqueueDownloadBatch) {
      return app.EnqueueDownloadBatch(items, destDir, conflictPolicy);
    }
    throw new Error("Batch download backend method unavailable");
  },
  async prepareDownloadBatchReplace(items: BatchDownloadItem[], destDir: string) {
    const app = wailsApp();
    if (!app?.PrepareDownloadBatchReplace) throw new Error("Batch download prepare method unavailable");
    return app.PrepareDownloadBatchReplace(items, destDir);
  },
  async cancelDownloadBatchApprovals(batchID: string) {
    const app = wailsApp();
    if (!app?.CancelDownloadBatchApprovals || !batchID) return;
    return app.CancelDownloadBatchApprovals(batchID);
  },
  async listJobs() {
    const app = wailsApp();
    if (!app) return [];
    return (await app.ListJobs()) ?? [];
  },
  async pauseJob(id: string) {
    const app = wailsApp();
    if (!app) throw new Error("Transfer service unavailable");
    return app.PauseJob(id);
  },
  async restartExpiredUpload(id: string) {
    const app = wailsApp();
    if (!app) throw new Error("Transfer service unavailable");
    return app.RestartExpiredUpload(id);
  },
  async acknowledgeUnverified(id: string) {
    const app = wailsApp();
    if (!app) throw new Error("Transfer service unavailable");
    return app.AcknowledgeUnverified(id);
  },
  async resumeJob(id: string) {
    const app = wailsApp();
    if (!app) throw new Error("Transfer service unavailable");
    return app.ResumeJob(id);
  },
  async cancelJob(id: string) {
    const app = wailsApp();
    if (!app) throw new Error("Transfer service unavailable");
    return app.CancelJob(id);
  },
  async removeJob(id: string) {
    const app = wailsApp();
    if (!app) throw new Error("Transfer service unavailable");
    return app.RemoveJob(id);
  },
  async cancelJobs(ids: string[]) {
    const app = wailsApp();
    if (!app) throw new Error("Transfer service unavailable");
    if (app.CancelJobs) return app.CancelJobs(ids);
    for (const id of ids) await app.CancelJob(id);
  },
  async removeJobs(ids: string[]) {
    const app = wailsApp();
    if (!app) throw new Error("Transfer service unavailable");
    if (app.RemoveJobs) return app.RemoveJobs(ids);
    for (const id of ids) await app.RemoveJob(id);
  },
  async pauseAllJobs() {
    const app = wailsApp();
    if (!app?.PauseAllJobs) throw new Error("Transfer service unavailable");
    return app.PauseAllJobs();
  },
  async resumeAllJobs() {
    const app = wailsApp();
    if (!app?.ResumeAllJobs) throw new Error("Transfer service unavailable");
    return app.ResumeAllJobs();
  },
  async moveJob(id: string, delta: number) {
    const app = wailsApp();
    if (!app?.MoveJob) throw new Error("Transfer service unavailable");
    return app.MoveJob(id, delta);
  },
  async getPreferences() {
    const app = wailsApp();
    if (!app) {
      return {
        unitSystem: "iec",
        speedUnit: "mib_s",
        percentPrecision: 2,
        bytePrecision: 2,
        speedPrecision: 2,
        localeGrouping: true,
        etaFormat: "hhmmss",
        chunkSizeBytes: 64 * 1024 * 1024,
        maxConcurrentFiles: 4,
        parallelFileMaxMiB: 4,
        maxRequestRetries: 3,
        retryBaseSeconds: 1,
        retryCapSeconds: 60,
        theme: "system"
      };
    }
    return app.GetPreferences();
  },
  async savePreferences(p: Preferences) {
    const app = wailsApp();
    if (!app) return;
    return app.SavePreferences(p);
  }
};
