import { useCallback, useEffect, useRef, useState } from "react";
import type { BackendAPI } from "./api";
import type { JobView } from "./types";

// Revisions span all runs of one backend. A newer probe may reduce the offset.
function mergeJob(rows: JobView[], incoming: JobView): JobView[] {
  const previous = rows.find(row => row.id === incoming.id);
  if (!previous) return [...rows, incoming];
  if (previous.revision >= incoming.revision) return rows;
  return rows.map(row => row.id === incoming.id ? incoming : row);
}

function reconcile(rows: JobView[], list: JobView[], changed: Set<string>): JobView[] {
  const current = new Map(rows.map(row => [row.id, row]));
  const result = list.map(row => {
    const existing = current.get(row.id);
    current.delete(row.id);
    return existing && existing.revision > row.revision ? existing : row;
  });
  // An enqueue can arrive while the initial list is in flight.
  for (const row of current.values()) {
    if (changed.has(row.id)) result.push(row);
  }
  return result;
}

export function useTransferJobs(api: BackendAPI) {
  const [jobs, setJobs] = useState<JobView[]>([]);
  const [error, setError] = useState<string | null>(null);
  // The set also identifies the latest request. Discard superseded list responses.
  const listing = useRef<Set<string> | null>(null);
  const removed = useRef(new Set<string>());

  const refresh = useCallback(async () => {
    const changed = new Set<string>();
    listing.current = changed;
    try {
      const list = await api.listJobs();
      if (listing.current !== changed) return;
      // A refresh started after removal can still return cached rows.
      const visible = list.filter(job => !removed.current.has(job.id));
      setJobs(rows => reconcile(rows, visible, changed));
      setError(null);
    } catch {
      if (listing.current === changed) setError("Could not refresh transfers.");
    } finally {
      if (listing.current === changed) listing.current = null;
    }
  }, [api]);

  useEffect(() => {
    let active = true;
    const subscribe = () => api.subscribeTransfers(event => {
      if (!active) return;
      if (!event.job) {
        setError("Could not read the transfer checkpoint.");
        return;
      }
      const job = event.job;
      if (removed.current.has(job.id)) return;
      listing.current?.add(job.id);
      setJobs(rows => mergeJob(rows, job));
    });

    let unsubscribe = subscribe();
    void refresh();
    const reconnect = () => {
      unsubscribe();
      unsubscribe = subscribe();
      void refresh();
    };
    window.addEventListener("online", reconnect);
    window.addEventListener("focus", reconnect);
    return () => {
      active = false;
      listing.current = null;
      window.removeEventListener("online", reconnect);
      window.removeEventListener("focus", reconnect);
      unsubscribe();
    };
  }, [api, refresh]);

  function forget(id: string) {
    removed.current.add(id);
    listing.current = null;
    setJobs(rows => rows.filter(row => row.id !== id));
  }

  return { jobs, refresh, forget, error };
}
