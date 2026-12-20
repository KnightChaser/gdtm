import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { formatSize } from "./format";
import { PaginationBar } from "./PaginationBar";
import type { DriveThumbnail, Preferences, RemoteEntry } from "./types";

function EyeIcon() {
  return (
    <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M1 12s4-8 11-8 11 8 11 8-4 8-11 8-11-8-11-8z" />
      <circle cx="12" cy="12" r="3" />
    </svg>
  );
}

function DownloadIcon() {
  return (
    <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4" />
      <polyline points="7 10 12 15 17 10" />
      <line x1="12" y1="15" x2="12" y2="3" />
    </svg>
  );
}

function renderHighlightedName(name: string, query: string) {
  const q = query.trim();
  if (!q) return name;
  const lowerName = name.toLowerCase();
  const lowerQ = q.toLowerCase();
  const parts: Array<string | JSX.Element> = [];
  let cursor = 0;
  let key = 0;
  while (cursor < name.length) {
    const idx = lowerName.indexOf(lowerQ, cursor);
    if (idx < 0) {
      parts.push(name.slice(cursor));
      break;
    }
    if (idx > cursor) {
      parts.push(name.slice(cursor, idx));
    }
    parts.push(
      <strong key={key++} className="search-match">
        {name.slice(idx, idx + q.length)}
      </strong>
    );
    cursor = idx + q.length;
  }
  return <>{parts}</>;
}

interface Breadcrumb {
  id: string;
  name: string;
}

type DriveSort = "name_asc" | "name_desc" | "size_desc" | "size_asc" | "modified_desc" | "modified_asc";

const nameCollator = new Intl.Collator(undefined, { numeric: true, sensitivity: "base" });

