import type { AuthStatus, Preferences } from "./types";

interface Props {
  auth: AuthStatus;
  oauthJson: string;
  prefs: Preferences;
  onOAuthJsonChange: (value: string) => void;
  onImportOAuth: () => void;
  onChangeAccount: () => void;
  onChangePrefs: (next: Preferences) => void;
  onSavePrefs: () => void;
}

export function SettingsPanel({
  auth,
  oauthJson,
  prefs,
  onOAuthJsonChange,
  onImportOAuth,
  onChangeAccount,
  onChangePrefs,
  onSavePrefs
}: Props) {
  return (
    <section className="panel settings-panel">
      <h2>Account & OAuth</h2>
      <textarea
        rows={4}
        placeholder="Paste Google Desktop OAuth client JSON..."
        value={oauthJson}
        onChange={(e) => onOAuthJsonChange(e.target.value)}
      />
      <div className="toolbar">
        <button type="button" onClick={onImportOAuth}>
          Import OAuth JSON
        </button>
        <button type="button" onClick={onChangeAccount}>
          {auth.connected ? "Disconnect" : "Sign in with Google"}
        </button>
      </div>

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
          Speed unit
          <select
            value={prefs.speedUnit}
            onChange={(e) => onChangePrefs({ ...prefs, speedUnit: e.target.value as Preferences["speedUnit"] })}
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
            onChange={(e) => onChangePrefs({ ...prefs, percentPrecision: Number(e.target.value) })}
          />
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
        </label>
      </div>
      <button type="button" onClick={onSavePrefs}>
        Save Preferences
      </button>
    </section>
  );
}
