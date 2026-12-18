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
}

export function DriveBrowser({ breadcrumbs, entries, onNavigate, onSetDestination, onRefresh, onDownload }: Props) {
  const current = breadcrumbs[breadcrumbs.length - 1];
  return (
    <section className="panel">
      <div className="toolbar">
        <div className="breadcrumbs">
          {breadcrumbs.map((b, idx) => (
            <button
              key={b.id}
              type="button"
              onClick={() => onNavigate(breadcrumbs.slice(0, idx + 1), b.id)}
            >
              {b.name}
            </button>
          ))}
        </div>
        <button type="button" onClick={() => onSetDestination(current)}>
          Set as Upload Destination
        </button>
        <button type="button" onClick={() => onRefresh(current.id)}>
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
          {entries.map((e) => (
            <tr key={e.id}>
              <td>
                {e.isFolder ? (
                  <button
                    type="button"
                    className="link-btn"
                    onClick={() => onNavigate([...breadcrumbs, { id: e.id, name: e.name }], e.id)}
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
    </section>
  );
}
