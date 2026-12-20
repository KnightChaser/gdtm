import { useEffect, useRef, useState } from "react";
import type { AuthStatus, Preferences, UpdateCheckResult } from "./types";

const KIB = 1024;
const MIB = 1024 * 1024;

function SpeedLimitInput({
  label,
  bps,
  onChange
}: {
  label: string;
  bps: number;
  onChange: (nextBps: number) => void;
}) {
  const [unit, setUnit] = useState<"kib" | "mib">(() =>
    bps > 0 && bps < MIB && bps % KIB === 0 ? "kib" : "mib"
  );
  const userPickedRef = useRef(false);
  useEffect(() => {
    if (!userPickedRef.current && bps > 0) {
      setUnit(bps < MIB && bps % KIB === 0 ? "kib" : "mib");
    }
  }, [bps]);
  const factor = unit === "kib" ? KIB : MIB;
  const displayVal = bps > 0 ? String(Number((bps / factor).toFixed(3))) : "0";

  return (
    <label>
      {label}
      <div className="limit-input-row">
        <input
          type="number"
          min={0}
          step="any"
          value={displayVal}
          onChange={(e) => {
            const parsed = Number(e.target.value);
            onChange(Number.isFinite(parsed) && parsed > 0 ? Math.round(parsed * factor) : 0);
          }}
        />
        <select
          aria-label={`${label} unit`}
          value={unit}
          onChange={(e) => {
            const nextUnit = e.target.value as "kib" | "mib";
            userPickedRef.current = true;
            setUnit(nextUnit);
          }}
        >
          <option value="kib">KiB/s</option>
          <option value="mib">MiB/s</option>
        </select>
      </div>
      <span className="settings-note" style={{ fontSize: "0.8em" }}>
        0 = Unlimited. Applies immediately to active transfers.
      </span>
    </label>
  );
}

interface Props {
  auth: AuthStatus;
  oauthJson: string;
  prefs: Preferences;
  onOAuthJsonChange: (value: string) => void;
  onImportOAuth: () => void;
  onChangeAccount: () => void;
  onChangePrefs: (next: Preferences) => void;
  onSavePrefs: () => void;
  hasActiveTransfer: boolean;
  clearingData: boolean;
  onOpenDataFolder: () => void;
  onRequestClearData: () => void;
  appVersion: string;
  checkingUpdate: boolean;
  updateStatus: UpdateCheckResult | null;
  onCheckUpdates: () => void;
  onOpenExternalURL: (url: string) => void;
}

