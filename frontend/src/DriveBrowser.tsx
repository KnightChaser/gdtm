import { useEffect, useRef, useState } from "react";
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
  onDownloadBatch: (entries: RemoteEntry[]) => void;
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

export function DriveBrowser({
  breadcrumbs,
  entries,
  prefs,
  onNavigate,
  onSetDestination,
  onRefresh,
  onDownload,
  onDownloadBatch,
  onOpenInDrive
}: Props) {
  const current = breadcrumbs[breadcrumbs.length - 1];
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set());
  const [anchorIdx, setAnchorIdx] = useState<number | null>(null);
  const [marquee, setMarquee] = useState<{ x1: number; y1: number; x2: number; y2: number } | null>(null);
  const wrapRef = useRef<HTMLDivElement | null>(null);
  const rowRefs = useRef<Record<string, HTMLTableRowElement | null>>({});

  useEffect(() => {
    setSelectedIds(new Set());
    setAnchorIdx(null);
  }, [entries]);

  const isSelectable = (e: RemoteEntry) => !e.isFolder && !e.unsupportedReason && e.canDownload;
  const selectedEntries = entries.filter((e) => selectedIds.has(e.id) && isSelectable(e));

  const handleRowClick = (idx: number, entry: RemoteEntry, ev: React.MouseEvent) => {
    if (!isSelectable(entry)) return;
    if (ev.shiftKey && anchorIdx !== null) {
      const lo = Math.min(anchorIdx, idx);
      const hi = Math.max(anchorIdx, idx);
      const next = new Set(ev.ctrlKey || ev.metaKey ? selectedIds : []);
      for (let i = lo; i <= hi; i++) {
        if (isSelectable(entries[i])) next.add(entries[i].id);
      }
      setSelectedIds(next);
      return;
    }
    if (ev.ctrlKey || ev.metaKey) {
      setSelectedIds((prev) => {
        const next = new Set(prev);
        if (next.has(entry.id)) next.delete(entry.id);
        else next.add(entry.id);
        return next;
      });
      setAnchorIdx(idx);
      return;
    }
    setSelectedIds(new Set([entry.id]));
    setAnchorIdx(idx);
  };

  return (
    <section
      className="panel"
      tabIndex={0}
      onKeyDown={(ev) => {
        if ((ev.ctrlKey || ev.metaKey) && ev.key.toLowerCase() === "a") {
          ev.preventDefault();
          setSelectedIds(new Set(entries.filter(isSelectable).map((e) => e.id)));
        }
      }}
    >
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
          {selectedEntries.length > 0 && (
            <>
              <button type="button" className="btn-primary" onClick={() => onDownloadBatch(selectedEntries)}>
                Download selected ({selectedEntries.length})
              </button>
              <button type="button" onClick={() => setSelectedIds(new Set())}>
                Clear selection
              </button>
            </>
          )}
          <button type="button" className="btn-primary" onClick={() => onSetDestination(current)}>
            Set as Upload Destination
          </button>
          <button type="button" onClick={() => onRefresh(current.id)}>
            Refresh
          </button>
        </div>
      </div>
      {entries.length > 0 ? (
        <div
          ref={wrapRef}
          className="drive-table-wrap"
          onMouseDown={(ev) => {
            if (ev.button !== 0) return;
            const target = ev.target as HTMLElement;
            if (target.closest("button, input, a")) return;
            const box = wrapRef.current?.getBoundingClientRect();
            if (!box) return;
            const startX = ev.clientX - box.left;
            const startY = ev.clientY - box.top;
            let moved = false;

            const onMove = (me: MouseEvent) => {
              const curX = me.clientX - box.left;
              const curY = me.clientY - box.top;
              if (!moved && Math.hypot(curX - startX, curY - startY) < 6) return;
              moved = true;
              setMarquee({ x1: startX, y1: startY, x2: curX, y2: curY });
              const selLeft = Math.min(me.clientX, ev.clientX);
              const selRight = Math.max(me.clientX, ev.clientX);
              const selTop = Math.min(me.clientY, ev.clientY);
              const selBottom = Math.max(me.clientY, ev.clientY);
              const next = new Set<string>();
              for (const entry of entries) {
                if (!isSelectable(entry)) continue;
                const rowEl = rowRefs.current[entry.id];
                if (!rowEl) continue;
                const r = rowEl.getBoundingClientRect();
                if (r.right >= selLeft && r.left <= selRight && r.bottom >= selTop && r.top <= selBottom) {
                  next.add(entry.id);
                }
              }
              setSelectedIds(next);
            };
            const onUp = () => {
              setMarquee(null);
              window.removeEventListener("mousemove", onMove);
              window.removeEventListener("mouseup", onUp);
            };
            window.addEventListener("mousemove", onMove);
            window.addEventListener("mouseup", onUp);
          }}
        >
          {marquee && (
            <div
              className="marquee-box"
              style={{
                left: Math.min(marquee.x1, marquee.x2),
                top: Math.min(marquee.y1, marquee.y2),
                width: Math.abs(marquee.x2 - marquee.x1),
                height: Math.abs(marquee.y2 - marquee.y1)
              }}
            />
          )}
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
              {entries.map((e, idx) => (
                <tr
                  key={e.id}
                  ref={(el) => {
                    rowRefs.current[e.id] = el;
                  }}
                  className={selectedIds.has(e.id) ? "selected" : ""}
                  onClick={(ev) => handleRowClick(idx, e, ev)}
                >
                  <td className="cell-truncate" title={e.name} onClick={(ev) => ev.stopPropagation()}>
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
                  <td onClick={(ev) => ev.stopPropagation()}>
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
        </div>
      ) : (
        <p className="empty-state">This folder is empty.</p>
      )}
    </section>
  );
}
