import { useCallback, useEffect, useState } from "react";
import { BackendAPI, defaultBackend } from "./api";
import { AuthStatus, JobView, Preferences, RemoteEntry } from "./types";

type Tab = "transfers" | "drive" | "history" | "settings";

interface AppProps {
  api?: BackendAPI;
}

const DEFAULT_PREFS: Preferences = {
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

export function App({ api = defaultBackend }: AppProps) {
  const [tab, setTab] = useState<Tab>("transfers");
  const [auth, setAuth] = useState<AuthStatus>({ connected: false });
  const [jobs, setJobs] = useState<JobView[]>([]);
  const [prefs, setPrefs] = useState<Preferences>(DEFAULT_PREFS);
  const [destFolder, setDestFolder] = useState<{ id: string; name: string }>({ id: "root", name: "My Drive" });
  const [breadcrumbs, setBreadcrumbs] = useState<Array<{ id: string; name: string }>>([{ id: "root", name: "My Drive" }]);
  const [driveEntries, setDriveEntries] = useState<RemoteEntry[]>([]);
  const [selectedJobId, setSelectedJobId] = useState<string | null>(null);
  const [oauthJson, setOauthJson] = useState("");
  const [loadError, setLoadError] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);

  const refreshAll = useCallback(async () => {
    try {
      const [a, j, p] = await Promise.all([api.getAuthStatus(), api.listJobs(), api.getPreferences()]);
      setAuth(a);
      setJobs(j);
      setPrefs(p);
      setLoadError(null);
    } catch (err) {
      setLoadError(err instanceof Error ? err.message : String(err));
    }
  }, [api]);

  useEffect(() => {
    void refreshAll();
  }, [refreshAll]);

  const loadDrive = useCallback(
    async (folderID: string) => {
      try {
        const res = await api.listDriveFolder(folderID, "");
        setDriveEntries(res.entries);
        setLoadError(null);
      } catch (err) {
        setActionError(err instanceof Error ? err.message : String(err));
      }
    },
    [api]
  );

  const handleUploadFiles = async () => {
    setActionError(null);
    try {
      const files = await api.pickLocalFiles();
      for (const f of files) {
        await api.enqueueUpload(f, destFolder.id);
      }
      await refreshAll();
    } catch (err) {
      setActionError(err instanceof Error ? err.message : String(err));
    }
  };

  const handleDownloadEntry = async (entry: RemoteEntry) => {
    setActionError(null);
    try {
      const dir = await api.pickLocalDirectory();
      if (!dir) return;
      await api.enqueueDownload(entry.id, dir);
      setTab("transfers");
      await refreshAll();
    } catch (err) {
      setActionError(err instanceof Error ? err.message : String(err));
    }
  };

  const handleSavePrefs = async () => {
    setActionError(null);
    try {
      await api.savePreferences(prefs);
      await refreshAll();
    } catch (err) {
      setActionError(err instanceof Error ? err.message : String(err));
    }
  };

  const runJobAction = async (fn: () => Promise<void>) => {
    setActionError(null);
    try {
      await fn();
      await refreshAll();
    } catch (err) {
      setActionError(err instanceof Error ? err.message : String(err));
    }
  };

  const handleRemoveJob = async (job: JobView) => {
    const ok = window.confirm(
      `Remove "${job.originalName}" from the queue?\n\nIncomplete remote upload sessions or local .part files will be discarded. Original local files and completed Drive files are not deleted.`
    );
    if (!ok) return;
    await runJobAction(() => api.removeJob(job.id));
    if (selectedJobId === job.id) {
      setSelectedJobId(null);
    }
  };

  const activeJobs = jobs.filter((j) => j.state !== "Completed" && j.state !== "Cancelled");
  const historyJobs = jobs.filter((j) => j.state === "Completed" || j.state === "Cancelled");
  const primaryJob = activeJobs[0] ?? null;
  const inspectedJob = jobs.find((j) => j.id === selectedJobId) ?? null;

  return (
    <main className="app-shell" data-theme={prefs.theme}>
      <header className="top-bar">
        <div className="brand">gdtm — Google Drive Transfer Manager</div>
        <div className="top-actions">
          <span className="auth-pill" aria-label="Connection status">
            {auth.connected ? `Connected • ${auth.displayEmail || auth.accountId}` : "Not connected"}
          </span>
          <button type="button" onClick={() => setTab("settings")}>
            Settings
          </button>
        </div>
      </header>

      <nav className="tab-bar" aria-label="Primary navigation">
        <button type="button" className={tab === "transfers" ? "active" : ""} onClick={() => setTab("transfers")}>
          Transfers
        </button>
        <button
          type="button"
          className={tab === "drive" ? "active" : ""}
          onClick={() => {
            setTab("drive");
            if (auth.connected) void loadDrive(breadcrumbs[breadcrumbs.length - 1].id);
          }}
        >
          Google Drive
        </button>
        <button type="button" className={tab === "history" ? "active" : ""} onClick={() => setTab("history")}>
          History
        </button>
      </nav>

      {loadError && (
        <div className="banner error" role="alert">
          Load error: {loadError}
        </div>
      )}
      {actionError && (
        <div className="banner warn" role="alert">
          <span>{actionError}</span>
          <button type="button" onClick={() => setActionError(null)}>
            Dismiss
          </button>
        </div>
      )}

      {tab === "transfers" && (
        <section className="panel">
          <div className="toolbar">
            <button type="button" onClick={handleUploadFiles} disabled={!auth.connected}>
              ↑ Upload files
            </button>
            <span className="dest-label">Destination: {destFolder.name}</span>
          </div>

          {primaryJob ? (
            <article className="transfer-card" aria-label="Active transfer">
              <div className="card-head">
                <strong>
                  {primaryJob.direction === "upload" ? "↑" : "↓"} {primaryJob.originalName}
                </strong>
                <span>{primaryJob.state}</span>
              </div>
              <div className="card-path">{primaryJob.localPath}</div>
              <progress value={primaryJob.percentValue} max={100} />
              <div className="card-metrics-row">
                <span className="num">{primaryJob.percentText}</span>
                <span className="num" title={`${primaryJob.confirmedBytes} / ${primaryJob.totalBytes} B`}>
                  {primaryJob.fractionText}
                </span>
              </div>
              <div className="metrics-grid">
                <div>
                  <label>Transfer speed</label>
                  <div className="num">{primaryJob.speedText}</div>
                </div>
                <div>
                  <label>Remaining time</label>
                  <div className="num">{primaryJob.etaText}</div>
                </div>
                <div>
                  <label>Chunk size</label>
                  <div className="num">{primaryJob.chunkSizeText}</div>
                </div>
                <div>
                  <label>Chunks completed</label>
                  <div className="num">{primaryJob.chunksText}</div>
                </div>
                <div>
                  <label>Current chunk</label>
                  <div className="num">{primaryJob.currentChunkText}</div>
                </div>
                <div>
                  <label>Checkpoint</label>
                  <div className="num">{primaryJob.checkpointText}</div>
                </div>
              </div>
              <div className="card-actions">
                {primaryJob.state === "Paused" || primaryJob.state === "FailedRecoverable" || primaryJob.state === "ActionRequired" ? (
                  <button type="button" onClick={() => void runJobAction(() => api.resumeJob(primaryJob.id))}>
                    Resume
                  </button>
                ) : (
                  <button type="button" onClick={() => void runJobAction(() => api.pauseJob(primaryJob.id))}>
                    Pause
                  </button>
                )}
                <button type="button" onClick={() => void runJobAction(() => api.cancelJob(primaryJob.id))}>
                  Cancel
                </button>
                <button type="button" onClick={() => void handleRemoveJob(primaryJob)}>
                  Remove
                </button>
                <button type="button" onClick={() => setSelectedJobId(primaryJob.id)}>
                  Details
                </button>
              </div>
            </article>
          ) : (
            <p className="empty-state">No active transfers queued.</p>
          )}

          <table className="queue-table">
            <thead>
              <tr>
                <th>File</th>
                <th>Direction</th>
                <th>Status</th>
                <th className="num">Progress</th>
                <th className="num">Speed</th>
                <th className="num">ETA</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody>
              {activeJobs.map((j) => (
                <tr key={j.id} onClick={() => setSelectedJobId(j.id)}>
                  <td>{j.originalName}</td>
                  <td>{j.direction}</td>
                  <td>{j.state}</td>
                  <td className="num">{j.percentText}</td>
                  <td className="num">{j.speedText}</td>
                  <td className="num">{j.etaText}</td>
                  <td onClick={(e) => e.stopPropagation()}>
                    <button type="button" onClick={() => void runJobAction(() => api.cancelJob(j.id))}>
                      Cancel
                    </button>{" "}
                    <button type="button" onClick={() => void handleRemoveJob(j)}>
                      Remove
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      )}

      {tab === "drive" && (
        <section className="panel">
          <div className="toolbar">
            <div className="breadcrumbs">
              {breadcrumbs.map((b, idx) => (
                <button
                  key={b.id}
                  type="button"
                  onClick={() => {
                    setBreadcrumbs(breadcrumbs.slice(0, idx + 1));
                    void loadDrive(b.id);
                  }}
                >
                  {b.name}
                </button>
              ))}
            </div>
            <button
              type="button"
              onClick={() => {
                const cur = breadcrumbs[breadcrumbs.length - 1];
                setDestFolder(cur);
              }}
            >
              Set as Upload Destination
            </button>
            <button type="button" onClick={() => void loadDrive(breadcrumbs[breadcrumbs.length - 1].id)}>
              Refresh
            </button>
          </div>
          <table className="queue-table">
            <thead>
              <tr>
                <th>Name</th>
                <th>Type</th>
                <th className="num">Size</th>
                <th>Action</th>
              </tr>
            </thead>
            <tbody>
              {driveEntries.map((e) => (
                <tr key={e.id}>
                  <td>
                    {e.isFolder ? (
                      <button
                        type="button"
                        className="link-btn"
                        onClick={() => {
                          setBreadcrumbs([...breadcrumbs, { id: e.id, name: e.name }]);
                          void loadDrive(e.id);
                        }}
                      >
                        📁 {e.name}
                      </button>
                    ) : (
                      e.name
                    )}
                  </td>
                  <td>{e.isFolder ? "Folder" : e.mimeType}</td>
                  <td className="num">{e.isFolder ? "—" : e.size}</td>
                  <td>
                    {!e.isFolder && (
                      <button
                        type="button"
                        disabled={Boolean(e.unsupportedReason) || !e.canDownload}
                        title={e.unsupportedReason || ""}
                        onClick={() => void handleDownloadEntry(e)}
                      >
                        {e.unsupportedReason ? "Unsupported" : "Download"}
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      )}

      {tab === "history" && (
        <section className="panel">
          <table className="queue-table">
            <thead>
              <tr>
                <th>File</th>
                <th>Direction</th>
                <th>Status</th>
                <th className="num">Size</th>
                <th>Verification</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody>
              {historyJobs.map((j) => (
                <tr key={j.id} onClick={() => setSelectedJobId(j.id)}>
                  <td>{j.originalName}</td>
                  <td>{j.direction}</td>
                  <td>{j.state}</td>
                  <td className="num">{j.fractionText}</td>
                  <td>{j.verificationLevel || "—"}</td>
                  <td onClick={(e) => e.stopPropagation()}>
                    <button type="button" onClick={() => void handleRemoveJob(j)}>
                      Remove
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      )}

      {tab === "settings" && (
        <section className="panel settings-panel">
          <h2>Account & OAuth</h2>
          <textarea
            rows={4}
            placeholder="Paste Google Desktop OAuth client JSON..."
            value={oauthJson}
            onChange={(e) => setOauthJson(e.target.value)}
          />
          <div className="toolbar">
            <button
              type="button"
              onClick={() =>
                void api
                  .importOAuthClientJSON(oauthJson)
                  .then(() => setOauthJson(""))
                  .catch((e) => setActionError(String(e)))
              }
            >
              Import OAuth JSON
            </button>
            {auth.connected ? (
              <button type="button" onClick={() => void api.disconnect().then(refreshAll)}>
                Disconnect
              </button>
            ) : (
              <button
                type="button"
                onClick={() =>
                  void api
                    .signIn()
                    .then(refreshAll)
                    .catch((e) => setActionError(String(e)))
                }
              >
                Sign in with Google
              </button>
            )}
          </div>

          <h2>Telemetry & Transfer Preferences</h2>
          <div className="settings-grid">
            <label>
              Unit system
              <select
                value={prefs.unitSystem}
                onChange={(e) => setPrefs({ ...prefs, unitSystem: e.target.value as "iec" | "si" })}
              >
                <option value="iec">IEC (KiB, MiB, GiB)</option>
                <option value="si">SI (kB, MB, GB)</option>
              </select>
            </label>
            <label>
              Speed unit
              <select
                value={prefs.speedUnit}
                onChange={(e) => setPrefs({ ...prefs, speedUnit: e.target.value as Preferences["speedUnit"] })}
              >
                <option value="mib_s">MiB/s</option>
                <option value="mb_s">MB/s</option>
                <option value="mbps">Mbps</option>
              </select>
            </label>
            <label>
              Percent precision (0–6)
              <input
                type="number"
                min={0}
                max={6}
                value={prefs.percentPrecision}
                onChange={(e) => setPrefs({ ...prefs, percentPrecision: Number(e.target.value) })}
              />
            </label>
            <label>
              Chunk size
              <select
                value={prefs.chunkSizeBytes}
                onChange={(e) => setPrefs({ ...prefs, chunkSizeBytes: Number(e.target.value) })}
              >
                {[4, 8, 16, 32, 64, 128, 256].map((mib) => (
                  <option key={mib} value={mib * 1024 * 1024}>
                    {mib} MiB
                  </option>
                ))}
              </select>
            </label>
          </div>
          <button type="button" onClick={handleSavePrefs}>
            Save Preferences
          </button>
        </section>
      )}

      {inspectedJob && (
        <aside className="details-drawer" aria-label="Job details">
          <div className="card-head">
            <strong>Details: {inspectedJob.originalName}</strong>
            <button type="button" onClick={() => setSelectedJobId(null)}>
              Close
            </button>
          </div>
          <div>Exact bytes: {inspectedJob.confirmedBytes} / {inspectedJob.totalBytes}</div>
          <div>Retries: {inspectedJob.retryCount}</div>
          <div>Last error: {inspectedJob.sanitizedError || "None"}</div>
        </aside>
      )}
    </main>
  );
}

export default App;
