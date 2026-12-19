import type { JobView } from "./types";

export type HistoryDirectionFilter = "all" | "upload" | "download";
export type HistoryStatusFilter = "all" | "Completed" | "Cancelled";
export type HistorySort = "newest" | "oldest" | "largest" | "smallest" | "name_asc" | "name_desc";

export interface HistoryFilterOptions {
  query: string;
  direction: HistoryDirectionFilter;
  status: HistoryStatusFilter;
  sort: HistorySort;
}

const unicodeCollator = new Intl.Collator(undefined, { numeric: true, sensitivity: "base" });

export function filterAndSortHistory(jobs: JobView[], opts: HistoryFilterOptions): JobView[] {
  const q = opts.query.trim().toLowerCase();
  const filtered = jobs.filter((j) => {
    if (opts.direction !== "all" && j.direction !== opts.direction) return false;
    if (opts.status !== "all" && j.state !== opts.status) return false;
    if (q) {
      const hay = [
        j.originalName,
        j.localPath,
        j.sourceChecksum ?? "",
        j.remoteChecksum ?? "",
        j.sanitizedError ?? ""
      ]
        .join("\n")
        .toLowerCase();
      if (!hay.includes(q)) return false;
    }
    return true;
  });

  const sorted = [...filtered];
  sorted.sort((a, b) => {
    switch (opts.sort) {
      case "newest":
        return (b.updatedAtUnix ?? 0) - (a.updatedAtUnix ?? 0) || (b.updatedAtText ?? "").localeCompare(a.updatedAtText ?? "");
      case "oldest":
        return (a.updatedAtUnix ?? 0) - (b.updatedAtUnix ?? 0) || (a.updatedAtText ?? "").localeCompare(b.updatedAtText ?? "");
      case "largest":
        return (Number(b.totalBytes) || 0) - (Number(a.totalBytes) || 0);
      case "smallest":
        return (Number(a.totalBytes) || 0) - (Number(b.totalBytes) || 0);
      case "name_asc":
        return unicodeCollator.compare(a.originalName, b.originalName);
      case "name_desc":
        return unicodeCollator.compare(b.originalName, a.originalName);
    }
  });
  return sorted;
}
