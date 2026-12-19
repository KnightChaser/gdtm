import type { Preferences, RemoteEntry } from "./types";

interface Breadcrumb {
  id: string;
  name: string;
}

interface Props {
  breadcrumbs: Breadcrumb[];
  entries: RemoteEntry[];
  prefs?: Pick<Preferences, "unitSystem" | "sizeUnit" | "bytePrecision" | "localeGrouping">;
  onNavigate: (nextBreadcrumbs: Breadcrumb[], folderId: string) => void;
  onSetDestination: (folder: Breadcrumb) => void;
  onRefresh: (folderId: string) => void;
  onDownload: (entry: RemoteEntry) => void;
  onOpenInDrive: (entry: RemoteEntry) => void;
}

function formatEntrySize(
  bytes: number,
  prefs?: Pick<Preferences, "unitSystem" | "sizeUnit" | "bytePrecision" | "localeGrouping">
): string {
  if (!Number.isFinite(bytes) || bytes < 0) return "—";
  const precision = prefs?.bytePrecision ?? 2;
  const grouping = prefs?.localeGrouping ?? true;
  const sizeUnit = prefs?.sizeUnit ?? "auto";
  const fixed: Record<string, { div: number; label: string; isBytes?: boolean }> = {
    b: { div: 1, label: "B", isBytes: true },
    kib: { div: 1024, label: "KiB" },
    mib: { div: 1024 * 1024, label: "MiB" },
    gib: { div: 1024 * 1024 * 1024, label: "GiB" },
    kb: { div: 1000, label: "kB" },
    mb: { div: 1000 * 1000, label: "MB" },
    gb: { div: 1000 * 1000 * 1000, label: "GB" }
  };
  let div = 1;
  let label = "B";
  let isBytes = false;
  if (sizeUnit !== "auto" && fixed[sizeUnit]) {
    ({ div, label, isBytes = false } = fixed[sizeUnit]);
  } else {
    const base = prefs?.unitSystem === "si" ? 1000 : 1024;
    const units = prefs?.unitSystem === "si" ? ["B", "kB", "MB", "GB", "TB"] : ["B", "KiB", "MiB", "GiB", "TiB"];
    let idx = 0;
    let val = bytes;
    while (idx < units.length - 1 && val >= base) {
      val /= base;
      idx++;
    }
    div = Math.pow(base, idx);
    label = units[idx];
    isBytes = idx === 0;
  }
  const numStr = isBytes ? String(Math.round(bytes)) : (bytes / div).toFixed(precision);
  if (!grouping) return `${numStr} ${label}`;
  const [intPart, fracPart] = numStr.split(".");
  const grouped = intPart.replace(/\B(?=(\d{3})+(?!\d))/g, ",");
  return `${fracPart !== undefined ? `${grouped}.${fracPart}` : grouped} ${label}`;
}

export function DriveBrowser({ breadcrumbs, entries, prefs, onNavigate, onSetDestination, onRefresh, onDownload, onOpenInDrive }: Props) {
  const current = breadcrumbs[breadcrumbs.length - 1];
  return (
    <section className="panel">
      <div className="toolbar">
        <div className="breadcrumbs">
          {breadcrumbs.map((b, idx) => (
            <span key={b.id} className="breadcrumbs">
              {idx > 0 && <span className="crumb-sep">/</span>}
              <button
                type="button"
                className="link-btn"
                onClick={() => onNavigate(breadcrumbs.slice(0, idx + 1), b.id)}
              >
                {b.name}
              </button>
            </span>
          ))}
        </div>
        <div className="card-actions-group">
          <button type="button" className="btn-primary" onClick={() => onSetDestination(current)}>
            Set as Upload Destination
          </button>
          <button type="button" onClick={() => onRefresh(current.id)}>
            Refresh
          </button>
        </div>
      </div>
      {entries.length > 0 ? (
        <table className="queue-table">
          <thead>
            <tr>
              <th>Name</th>
              <th className="col-type">Type</th>
              <th className="num col-size">Size</th>
              <th className="col-drive-action">Action</th>
            </tr>
          </thead>
          <tbody>
            {entries.map((e) => (
              <tr key={e.id}>
                <td className="cell-truncate" title={e.name}>
                  {e.isFolder ? (
                    <button
                      type="button"
                      className="link-btn cell-truncate"
                      title={e.name}
                      onClick={() => onNavigate([...breadcrumbs, { id: e.id, name: e.name }], e.id)}
                    >
                      📁 {e.name}
                    </button>
                  ) : (
                    <button
                      type="button"
                      className="link-btn cell-truncate"
                      title={`Open ${e.name} in Google Drive`}
                      onClick={() => onOpenInDrive(e)}
                    >
                      {e.name}
                    </button>
                  )}
                </td>
                <td className="cell-truncate" title={e.isFolder ? "Folder" : e.mimeType}>
                  {e.isFolder ? "Folder" : e.mimeType}
                </td>
                <td className="num" title={e.isFolder ? "" : `${e.size} B`}>
                  {e.isFolder ? "—" : formatEntrySize(e.size, prefs)}
                </td>
                <td>
                  {!e.isFolder && (
                    <button
                      type="button"
                      disabled={Boolean(e.unsupportedReason) || !e.canDownload}
                      title={e.unsupportedReason || ""}
                      onClick={() => onDownload(e)}
                    >
                      {e.unsupportedReason ? "Unsupported" : "Download"}
                    </button>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : (
        <p className="empty-state">This folder is empty.</p>
      )}
    </section>
  );
}
