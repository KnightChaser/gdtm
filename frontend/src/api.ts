import { AuthStatus, JobView, Preferences, RemoteEntry } from "./types";

export interface BackendAPI {
  getAuthStatus(): Promise<AuthStatus>;
  importOAuthClientJSON(rawJSON: string): Promise<void>;
  signIn(): Promise<AuthStatus>;
  disconnect(): Promise<void>;
  listDriveFolder(parentID: string, pageToken: string): Promise<{ entries: RemoteEntry[]; nextPageToken: string }>;
  createDriveFolder(parentID: string, name: string): Promise<RemoteEntry>;
  pickLocalFiles(): Promise<string[]>;
  pickLocalDirectory(): Promise<string>;
  enqueueUpload(localPath: string, remoteParentID: string): Promise<JobView>;
  enqueueDownload(remoteFileID: string, destDir: string): Promise<JobView>;
  listJobs(): Promise<JobView[]>;
  pauseJob(id: string): Promise<void>;
  resumeJob(id: string): Promise<void>;
  cancelJob(id: string): Promise<void>;
  removeJob(id: string): Promise<void>;
  getPreferences(): Promise<Preferences>;
  savePreferences(p: Preferences): Promise<void>;
}

declare global {
  interface Window {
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
  async createDriveFolder(parentID: string, name: string) {
    const app = wailsApp();
    if (!app) throw new Error("Wails backend unavailable");
    return app.CreateDriveFolder(parentID, name);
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
  async enqueueDownload(remoteFileID: string, destDir: string) {
    const app = wailsApp();
    if (!app) throw new Error("Wails backend unavailable");
    return app.EnqueueDownload(remoteFileID, destDir);
  },
  async listJobs() {
    const app = wailsApp();
    if (!app) return [];
    return (await app.ListJobs()) ?? [];
  },
  async pauseJob(id: string) {
    const app = wailsApp();
    if (!app) return;
    return app.PauseJob(id);
  },
  async resumeJob(id: string) {
    const app = wailsApp();
    if (!app) return;
    return app.ResumeJob(id);
  },
  async cancelJob(id: string) {
    const app = wailsApp();
    if (!app) return;
    return app.CancelJob(id);
  },
  async removeJob(id: string) {
    const app = wailsApp();
    if (!app) return;
    return app.RemoveJob(id);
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
