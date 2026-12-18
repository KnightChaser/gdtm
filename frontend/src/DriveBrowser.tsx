import type { RemoteEntry } from "./types";

interface Breadcrumb {
  id: string;
  name: string;
}

interface Props {
  breadcrumbs: Breadcrumb[];
  entries: RemoteEntry[];
  onNavigate: (nextBreadcrumbs: Breadcrumb[], folderId: string) => void;
  onSetDestination: (folder: Breadcrumb) => void;
  onRefresh: (folderId: string) => void;
  onDownload: (entry: RemoteEntry) => void;
  onOpenInDrive: (entry: RemoteEntry) => void;
}

function formatEntrySize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return "—";
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let idx = 0;
  let val = bytes;
  while (idx < units.length - 1 && val >= 1024) {
    val /= 1024;
    idx++;
  }
  return idx === 0 ? `${bytes} B` : `${val.toFixed(2)} ${units[idx]}`;
}

export function DriveBrowser({ breadcrumbs, entries, onNavigate, onSetDestination, onRefresh, onDownload, onOpenInDrive }: Props) {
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
                  {e.isFolder ? "—" : formatEntrySize(e.size)}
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