function formatShortDate(iso: string): string {
  if (!iso) return "—";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "—";
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

interface Props {
  breadcrumbs: Breadcrumb[];
  entries: RemoteEntry[];
  loading?: boolean;
  accountKey?: string;
  prefs?: Pick<Preferences, "unitSystem" | "sizeUnit" | "bytePrecision" | "localeGrouping">;
  onNavigate: (nextBreadcrumbs: Breadcrumb[], folderId: string) => void;
  onSetDestination: (folder: Breadcrumb, pathCrumbs?: Breadcrumb[]) => void;
  onRefresh: (folderId: string) => void;
  onCreateFolder: (parentId: string, name: string) => Promise<void>;
  onRenameEntry: (entry: RemoteEntry, newName: string) => Promise<void>;
  onTrashEntries: (entries: RemoteEntry[]) => Promise<void>;
  onDownload: (entry: RemoteEntry) => void;
  onDownloadBatch: (entries: RemoteEntry[]) => void;
  onGetThumbnail: (fileId: string) => Promise<DriveThumbnail>;
  onOpenInDrive: (entry: RemoteEntry) => void;
}

export function DriveBrowser({
  breadcrumbs,
  entries,
  loading = false,
  accountKey = "",
  prefs,
  onNavigate,
  onSetDestination,
  onRefresh,
  onCreateFolder,
  onRenameEntry,
  onTrashEntries,
  onDownload,
  onDownloadBatch,
  onGetThumbnail,
  onOpenInDrive
}: Props) {
  const current = breadcrumbs[breadcrumbs.length - 1];
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set());
  const [anchorIdx, setAnchorIdx] = useState<number | null>(null);
  const [marquee, setMarquee] = useState<{ x1: number; y1: number; x2: number; y2: number } | null>(null);
  const [searchQuery, setSearchQuery] = useState("");
  const [sortBy, setSortBy] = useState<DriveSort>("name_asc");
  const [page, setPage] = useState(1);
  const DRIVE_PAGE_SIZE = 50;
  const [newFolderOpen, setNewFolderOpen] = useState(false);
  const [newFolderName, setNewFolderName] = useState("");
  const [creatingFolder, setCreatingFolder] = useState(false);
  const [newFolderError, setNewFolderError] = useState<string | null>(null);
  const [contextMenu, setContextMenu] = useState<{ x: number; y: number; entry: RemoteEntry | null } | null>(null);
  const [renameTarget, setRenameTarget] = useState<RemoteEntry | null>(null);
  const [renameValue, setRenameValue] = useState("");
  const [renaming, setRenaming] = useState(false);
  const [renameError, setRenameError] = useState<string | null>(null);
  const [trashTargets, setTrashTargets] = useState<RemoteEntry[] | null>(null);
  const [trashing, setTrashing] = useState(false);
  const [previewEntry, setPreviewEntry] = useState<RemoteEntry | null>(null);
  const [thumbUrl, setThumbUrl] = useState<string | null>(null);
  const [thumbLoading, setThumbLoading] = useState(false);
  const [thumbError, setThumbError] = useState<string | null>(null);
  const wrapRef = useRef<HTMLDivElement | null>(null);
  const rowRefs = useRef<Record<string, HTMLTableRowElement | null>>({});
  const thumbCacheRef = useRef<Map<string, string>>(new Map());
  const previewReqRef = useRef(0);
  const MAX_THUMB_CACHE = 40;

  useEffect(() => {
    thumbCacheRef.current.clear();
  }, [accountKey]);

  useEffect(() => {
    setSelectedIds(new Set());
    setAnchorIdx(null);
    setSearchQuery("");
    setPreviewEntry(null);
    setContextMenu(null);
  }, [entries]);

  useEffect(() => {
    if (!contextMenu) return;
    const close = () => setContextMenu(null);
    const onKey = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") close();
    };
    window.addEventListener("click", close);
    window.addEventListener("scroll", close, true);
    window.addEventListener("resize", close);
    window.addEventListener("keydown", onKey);
    return () => {
      window.removeEventListener("click", close);
      window.removeEventListener("scroll", close, true);
      window.removeEventListener("resize", close);
      window.removeEventListener("keydown", onKey);
    };
  }, [contextMenu]);

  const filteredEntries = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    const list = q ? entries.filter((e) => e.name.toLowerCase().includes(q)) : [...entries];
    list.sort((a, b) => {
      if (a.isFolder !== b.isFolder) return a.isFolder ? -1 : 1;
      switch (sortBy) {
        case "name_desc":
          return nameCollator.compare(b.name, a.name);
        case "size_desc":
          return b.size - a.size || nameCollator.compare(a.name, b.name);
        case "size_asc":
          return a.size - b.size || nameCollator.compare(a.name, b.name);
        case "modified_desc": {
          const ta = Date.parse(a.modifiedTime) || 0;
          const tb = Date.parse(b.modifiedTime) || 0;
          return tb - ta || nameCollator.compare(a.name, b.name);
        }
        case "modified_asc": {
          const ta = Date.parse(a.modifiedTime) || 0;
          const tb = Date.parse(b.modifiedTime) || 0;
          return ta - tb || nameCollator.compare(a.name, b.name);
        }
        case "name_asc":
        default:
          return nameCollator.compare(a.name, b.name);
      }
    });
    return list;
  }, [entries, searchQuery, sortBy]);

  const isSelectable = (e: RemoteEntry) => !e.isFolder && !e.unsupportedReason && e.canDownload;
  const totalPages = Math.max(1, Math.ceil(filteredEntries.length / DRIVE_PAGE_SIZE));
  const safePage = Math.min(page, totalPages);
  const pagedEntries = filteredEntries.slice((safePage - 1) * DRIVE_PAGE_SIZE, safePage * DRIVE_PAGE_SIZE);

  useEffect(() => {
    setPage(1);
  }, [entries, searchQuery, sortBy]);
  const selectedEntries = filteredEntries.filter((e) => selectedIds.has(e.id) && isSelectable(e));
  const previewableEntries = useMemo(
    () => filteredEntries.filter((e) => !e.isFolder && e.hasThumbnail),
    [filteredEntries]
  );

  const openPreview = useCallback(
    (entry: RemoteEntry) => {
      const reqId = ++previewReqRef.current;
      setPreviewEntry(entry);
      setThumbError(null);
      const cache = thumbCacheRef.current;
      const cached = cache.get(entry.id);
      if (cached) {
        cache.delete(entry.id);
        cache.set(entry.id, cached);
        setThumbUrl(cached);
        setThumbLoading(false);
        return;
      }
      setThumbUrl(null);
      setThumbLoading(true);
      onGetThumbnail(entry.id)
        .then((res) => {
          if (previewReqRef.current !== reqId) return;
          cache.delete(entry.id);
          cache.set(entry.id, res.dataUrl);
          while (cache.size > MAX_THUMB_CACHE) {
            const oldest = cache.keys().next().value;
            if (oldest === undefined) break;
            cache.delete(oldest);
          }
          setThumbUrl(res.dataUrl);
          setThumbLoading(false);
        })
        .catch((err: unknown) => {
          if (previewReqRef.current !== reqId) return;
          setThumbError(err instanceof Error ? err.message : String(err));
          setThumbLoading(false);
        });
    },
    [onGetThumbnail]
  );

  useEffect(() => {
    if (!previewEntry) return;
    const onKey = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") {
        setPreviewEntry(null);
        return;
      }
      if (ev.key !== "ArrowLeft" && ev.key !== "ArrowRight") return;
      const idx = previewableEntries.findIndex((e) => e.id === previewEntry.id);
      if (idx < 0) return;
      if (ev.key === "ArrowLeft" && idx > 0) {
        ev.preventDefault();
        openPreview(previewableEntries[idx - 1]);
      } else if (ev.key === "ArrowRight" && idx < previewableEntries.length - 1) {
        ev.preventDefault();
        openPreview(previewableEntries[idx + 1]);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [previewEntry, previewableEntries, openPreview]);

  const handleRowClick = (idx: number, entry: RemoteEntry, ev: React.MouseEvent) => {
    if (entry.isFolder) {
      if (loading) return;
      onNavigate([...breadcrumbs, { id: entry.id, name: entry.name }], entry.id);
      return;
    }
    if (!isSelectable(entry)) return;
    if (ev.shiftKey && anchorIdx !== null) {
      const lo = Math.min(anchorIdx, idx);
      const hi = Math.max(anchorIdx, idx);
      const next = new Set(ev.ctrlKey || ev.metaKey ? selectedIds : []);
      for (let i = lo; i <= hi; i++) {
        if (isSelectable(filteredEntries[i])) next.add(filteredEntries[i].id);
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
        if ((ev.target as HTMLElement)?.tagName === "INPUT") return;
        if ((ev.ctrlKey || ev.metaKey) && ev.key.toLowerCase() === "a") {
          ev.preventDefault();
          setSelectedIds(new Set(filteredEntries.filter(isSelectable).map((e) => e.id)));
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
          {loading && <span className="settings-note" style={{ margin: 0 }}>Loading...</span>}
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
          <button
            type="button"
            onClick={() => {
              setNewFolderName("");
              setNewFolderError(null);
              setNewFolderOpen(true);
            }}
          >
            + New Folder
          </button>
          <button type="button" onClick={() => onRefresh(current.id)}>
            Refresh
          </button>
        </div>
      </div>
      <div className="drive-search-bar">
        <input
          type="search"
          placeholder="Search in this folder..."
          value={searchQuery}
          onChange={(e) => setSearchQuery(e.target.value)}
        />
        {searchQuery && (
          <button type="button" onClick={() => setSearchQuery("")}>
            Clear
          </button>
        )}
        {searchQuery && (
          <span className="settings-note" style={{ margin: 0 }}>
            {filteredEntries.length} / {entries.length}
          </span>
        )}
        <select
          aria-label="Sort Drive items"
          value={sortBy}
          onChange={(e) => setSortBy(e.target.value as DriveSort)}
        >
          <option value="name_asc">Name (A–Z)</option>
          <option value="name_desc">Name (Z–A)</option>
          <option value="size_desc">Largest</option>
          <option value="size_asc">Smallest</option>
          <option value="modified_desc">Newest modified</option>
          <option value="modified_asc">Oldest modified</option>
        </select>
      </div>
      {filteredEntries.length > 0 ? (
        <div
          ref={wrapRef}
          className="drive-table-wrap"
          style={loading ? { opacity: 0.65 } : undefined}
          onContextMenu={(ev) => {
            ev.preventDefault();
            setContextMenu({
              x: Math.max(8, Math.min(ev.clientX, window.innerWidth - 220)),
              y: Math.max(8, Math.min(ev.clientY, window.innerHeight - 260)),
              entry: null
            });
          }}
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
              for (const entry of pagedEntries) {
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
                <th className="col-drive-date">Modified</th>
                <th className="col-drive-action">Action</th>
              </tr>
            </thead>
            <tbody>
              {pagedEntries.map((e, idx) => {
                const globalIdx = (safePage - 1) * DRIVE_PAGE_SIZE + idx;
                return (
                <tr
                  key={e.id}
                  ref={(el) => {
                    rowRefs.current[e.id] = el;
                  }}
                  className={`row-clickable${selectedIds.has(e.id) ? " selected" : ""}`}
                  onClick={(ev) => handleRowClick(globalIdx, e, ev)}
                  onContextMenu={(ev) => {
                    ev.preventDefault();
                    ev.stopPropagation();
                    if (!e.isFolder && !selectedIds.has(e.id) && isSelectable(e)) {
                      setSelectedIds(new Set([e.id]));
                      setAnchorIdx(globalIdx);
                    }
                    setContextMenu({
                      x: Math.max(8, Math.min(ev.clientX, window.innerWidth - 220)),
                      y: Math.max(8, Math.min(ev.clientY, window.innerHeight - 260)),
                      entry: e
                    });
                  }}
                  onDoubleClick={() => {
                    if (!e.isFolder) onOpenInDrive(e);
                  }}
                >
                  <td className="cell-truncate" title={e.name}>
                    {e.isFolder ? (
                      <button
                        type="button"
                        className="link-btn cell-truncate"
                        title={e.name}
                        onClick={(ev) => {
                          ev.stopPropagation();
                          onNavigate([...breadcrumbs, { id: e.id, name: e.name }], e.id);
                        }}
                      >
                        📁 {renderHighlightedName(e.name, searchQuery)}
                      </button>
                    ) : (
                      <button
                        type="button"
                        className="link-btn cell-truncate"
                        title={`Open ${e.name} in Google Drive`}
                        onClick={(ev) => {
                          ev.stopPropagation();
                          onOpenInDrive(e);
                        }}
                      >
                        {renderHighlightedName(e.name, searchQuery)}
                      </button>
                    )}
                  </td>
                  <td className="cell-truncate" title={e.isFolder ? "Folder" : e.mimeType}>
                    {e.isFolder ? "Folder" : e.mimeType}
                  </td>
                  <td className="num" title={e.isFolder ? "" : `${e.size} B`}>
                    {e.isFolder ? "—" : formatSize(e.size, prefs)}
                  </td>
                  <td className="num">{formatShortDate(e.modifiedTime)}</td>
                  <td className="actions-cell" onClick={(ev) => ev.stopPropagation()}>
                    {!e.isFolder && (
                      <div className="actions-group">
                        {e.hasThumbnail && (
                          <button
                            type="button"
                            className="icon-btn"
                            aria-label="Preview"
                            title="Preview"
                            onClick={() => openPreview(e)}
                          >
                            <EyeIcon />
                          </button>
                        )}
                        <button
                          type="button"
                          className="icon-btn"
                          aria-label="Download"
                          disabled={Boolean(e.unsupportedReason) || !e.canDownload}
                          title={
                            e.unsupportedReason
                              ? `Unsupported: ${e.unsupportedReason}`
                              : !e.canDownload
                                ? "Unsupported"
                                : "Download"
                          }
                          onClick={() => onDownload(e)}
                        >
                          <DownloadIcon />
                        </button>
                      </div>
                    )}
                  </td>
                </tr>
                );
              })}
            </tbody>
          </table>
          <PaginationBar
            page={safePage}
            totalPages={totalPages}
            totalItems={filteredEntries.length}
            pageSize={DRIVE_PAGE_SIZE}
            onPageChange={setPage}
          />
        </div>
      ) : (
        <p className="empty-state">
          {entries.length === 0 ? "This folder is empty." : "No matching files in this folder."}
        </p>
      )}
      {newFolderOpen && (
        <div className="modal-backdrop" onClick={() => !creatingFolder && setNewFolderOpen(false)}>
          <div className="modal-card" onClick={(e) => e.stopPropagation()}>
            <div className="modal-header">
              <strong>New Folder</strong>
              <button type="button" disabled={creatingFolder} onClick={() => setNewFolderOpen(false)}>
                Close
              </button>
            </div>
            <form
              onSubmit={(ev) => {
                ev.preventDefault();
                const trimmed = newFolderName.trim();
                if (!trimmed || creatingFolder) return;
                setCreatingFolder(true);
                setNewFolderError(null);
                onCreateFolder(current.id, trimmed)
                  .then(() => {
                    setNewFolderOpen(false);
                    setNewFolderName("");
                  })
                  .catch((err: unknown) => {
                    setNewFolderError(err instanceof Error ? err.message : String(err));
                  })
                  .finally(() => setCreatingFolder(false));
              }}
            >
              <input
                type="text"
                autoFocus
                placeholder="Folder name..."
                value={newFolderName}
                onChange={(e) => setNewFolderName(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Escape" && !creatingFolder) setNewFolderOpen(false);
                }}
              />
              {newFolderError && <p className="error-text">{newFolderError}</p>}
              <div className="toolbar" style={{ marginTop: 12, marginBottom: 0 }}>
                <button type="button" disabled={creatingFolder} onClick={() => setNewFolderOpen(false)}>
                  Cancel
                </button>
                <button type="submit" className="btn-primary" disabled={creatingFolder || !newFolderName.trim()}>
                  {creatingFolder ? "Creating..." : "Create"}
                </button>
              </div>
            </form>
          </div>
        </div>
      )}
      {contextMenu && (
        <div
          className="context-menu"
          role="menu"
          style={{ left: contextMenu.x, top: contextMenu.y }}
          onClick={(e) => e.stopPropagation()}
        >
          {contextMenu.entry === null ? (
            <>
              <button
                type="button"
                className="context-menu-item"
                role="menuitem"
                onClick={() => {
                  setContextMenu(null);
                  setNewFolderName("");
                  setNewFolderError(null);
                  setNewFolderOpen(true);
                }}
              >
                New folder
              </button>
              <button
                type="button"
                className="context-menu-item"
                role="menuitem"
                onClick={() => {
                  setContextMenu(null);
                  onSetDestination(current);
                }}
              >
                Set as Upload Destination
              </button>
              <button
                type="button"
                className="context-menu-item"
                role="menuitem"
                onClick={() => {
                  setContextMenu(null);
                  onRefresh(current.id);
                }}
              >
                Refresh
              </button>
            </>
          ) : contextMenu.entry.isFolder ? (
            <>
              <button
                type="button"
                className="context-menu-item"
                role="menuitem"
                onClick={() => {
                  const target = contextMenu.entry!;
                  setContextMenu(null);
                  onNavigate([...breadcrumbs, { id: target.id, name: target.name }], target.id);
                }}
              >
                Open folder
              </button>
              <button
                type="button"
                className="context-menu-item"
                role="menuitem"
                disabled={contextMenu.entry.canAddChildren === false}
                title={contextMenu.entry.canAddChildren === false ? "Read-only folder" : undefined}
                onClick={() => {
                  const target = contextMenu.entry!;
                  setContextMenu(null);
                  onSetDestination(
                    { id: target.id, name: target.name },
                    [...breadcrumbs, { id: target.id, name: target.name }]
                  );
                }}
              >
                Set as Upload Destination
              </button>
              <div className="context-menu-sep" />
              <button
                type="button"
                className="context-menu-item"
                role="menuitem"
                disabled={contextMenu.entry.canRename === false}
                title={contextMenu.entry.canRename === false ? "No permission to rename" : undefined}
                onClick={() => {
                  const target = contextMenu.entry!;
                  setContextMenu(null);
                  setRenameTarget(target);
                  setRenameValue(target.name);
                  setRenameError(null);
                }}
              >
                Rename
              </button>
              <button
                type="button"
                className="context-menu-item danger"
                role="menuitem"
                disabled={contextMenu.entry.canTrash === false}
                title={contextMenu.entry.canTrash === false ? "No permission to trash" : undefined}
                onClick={() => {
                  const target = contextMenu.entry!;
                  setContextMenu(null);
                  setTrashTargets([target]);
                }}
              >
                Move to trash
              </button>
            </>
          ) : (
            <>
              {contextMenu.entry.hasThumbnail && (
                <button
                  type="button"
                  className="context-menu-item"
                  role="menuitem"
                  onClick={() => {
                    const target = contextMenu.entry!;
                    setContextMenu(null);
                    openPreview(target);
                  }}
                >
                  Preview
                </button>
              )}
              <button
                type="button"
                className="context-menu-item"
                role="menuitem"
                disabled={Boolean(contextMenu.entry.unsupportedReason) || !contextMenu.entry.canDownload}
                onClick={() => {
                  const target = contextMenu.entry!;
                  setContextMenu(null);
                  if (selectedEntries.length > 1 && selectedIds.has(target.id)) {
                    onDownloadBatch(selectedEntries);
                  } else {
                    onDownload(target);
                  }
                }}
              >
                {selectedEntries.length > 1 && selectedIds.has(contextMenu.entry.id)
                  ? `Download selected (${selectedEntries.length})`
                  : "Download"}
              </button>
              <button
                type="button"
                className="context-menu-item"
                role="menuitem"
                onClick={() => {
                  const target = contextMenu.entry!;
                  setContextMenu(null);
                  onOpenInDrive(target);
                }}
              >
                Open in Google Drive
              </button>
              <div className="context-menu-sep" />
              {!(selectedEntries.length > 1 && selectedIds.has(contextMenu.entry.id)) && (
                <button
                  type="button"
                  className="context-menu-item"
                  role="menuitem"
                  disabled={contextMenu.entry.canRename === false}
                  title={contextMenu.entry.canRename === false ? "No permission to rename" : undefined}
                  onClick={() => {
                    const target = contextMenu.entry!;
                    setContextMenu(null);
                    setRenameTarget(target);
                    setRenameValue(target.name);
                    setRenameError(null);
                  }}
                >
                  Rename
                </button>
              )}
              {(() => {
                const target = contextMenu.entry!;
                const trashList = selectedEntries.length > 1 && selectedIds.has(target.id) ? selectedEntries : [target];
                const cannotTrash = trashList.some((item) => item.canTrash === false);
                return (
                  <button
                    type="button"
                    className="context-menu-item danger"
                    role="menuitem"
                    disabled={cannotTrash}
                    title={cannotTrash ? "No permission to trash" : undefined}
                    onClick={() => {
                      setContextMenu(null);
                      setTrashTargets(trashList);
                    }}
                  >
                    {selectedEntries.length > 1 && selectedIds.has(target.id)
                      ? `Move to trash (${selectedEntries.length})`
                      : "Move to trash"}
                  </button>
                );
              })()}
            </>
          )}
        </div>
      )}
      {renameTarget && (
        <div className="modal-backdrop" onClick={() => !renaming && setRenameTarget(null)}>
          <div className="modal-card" onClick={(e) => e.stopPropagation()}>
            <div className="modal-header">
              <strong>Rename</strong>
              <button type="button" disabled={renaming} onClick={() => setRenameTarget(null)}>
                Close
              </button>
            </div>
            <form
              onSubmit={(ev) => {
                ev.preventDefault();
                const trimmed = renameValue.trim();
                if (!trimmed || renaming) return;
                setRenaming(true);
                setRenameError(null);
                onRenameEntry(renameTarget, trimmed)
                  .then(() => {
                    setRenameTarget(null);
                  })
                  .catch((err: unknown) => {
                    setRenameError(err instanceof Error ? err.message : String(err));
                  })
                  .finally(() => setRenaming(false));
              }}
            >
              <input
                type="text"
                autoFocus
                value={renameValue}
                onChange={(e) => setRenameValue(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Escape" && !renaming) setRenameTarget(null);
                }}
              />
              {renameError && <p className="error-text">{renameError}</p>}
              <div className="toolbar" style={{ marginTop: 12, marginBottom: 0 }}>
                <button type="button" disabled={renaming} onClick={() => setRenameTarget(null)}>
                  Cancel
                </button>
                <button type="submit" className="btn-primary" disabled={renaming || !renameValue.trim()}>
                  {renaming ? "Renaming..." : "Rename"}
                </button>
              </div>
            </form>
          </div>
        </div>
      )}
      {trashTargets && (
        <div className="modal-backdrop" onClick={() => !trashing && setTrashTargets(null)}>
          <div className="modal-card" onClick={(e) => e.stopPropagation()}>
            <div className="modal-header">
              <strong>Move to trash</strong>
              <button type="button" disabled={trashing} onClick={() => setTrashTargets(null)}>
                Close
              </button>
            </div>
            <p className="settings-note">
              {trashTargets.length === 1
                ? `Move "${trashTargets[0].name}" to Google Drive Trash?`
                : `Move ${trashTargets.length} selected items to Google Drive Trash?`}
              {" "}You can restore items from Google Drive Trash later.
            </p>
            <div className="toolbar" style={{ marginTop: 12, marginBottom: 0 }}>
              <button type="button" disabled={trashing} onClick={() => setTrashTargets(null)}>
                Cancel
              </button>
              <button
                type="button"
                className="btn-danger"
                disabled={trashing}
                onClick={() => {
                  setTrashing(true);
                  onTrashEntries(trashTargets)
                    .then(() => {
                      setTrashTargets(null);
                    })
                    .finally(() => setTrashing(false));
                }}
              >
                {trashing ? "Moving..." : "Move to trash"}
              </button>
            </div>
          </div>
        </div>
      )}
      {previewEntry && (
        <div className="modal-backdrop" onClick={() => setPreviewEntry(null)}>
          <div className="modal-card preview-modal" onClick={(e) => e.stopPropagation()}>
            <div className="modal-header preview-modal-header">
              <strong className="preview-modal-title" title={previewEntry.name}>
                {previewEntry.name}
              </strong>
              <button type="button" className="modal-close-btn" onClick={() => setPreviewEntry(null)}>
                Close
              </button>
            </div>
            <div className="preview-stage">
              {thumbLoading && <span className="settings-note">Loading preview...</span>}
              {!thumbLoading && thumbError && <span className="error-text">{thumbError}</span>}
              {!thumbLoading && !thumbError && thumbUrl && (
                <img className="preview-img" src={thumbUrl} alt={previewEntry.name} />
              )}
            </div>
            <div className="preview-meta">
              <span>{previewEntry.mimeType}</span>
              <span className="num">{formatSize(previewEntry.size, prefs)}</span>
              {previewEntry.modifiedTime && (
                <span className="num">{new Date(previewEntry.modifiedTime).toLocaleString()}</span>
              )}
            </div>
            <div className="toolbar" style={{ marginBottom: 0 }}>
              <div className="card-actions-group">
                <button
                  type="button"
                  disabled={previewableEntries.findIndex((e) => e.id === previewEntry.id) <= 0}
                  onClick={() => {
                    const idx = previewableEntries.findIndex((e) => e.id === previewEntry.id);
                    if (idx > 0) openPreview(previewableEntries[idx - 1]);
                  }}
                >
                  ← Prev
                </button>
                <button
                  type="button"
                  disabled={(() => {
                    const idx = previewableEntries.findIndex((e) => e.id === previewEntry.id);
                    return idx < 0 || idx >= previewableEntries.length - 1;
                  })()}
                  onClick={() => {
                    const idx = previewableEntries.findIndex((e) => e.id === previewEntry.id);
                    if (idx >= 0 && idx < previewableEntries.length - 1) {
                      openPreview(previewableEntries[idx + 1]);
                    }
                  }}
                >
                  Next →
                </button>
              </div>
              <div className="card-actions-group">
                <button type="button" onClick={() => onOpenInDrive(previewEntry)}>
                  Open in Drive
                </button>
                <button
                  type="button"
                  className="btn-primary"
                  disabled={Boolean(previewEntry.unsupportedReason) || !previewEntry.canDownload}
                  onClick={() => onDownload(previewEntry)}
                >
                  Download
                </button>
              </div>
            </div>
          </div>
        </div>
      )}
    </section>
  );
}