export function SettingsPanel({
  auth,
  oauthJson,
  prefs,
  onOAuthJsonChange,
  onImportOAuth,
  onChangeAccount,
  onChangePrefs,
  onSavePrefs,
  hasActiveTransfer,
  clearingData,
  onOpenDataFolder,
  onRequestClearData,
  appVersion,
  checkingUpdate,
  updateStatus,
  onCheckUpdates,
  onOpenExternalURL
}: Props) {
  return (
    <section className="panel settings-panel">
      <div className="settings-card">
        <h2>Account & OAuth</h2>
        <p className="settings-note">
          Credentials and refresh tokens are encrypted locally with Windows DPAPI (current-user scope).
          Disconnect clears OAuth tokens only and preserves transfer checkpoints and your OAuth client JSON.
        </p>
        <textarea
          rows={4}
          placeholder="Paste Google Desktop OAuth client JSON..."
          value={oauthJson}
          onChange={(e) => onOAuthJsonChange(e.target.value)}
        />
        <div className="toolbar" style={{ marginTop: 10, marginBottom: 0 }}>
          <button type="button" onClick={onImportOAuth}>
            Import OAuth JSON
          </button>
          <button type="button" className={auth.connected ? "btn-danger" : "btn-primary"} onClick={onChangeAccount}>
            {auth.connected ? "Disconnect" : "Sign in with Google"}
          </button>
        </div>
      </div>

      <div className="settings-card">
        <h2>Telemetry & Transfer Preferences</h2>
        <div className="settings-grid">
          <label>
            Unit system
            <select
              value={prefs.unitSystem}
              onChange={(e) => onChangePrefs({ ...prefs, unitSystem: e.target.value as "iec" | "si" })}
            >
              <option value="iec">IEC (KiB, MiB, GiB)</option>
              <option value="si">SI (kB, MB, GB)</option>
            </select>
          </label>
          <label>
            Size unit
            <select
              value={prefs.sizeUnit ?? "auto"}
              onChange={(e) => onChangePrefs({ ...prefs, sizeUnit: e.target.value as Preferences["sizeUnit"] })}
            >
              <option value="auto">Auto</option>
              <optgroup label="Binary (IEC)">
                <option value="b">B</option>
                <option value="kib">KiB</option>
                <option value="mib">MiB</option>
                <option value="gib">GiB</option>
              </optgroup>
              <optgroup label="Decimal (SI)">
                <option value="kb">kB</option>
                <option value="mb">MB</option>
                <option value="gb">GB</option>
              </optgroup>
            </select>
          </label>
          <label>
            Speed unit
            <select
              value={prefs.speedUnit}
              onChange={(e) => onChangePrefs({ ...prefs, speedUnit: e.target.value as Preferences["speedUnit"] })}
            >
              <optgroup label="Binary (IEC)">
                <option value="b_s">B/s</option>
                <option value="kib_s">KiB/s</option>
                <option value="mib_s">MiB/s</option>
                <option value="gib_s">GiB/s</option>
              </optgroup>
              <optgroup label="Decimal (SI)">
                <option value="kb_s">kB/s</option>
                <option value="mb_s">MB/s</option>
                <option value="gb_s">GB/s</option>
              </optgroup>
              <optgroup label="Bits">
                <option value="kbps">kbps</option>
                <option value="mbps">Mbps</option>
                <option value="gbps">Gbps</option>
              </optgroup>
            </select>
          </label>
          <label>
            Percent precision (0–6)
            <input
              type="number"
              min={0}
              max={6}
              value={prefs.percentPrecision}
              onChange={(e) => onChangePrefs({ ...prefs, percentPrecision: Number(e.target.value) })}
            />
          </label>
          <label>
            Byte precision (0–4)
            <input
              type="number"
              min={0}
              max={4}
              value={prefs.bytePrecision}
              onChange={(e) => onChangePrefs({ ...prefs, bytePrecision: Number(e.target.value) })}
            />
          </label>
          <label>
            Speed precision (0–4)
            <input
              type="number"
              min={0}
              max={4}
              value={prefs.speedPrecision}
              onChange={(e) => onChangePrefs({ ...prefs, speedPrecision: Number(e.target.value) })}
            />
          </label>
          <label>
            ETA format
            <select
              value={prefs.etaFormat}
              onChange={(e) => onChangePrefs({ ...prefs, etaFormat: e.target.value as "hhmmss" | "compact" })}
            >
              <option value="hhmmss">HH:MM:SS</option>
              <option value="compact">Compact (e.g. 56m 58s)</option>
            </select>
          </label>
          <label>
            Chunk size
            <select
              value={prefs.chunkSizeBytes}
              onChange={(e) => onChangePrefs({ ...prefs, chunkSizeBytes: Number(e.target.value) })}
            >
              {[4, 8, 16, 32, 64, 128, 256].map((mib) => (
                <option key={mib} value={mib * 1024 * 1024}>
                  {mib} MiB
                </option>
              ))}
            </select>
            <span className="settings-note" style={{ fontSize: "0.8em" }}>
              Applies to new transfers only; paused jobs keep their original size.
            </span>
          </label>
          <label>
            Max concurrent small files (1–16)
            <input
              type="number"
              min={1}
              max={16}
              value={prefs.maxConcurrentFiles ?? 4}
              onChange={(e) => onChangePrefs({ ...prefs, maxConcurrentFiles: Number(e.target.value) })}
            />
            <span className="settings-note" style={{ fontSize: "0.8em" }}>
              Combined upload + download slots. 1 = serial; larger files run exclusively.
            </span>
          </label>
          <label>
            Parallel small-file threshold (MiB, 1–64)
            <input
              type="number"
              min={1}
              max={64}
              value={prefs.parallelFileMaxMiB ?? 4}
              onChange={(e) => onChangePrefs({ ...prefs, parallelFileMaxMiB: Number(e.target.value) })}
            />
            <span className="settings-note" style={{ fontSize: "0.8em" }}>
              Files up to this size may run in parallel; independent of chunk size.
            </span>
          </label>
          <label>
            Max automatic request retries (0–8)
            <input
              type="number"
              min={0}
              max={8}
              value={prefs.maxRequestRetries ?? 3}
              onChange={(e) => onChangePrefs({ ...prefs, maxRequestRetries: Number(e.target.value) })}
            />
            <span className="settings-note" style={{ fontSize: "0.8em" }}>
              0 disables automatic transient retries.
            </span>
          </label>
          <label>
            Retry base delay (s, 1–10)
            <input
              type="number"
              min={1}
              max={10}
              value={prefs.retryBaseSeconds ?? 1}
              onChange={(e) => onChangePrefs({ ...prefs, retryBaseSeconds: Number(e.target.value) })}
            />
          </label>
          <label>
            Retry max cap (s, 1–300)
            <input
              type="number"
              min={1}
              max={300}
              value={prefs.retryCapSeconds ?? 60}
              onChange={(e) => onChangePrefs({ ...prefs, retryCapSeconds: Number(e.target.value) })}
            />
            <span className="settings-note" style={{ fontSize: "0.8em" }}>
              Must be &gt;= base. Server delays above cap pause for manual resume.
            </span>
          </label>
          <SpeedLimitInput
            label="Upload speed limit"
            bps={prefs.uploadLimitBps ?? 0}
            onChange={(next) => onChangePrefs({ ...prefs, uploadLimitBps: next })}
          />
          <SpeedLimitInput
            label="Download speed limit"
            bps={prefs.downloadLimitBps ?? 0}
            onChange={(next) => onChangePrefs({ ...prefs, downloadLimitBps: next })}
          />
          <label>
            Theme
            <select
              value={prefs.theme}
              onChange={(e) => onChangePrefs({ ...prefs, theme: e.target.value as Preferences["theme"] })}
            >
              <option value="system">System</option>
              <option value="dark">Dark</option>
              <option value="light">Light</option>
            </select>
          </label>
          <label>
            Batch download conflicts
            <select
              value={prefs.batchDownloadConflictPolicy ?? "rename"}
              onChange={(e) =>
                onChangePrefs({
                  ...prefs,
                  batchDownloadConflictPolicy: e.target.value as Preferences["batchDownloadConflictPolicy"]
                })
              }
            >
              <option value="rename">Auto-rename (default)</option>
              <option value="skip">Skip existing files</option>
              <option value="replace">Replace existing files</option>
            </select>
          </label>
          <label className="settings-checkbox">
            <input
              type="checkbox"
              checked={prefs.localeGrouping}
              onChange={(e) => onChangePrefs({ ...prefs, localeGrouping: e.target.checked })}
            />
            Digit grouping (1,000 vs 1000)
          </label>
          <label className="settings-checkbox">
            <input
              type="checkbox"
              checked={Boolean(prefs.animateNumbers)}
              onChange={(e) => onChangePrefs({ ...prefs, animateNumbers: e.target.checked })}
            />
            Animate numbers (rolling counter)
          </label>
          <label className="settings-checkbox">
            <input
              type="checkbox"
              checked={prefs.notifyOnQueueComplete ?? true}
              onChange={(e) => onChangePrefs({ ...prefs, notifyOnQueueComplete: e.target.checked })}
            />
            Notify when queue completes (flash taskbar &amp; toast)
          </label>
          <label className="settings-checkbox">
            <input
              type="checkbox"
              checked={Boolean(prefs.playSoundOnQueueComplete)}
              onChange={(e) => onChangePrefs({ ...prefs, playSoundOnQueueComplete: e.target.checked })}
            />
            Play system sound when queue completes
          </label>
        </div>
        <button type="button" className="btn-primary" onClick={onSavePrefs}>
          Save Preferences
        </button>
      </div>

      <div className="settings-card">
        <h2>Local Data</h2>
        <p className="settings-note">
          Local state (SQLite database, checkpoints, preferences, and encrypted OAuth credentials) is stored in{" "}
          <code>%LOCALAPPDATA%\gdtm\</code>. Clearing local data resets everything and signs you out, without deleting
          Google Drive files or completed downloads.
        </p>
        <div className="toolbar" style={{ marginTop: 10, marginBottom: 0 }}>
          <button type="button" onClick={onOpenDataFolder}>
            Open data folder
          </button>
          <button
            type="button"
            className="btn-danger"
            disabled={clearingData || hasActiveTransfer}
            title={hasActiveTransfer ? "Pause or cancel active transfers before clearing local data" : undefined}
            onClick={onRequestClearData}
          >
            {clearingData ? "Clearing..." : "Clear local data"}
          </button>
        </div>
      </div>

      <div className="settings-card">
        <h2>About</h2>
        <p className="settings-note">
          <strong>gdtm — Google Drive Transfer Manager</strong> · Version <span className="num">v{appVersion}</span>
        </p>
        <div className="toolbar" style={{ marginTop: 10, marginBottom: 0 }}>
          <button type="button" disabled={checkingUpdate} onClick={onCheckUpdates}>
            {checkingUpdate ? "Checking..." : "Check for updates"}
          </button>
          <button type="button" onClick={() => onOpenExternalURL("https://github.com/KnightChaser/gdtm")}>
            GitHub Repository
          </button>
        </div>
        {updateStatus && (
          <div className="toolbar" style={{ marginTop: 10, marginBottom: 0 }}>
            {updateStatus.hasUpdate ? (
              <>
                <span className="settings-note" style={{ margin: 0 }}>
                  Update available: <strong className="num">v{updateStatus.latestVersion}</strong> (checked{" "}
                  {updateStatus.checkedAt})
                </span>
                <button
                  type="button"
                  className="btn-primary"
                  onClick={() => onOpenExternalURL(updateStatus.releaseUrl)}
                >
                  Open Release Page
                </button>
              </>
            ) : (
              <span className="settings-note" style={{ margin: 0 }}>
                You are up to date (<span className="num">v{updateStatus.currentVersion}</span> · checked{" "}
                {updateStatus.checkedAt}).
              </span>
            )}
          </div>
        )}
      </div>
    </section>
  );
}
