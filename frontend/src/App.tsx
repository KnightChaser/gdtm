import { useCallback, useEffect, useState } from "react";
import { JobActions, displayState, primaryTransfer, type JobCommand } from "./JobActions";
import { useTransferJobs } from "./useTransferJobs";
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
  const { jobs, refresh, forget, error: transferError } = useTransferJobs(api);
  const [pending, setPending] = useState<Record<string, JobCommand>>({});
  const [savedPrefs, setSavedPrefs] = useState(DEFAULT_PREFS);
  const [draft, setDraft] = useState<Preferences | null>(null);
  const prefs = draft ?? savedPrefs;
  const [destFolder, setDestFolder] = useState<{ id: string; name: string }>({ id: "root", name: "My Drive" });
  const [breadcrumbs, setBreadcrumbs] = useState<Array<{ id: string; name: string }>>([{ id: "root", name: "My Drive" }]);
  const [driveEntries, setDriveEntries] = useState<RemoteEntry[]>([]);
  const [selectedJobId, setSelectedJobId] = useState<string | null>(null);
  const [oauthJson, setOauthJson] = useState("");
  const [loadError, setLoadError] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);

  useEffect(() => {
    let active = true;
    Promise.all([api.getAuthStatus(), api.getPreferences()])
      .then(([status, preferences]) => {
        if (!active) return;
        setAuth(status);
        setSavedPrefs(preferences);
      })
      .catch(() => {
        if (active) setLoadError("Could not load account or preferences.");
      });
    return () => { active = false; };
  }, [api]);

  const changeAccount = async () => {
    setActionError(null);
    try {
      if (auth.connected) {
        await api.disconnect();
        setAuth({ connected: false });
      } else {
        setAuth(await api.signIn());
      }
      await refresh();
    } catch {
      setActionError(auth.connected ? "Could not disconnect." : "Could not sign in.");
    }
  };

  const loadDrive = useCallback(
    async (folderID: string) => {
      try {
        const res = await api.listDriveFolder(folderID, "");
        setDriveEntries(res.entries);
        setLoadError(null);
      } catch {
        setActionError("Could not load this folder.");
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
      await refresh();
    } catch {
      setActionError("Could not enqueue the upload.");
    }
  };

  const handleDownloadEntry = async (entry: RemoteEntry) => {
    setActionError(null);
    try {
      const dir = await api.pickLocalDirectory();
      if (!dir) return;
      await api.enqueueDownload(entry.id, dir);
      setTab("transfers");
      await refresh();
    } catch {
      setActionError("Could not enqueue the download.");
    }
  };

  const handleSavePrefs = async () => {
    setActionError(null);
    try {
      await api.savePreferences(prefs);
      setSavedPrefs(prefs);
      setDraft(current => current === prefs ? null : current);
      await refresh();
    } catch {
      setActionError("Could not save preferences.");
    }
  };

  const runJobAction = async (job: JobView, command: JobCommand) => {
    const { id } = job;
    if (pending[id]) return;
    if (command === "Accept unverified") {
      const message = `Drive supplied no checksum for "${job.originalName}". Accept this transfer without verifying its content?`;
      if (!window.confirm(message)) return;
    }
    if (command === "Restart upload") {
      const message = `Restart "${job.originalName}" from byte zero? Drive will first be checked for a completed upload.`;
      if (!window.confirm(message)) return;
    }
    if (command === "Remove") {
      const message = [
        `Remove "${job.originalName}" from the queue?`,
        "Incomplete remote upload sessions or local .part files will be discarded. " +
          "Original local files and completed Drive files are not deleted."
      ].join("\n\n");
      if (!window.confirm(message)) return;
    }

    const actions = {
      Pause: () => api.pauseJob(id),
      Resume: () => api.resumeJob(id),
      "Accept unverified": () => api.acknowledgeUnverified(id),
      "Restart upload": () => api.restartExpiredUpload(id),
      Cancel: () => api.cancelJob(id),
      Remove: () => api.removeJob(id)
    };
    setPending(current => ({ ...current, [id]: command }));
    setActionError(null);
    try {
      await actions[command]();
      if (command === "Remove") {
        forget(id);
        setSelectedJobId(current => current === id ? null : current);
      }
    } catch {
      setActionError(`Could not ${command.toLowerCase()} the transfer. Check its status and try again.`);
    } finally {
      // A command can partially succeed even if remote cleanup fails.
      await refresh();
      setPending(current => {
        const next = { ...current };
        delete next[id];
        return next;
      });
    }
  };

  function jobActions(job: JobView, location: "card" | "queue" | "history") {
    return <JobActions job={job} location={location} pending={pending[job.id]} onCommand={runJobAction} />;
  }

  const activeJobs = jobs.filter((j) => j.state !== "Completed" && j.state !== "Cancelled");
  const historyJobs = jobs.filter((j) => j.state === "Completed" || j.state === "Cancelled");
  const primaryJob = primaryTransfer(activeJobs);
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

      {(loadError || transferError) && (
        <div className="banner error" role="alert">
          Load error: {loadError || transferError}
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
                <span>{displayState(primaryJob, pending[primaryJob.id])}</span>
              </div>
              <div className="card-path">{primaryJob.localPath}</div>
              <progress aria-label="Confirmed progress" value={primaryJob.percentValue} max={100} />
              <div className="card-metrics-row">
                <span className="num">{primaryJob.percentText}</span>
                <span className="num" title={`${primaryJob.confirmedBytes} / ${primaryJob.totalBytes} B`}>
                  {primaryJob.fractionText}
                </span>
              </div>
              {primaryJob.state === "Transferring" && <LocalActivity job={primaryJob} />}
              {(primaryJob.state === "Preparing" || primaryJob.state === "Verifying") && primaryJob.hash && (
                <HashProgressPanel hash={primaryJob.hash} />
              )}
              <div className="metrics-grid">
                <div>
                  <label>Local I/O speed</label>
                  <div className="num">{primaryJob.speedText}</div>
                </div>
                <div>
                  <label>ETA from confirmed progress</label>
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
              {primaryJob.verificationResult && <p>Verification: {verificationText(primaryJob)}</p>}
              {primaryJob.sanitizedError && <p role="alert">{primaryJob.sanitizedError}</p>}
              <div className="card-actions">
                {jobActions(primaryJob, "card")}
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
                <th className="num">Local speed</th>
                <th className="num">ETA</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody>
              {activeJobs.map((j) => (
                <tr key={j.id} onClick={() => setSelectedJobId(j.id)}>
                  <td>{j.originalName}</td>
                  <td>{j.direction}</td>
                  <td>{displayState(j, pending[j.id])}</td>
                  <td className="num">{j.percentText}</td>
                  <td className="num">{j.speedText}</td>
                  <td className="num">{j.etaText}</td>
                  <td onClick={(e) => e.stopPropagation()}>
                    {jobActions(j, "queue")}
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
                  <td>{displayState(j, pending[j.id])}</td>
                  <td className="num">{j.fractionText}</td>
                  <td>{verificationText(j)}</td>
                  <td onClick={(e) => e.stopPropagation()}>
                    {jobActions(j, "history")}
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
                  .catch(() => setActionError("Could not import OAuth settings."))
              }
            >
              Import OAuth JSON
            </button>
            <button type="button" onClick={changeAccount}>
              {auth.connected ? "Disconnect" : "Sign in with Google"}
            </button>
          </div>

          <h2>Telemetry & Transfer Preferences</h2>
          <div className="settings-grid">
            <label>
              Unit system
              <select
                value={prefs.unitSystem}
                onChange={(e) => setDraft({ ...prefs, unitSystem: e.target.value as "iec" | "si" })}
              >
                <option value="iec">IEC (KiB, MiB, GiB)</option>
                <option value="si">SI (kB, MB, GB)</option>
              </select>
            </label>
            <label>
              Speed unit
              <select
                value={prefs.speedUnit}
                onChange={(e) => setDraft({ ...prefs, speedUnit: e.target.value as Preferences["speedUnit"] })}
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
                onChange={(e) => setDraft({ ...prefs, percentPrecision: Number(e.target.value) })}
              />
            </label>
            <label>
              Chunk size
              <select
                value={prefs.chunkSizeBytes}
                onChange={(e) => setDraft({ ...prefs, chunkSizeBytes: Number(e.target.value) })}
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
          <div>Verification: {verificationText(inspectedJob)}</div>
          <div>Last error: {inspectedJob.sanitizedError || "None"}</div>
        </aside>
      )}
    </main>
  );
}

function verificationText(job: JobView) {
  const missing = job.direction === "upload" && job.state === "Completed" ? "Not verified" : "—";
  if (job.verificationResult === "acknowledged_unverified") return "Unverified (accepted)";
  if (job.verificationResult === "no_remote_checksum") return "Unverified (no Drive checksum)";
  const result = job.verificationResult || missing;
  return job.verificationLevel ? `${job.verificationLevel} · ${result}` : result;
}

function LocalActivity({ job }: { job: JobView }) {
  const upload = job.direction === "upload";
  return (
    <div className="local-activity">
      <span>Local activity · {upload ? "Request body read" : "Temporary file written"}</span>
      <strong className="num" title={`${job.inFlightBytes} B`}>{job.activityText}</strong>
      <small>
        {upload
          ? "Reads may be buffered before upload. Progress changes only after confirmation."
          : "Writes are confirmed after the file is synced and the checkpoint is saved."}
      </small>
    </div>
  );
}

const HASH_PHASE_LABELS: Record<string, string> = {
  fingerprint: "Fingerprinting source file",
  revalidate: "Revalidating source file",
  verify_upload: "Verifying uploaded source",
  verify_download: "Verifying downloaded file"
};

function HashProgressPanel({ hash }: { hash: NonNullable<JobView["hash"]> }) {
  const label = HASH_PHASE_LABELS[hash.phase] ?? "Hashing file";
  return (
    <div className="local-activity hash-progress">
      <span>{label}</span>
      <progress aria-label={label} value={hash.percentValue} max={100} />
      <div className="card-metrics-row">
        <span className="num">{hash.percentText}</span>
        <span className="num" title={`${hash.processedBytes} / ${hash.totalBytes} B`}>
          {hash.fractionText}
        </span>
        <span className="num">{hash.speedText} · ETA {hash.etaText}</span>
      </div>
      <small>Local scan only — not a resumable transfer checkpoint.</small>
    </div>
  );
}

export default App;
