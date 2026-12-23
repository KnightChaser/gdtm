import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { AnimatedMetricText } from "./AnimatedMetricText";
import { HashProgressPanel, LocalActivity } from "./AppModals";
import { DriveBrowser } from "./DriveBrowser";
import { PaginationBar } from "./PaginationBar";
import { QueueOverview } from "./QueueOverview";
import { formatSpeed } from "./format";
import { JobActions, displayState, primaryTransfer, type JobCommand } from "./JobActions";
import { SettingsPanel } from "./SettingsPanel";
import { SpeedGraph, type SpeedSample } from "./SpeedGraph";
import {
  filterAndSortHistory,
  type HistoryDirectionFilter,
  type HistorySort,
  type HistoryStatusFilter
} from "./historyFilter";
import { useTransferJobs } from "./useTransferJobs";
import { BackendAPI, defaultBackend } from "./api";
import { AuthStatus, BatchDownloadItem, JobView, LifetimeStats, Preferences, RemoteEntry, UpdateCheckResult } from "./types";

type Tab = "transfers" | "queue" | "drive" | "history" | "speed" | "settings";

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
  maxConcurrentFiles: 4,
  parallelFileMaxMiB: 4,
  maxRequestRetries: 3,
  retryBaseSeconds: 1,
  retryCapSeconds: 60,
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
  const [destFolder, setDestFolder] = useState<{ id: string; name: string; fullPath: string }>({
    id: "root",
    name: "My Drive",
    fullPath: "My Drive"
  });
  const [breadcrumbs, setBreadcrumbs] = useState<Array<{ id: string; name: string }>>([{ id: "root", name: "My Drive" }]);
  const [driveEntries, setDriveEntries] = useState<RemoteEntry[]>([]);
  const [selectedJobId, setSelectedJobId] = useState<string | null>(null);
  const [selectedTransferIds, setSelectedTransferIds] = useState<Set<string>>(new Set());
  const [bulkConfirm, setBulkConfirm] = useState<{ action: "cancel" | "remove"; ids: string[]; label: string } | null>(null);
  const [bulkBusy, setBulkBusy] = useState(false);
  const [selectedHistoryIds, setSelectedHistoryIds] = useState<Set<string>>(new Set());
  const [historyPage, setHistoryPage] = useState(1);
  const [historyQuery, setHistoryQuery] = useState("");
  const [historyDir, setHistoryDir] = useState<HistoryDirectionFilter>("all");
  const [historyStatus, setHistoryStatus] = useState<HistoryStatusFilter>("all");
  const [historySort, setHistorySort] = useState<HistorySort>("newest");
  const driveReqRef = useRef(0);
  const [driveLoading, setDriveLoading] = useState(false);
  const [oauthJson, setOauthJson] = useState("");
  const [confirmClearData, setConfirmClearData] = useState(false);
  const [clearingData, setClearingData] = useState(false);
  const [downloadConflict, setDownloadConflict] = useState<{
    entry: RemoteEntry;
    destDir: string;
    targetPath: string;
    renameValue: string;
    approvalToken?: string;
  } | null>(null);
  const [appVersion, setAppVersion] = useState("1.4.0");
  const [checkingUpdate, setCheckingUpdate] = useState(false);
  const [updateStatus, setUpdateStatus] = useState<UpdateCheckResult | null>(null);
  const [lifetimeStats, setLifetimeStats] = useState<LifetimeStats | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  const [toast, setToast] = useState<{ message: string; kind: "info" | "warn" } | null>(null);
  const toastTimerRef = useRef<number | null>(null);
  const prevJobStatesRef = useRef<Record<string, string>>({});
  const [queueBatch, setQueueBatch] = useState({ completedFiles: 0, completedBytes: 0 });
  const batchRunningRef = useRef(false);
  const batchCompletedFilesRef = useRef(0);
  const [globalSpeedSamples, setGlobalSpeedSamples] = useState<SpeedSample[]>([]);
  const activeJobsRef = useRef<JobView[]>([]);
  const etaAnchorRef = useRef<{ id: string; baseSec: number; atMs: number } | null>(null);
  const [etaTick, setEtaTick] = useState(0);

  const showToast = useCallback((message: string, kind: "info" | "warn" = "info") => {
    setToast({ message, kind });
    if (toastTimerRef.current !== null) {
      window.clearTimeout(toastTimerRef.current);
    }
    toastTimerRef.current = window.setTimeout(() => {
      setToast(null);
      toastTimerRef.current = null;
    }, 3500);
  }, []);

  useEffect(() => {
    let active = true;
    Promise.all([api.getAuthStatus(), api.getPreferences(), api.appInfo(), api.getLifetimeStats()])
      .then(([status, preferences, info, stats]) => {
        if (!active) return;
        setAuth(status);
        setSavedPrefs(preferences);
        if (info?.version) setAppVersion(info.version);
        setLifetimeStats(stats);
        if (preferences.uploadDestId && preferences.uploadDestId !== "root") {
          const restoredCrumbs = preferences.uploadDestBreadcrumbs?.length
            ? preferences.uploadDestBreadcrumbs
            : [
                { id: "root", name: "My Drive" },
                { id: preferences.uploadDestId, name: preferences.uploadDestPath || "Saved folder" }
              ];
          const fullPath = preferences.uploadDestPath || restoredCrumbs.map((b) => b.name).join(" / ");
          setBreadcrumbs(restoredCrumbs);
          setDestFolder({
            id: preferences.uploadDestId,
            name: restoredCrumbs[restoredCrumbs.length - 1].name,
            fullPath
          });
          if (status.connected) {
            void loadDrive(preferences.uploadDestId, true);
          }
        }
      })
      .catch(() => {
        if (active) setLoadError("Could not load account or preferences.");
      });
    return () => { active = false; };
  }, [api]);

  const revertDestinationToRoot = useCallback(
    (reason: string) => {
      setDestFolder({ id: "root", name: "My Drive", fullPath: "My Drive" });
      setBreadcrumbs([{ id: "root", name: "My Drive" }]);
      setSavedPrefs((prev) => {
        const next = {
          ...prev,
          uploadDestId: undefined,
          uploadDestPath: undefined,
          uploadDestBreadcrumbs: undefined
        };
        void api.savePreferences(next).catch(() => {});
        return next;
      });
      setDraft((prev) =>
        prev ? { ...prev, uploadDestId: undefined, uploadDestPath: undefined, uploadDestBreadcrumbs: undefined } : null
      );
      showToast(reason, "warn");
    },
    [api, showToast]
  );

  useEffect(() => {
    return api.subscribeFileDrop((paths) => {
      if (tab !== "transfers" || paths.length === 0) return;
      if (!auth.connected) {
        showToast("Sign in to Google Drive before dropping files.", "warn");
        return;
      }
      void (async () => {
        try {
          if (destFolder.id !== "root" && api.validateDriveFolder) {
            try {
              await api.validateDriveFolder(destFolder.id);
            } catch {
              revertDestinationToRoot("Upload destination folder was deleted or moved to Trash; reverted to My Drive.");
              return;
            }
          }
          if (api.enqueueUploadBatch) {
            const res = await api.enqueueUploadBatch(paths, destFolder.id);
            await refresh();
            const count = res.jobs?.length ?? 0;
            if (count > 0) {
              showToast(`Added ${count} file(s) to upload queue`);
            }
            if (res.errors && res.errors.length > 0) {
              setActionError(`Skipped ${res.errors.length} item(s): ${res.errors[0].error}`);
            }
          } else {
            for (const p of paths) {
              await api.enqueueUpload(p, destFolder.id);
            }
            await refresh();
            showToast(`Added ${paths.length} file(s) to upload queue`);
          }
        } catch (err) {
          setActionError(err instanceof Error ? err.message : "Could not enqueue dropped files.");
        }
      })();
    });
  }, [api, auth.connected, destFolder.id, refresh, revertDestinationToRoot, showToast, tab]);

  useEffect(() => {
    const prev = prevJobStatesRef.current;
    const next: Record<string, string> = {};
    const runnableStates = new Set(["Transferring", "Preparing", "Verifying", "RetryWaiting", "Queued"]);
    let runnableNow = 0;
    let addedFiles = 0;
    let addedBytes = 0;

    for (const j of jobs) {
      next[j.id] = j.state;
      if (runnableStates.has(j.state)) runnableNow++;
      if (j.state === "Completed" && prev[j.id] && runnableStates.has(prev[j.id])) {
        addedFiles++;
        addedBytes += Number(j.totalBytes) || 0;
      }
      if (j.state === "FailedRecoverable" && prev[j.id] !== "FailedRecoverable") {
        showToast(`${j.originalName} paused due to a connection issue. Reconnect and click Resume.`, "warn");
      }
    }
    if (runnableNow > 0 && !batchRunningRef.current) {
      batchRunningRef.current = true;
      batchCompletedFilesRef.current = 0;
      setQueueBatch({ completedFiles: 0, completedBytes: 0 });
    } else if (addedFiles > 0) {
      batchCompletedFilesRef.current += addedFiles;
      setQueueBatch((b) => ({
        completedFiles: b.completedFiles + addedFiles,
        completedBytes: b.completedBytes + addedBytes
      }));
    }
    if (runnableNow === 0 && batchRunningRef.current) {
      batchRunningRef.current = false;
      if (batchCompletedFilesRef.current > 0 && savedPrefs.notifyOnQueueComplete !== false) {
        showToast(`All ${batchCompletedFilesRef.current} transfer(s) in queue completed.`);
      }
      batchCompletedFilesRef.current = 0;
    }
    prevJobStatesRef.current = next;
  }, [jobs, savedPrefs.notifyOnQueueComplete, showToast]);

  const executeBulkAction = async () => {
    if (!bulkConfirm || bulkBusy) return;
    setBulkBusy(true);
    setActionError(null);
    try {
      if (bulkConfirm.action === "cancel") {
        await api.cancelJobs(bulkConfirm.ids);
        showToast(`Cancelled ${bulkConfirm.ids.length} transfer(s).`);
      } else {
        await api.removeJobs(bulkConfirm.ids);
        for (const id of bulkConfirm.ids) forget(id);
        showToast(`Removed ${bulkConfirm.ids.length} transfer(s).`);
      }
      setSelectedTransferIds(new Set());
      setBulkConfirm(null);
      await refresh();
    } catch (err) {
      setActionError(err instanceof Error ? err.message : "Bulk operation failed.");
    } finally {
      setBulkBusy(false);
    }
  };

  const handlePauseAll = async () => {
    setActionError(null);
    try {
      await api.pauseAllJobs();
      await refresh();
      showToast("Paused all active and queued transfers.");
    } catch (err) {
      setActionError(err instanceof Error ? err.message : "Could not pause all transfers.");
    }
  };

  const handleResumeAll = async () => {
    setActionError(null);
    try {
      await api.resumeAllJobs();
      await refresh();
      showToast("Resumed all paused transfers.");
    } catch (err) {
      setActionError(err instanceof Error ? err.message : "Could not resume all transfers.");
    }
  };

  const handleCheckUpdates = async () => {
    setActionError(null);
    setCheckingUpdate(true);
    try {
      const res = await api.checkForUpdates();
      setUpdateStatus(res);
      showToast(res.hasUpdate ? `Update available: v${res.latestVersion}` : "gdtm is up to date.");
    } catch (err) {
      setActionError(err instanceof Error ? err.message : "Could not check for updates.");
    } finally {
      setCheckingUpdate(false);
    }
  };

  const changeAccount = async () => {
    setActionError(null);
    try {
      if (auth.connected) {
        await api.disconnect();
        setAuth({ connected: false });
        showToast("Disconnected from Google Drive.");
      } else {
        setAuth(await api.signIn());
        showToast("Connected to Google Drive.");
      }
      await refresh();
    } catch {
      setActionError(auth.connected ? "Could not disconnect." : "Could not sign in.");
    }
  };

  const loadDrive = useCallback(
    async (folderID: string, fallbackToRoot = false) => {
      const reqId = ++driveReqRef.current;
      setDriveLoading(true);
      const fetchAllDriveEntries = async (targetFolderID: string): Promise<RemoteEntry[] | null> => {
        const MAX_DRIVE_PAGES = 50;
        const all: RemoteEntry[] = [];
        const seenTokens = new Set<string>();
        let pageToken = "";
        for (let page = 0; page < MAX_DRIVE_PAGES; page++) {
          const res = await api.listDriveFolder(targetFolderID, pageToken);
          if (driveReqRef.current !== reqId) return null;
          all.push(...res.entries);
          const next = res.nextPageToken || "";
          if (!next || seenTokens.has(next)) {
            break;
          }
          seenTokens.add(next);
          pageToken = next;
        }
        return all;
      };
      try {
        const entries = await fetchAllDriveEntries(folderID);
        if (entries === null || driveReqRef.current !== reqId) return;
        setDriveEntries(entries);
        setLoadError(null);
      } catch {
        if (driveReqRef.current !== reqId) return;
        if (fallbackToRoot && folderID !== "root") {
          revertDestinationToRoot("Saved destination folder unavailable; reverted to My Drive.");
          try {
            const rootEntries = await fetchAllDriveEntries("root");
            if (rootEntries === null || driveReqRef.current !== reqId) return;
            setDriveEntries(rootEntries);
            setLoadError(null);
            return;
          } catch {
            if (driveReqRef.current !== reqId) return;
            // Fall through to actionError below.
          }
        }
        setActionError("Could not load this folder.");
      } finally {
        if (driveReqRef.current === reqId) {
          setDriveLoading(false);
        }
      }
    },
    [api, revertDestinationToRoot]
  );

  const handleUploadFiles = async () => {
    setActionError(null);
    try {
      if (destFolder.id !== "root" && api.validateDriveFolder) {
        try {
          await api.validateDriveFolder(destFolder.id);
        } catch {
          revertDestinationToRoot("Upload destination folder was deleted or moved to Trash; reverted to My Drive.");
          return;
        }
      }
      const files = await api.pickLocalFiles();
      if (!files || files.length === 0) return;
      if (api.enqueueUploadBatch) {
        const res = await api.enqueueUploadBatch(files, destFolder.id);
        await refresh();
        const count = res.jobs?.length ?? 0;
        if (count > 0) {
          showToast(`Added ${count} file(s) to upload queue`);
        }
        if (res.errors && res.errors.length > 0) {
          setActionError(`Skipped ${res.errors.length} item(s): ${res.errors[0].error}`);
        }
      } else {
        for (const f of files) {
          await api.enqueueUpload(f, destFolder.id);
        }
        await refresh();
        showToast(`Added ${files.length} file(s) to upload queue`);
      }
    } catch {
      setActionError("Could not enqueue the upload.");
    }
  };

  const handleDownloadEntry = async (entry: RemoteEntry) => {
    setActionError(null);
    try {
      const dir = await api.pickLocalDirectory();
      if (!dir) return;
      const conflict = await api.checkDownloadConflict(dir, entry.name);
      if (conflict.exists) {
        setDownloadConflict({
          entry,
          destDir: dir,
          targetPath: conflict.targetPath,
          renameValue: conflict.suggestedName || entry.name,
          approvalToken: conflict.approvalToken
        });
        return;
      }
      await api.enqueueDownload(entry.id, dir);
      setTab("transfers");
      await refresh();
      showToast(`Queued download: ${entry.name}`);
    } catch (err) {
      setActionError(err instanceof Error ? err.message : "Could not enqueue the download.");
    }
  };

  const handleDownloadBatch = async (entries: RemoteEntry[]) => {
    if (entries.length === 0) return;
    setActionError(null);
    try {
      const dir = await api.pickLocalDirectory();
      if (!dir) return;
      const policy = savedPrefs.batchDownloadConflictPolicy || "rename";
      if (api.enqueueDownloadBatch) {
        let items: BatchDownloadItem[] = entries.map((entry) => ({
          remoteFileId: entry.id,
          name: entry.name,
          approvalToken: ""
        }));
        let preparedBatchId = "";
        if (policy === "replace") {
          if (api.prepareDownloadBatchReplace) {
            const prep = await api.prepareDownloadBatchReplace(items, dir);
            preparedBatchId = prep.batchId || "";
            items = prep.items ?? items;
          } else {
            items = [];
            for (const entry of entries) {
              let approvalToken = "";
              try {
                const conflict = await api.checkDownloadConflict(dir, entry.name);
                if (conflict.exists && conflict.approvalToken) {
                  approvalToken = conflict.approvalToken;
                }
              } catch {
                approvalToken = "";
              }
              items.push({ remoteFileId: entry.id, name: entry.name, approvalToken });
            }
          }
        }
        let res;
        try {
          res = await api.enqueueDownloadBatch(items, dir, policy);
        } catch (enqueueErr) {
          if (preparedBatchId) {
            void api.cancelDownloadBatchApprovals?.(preparedBatchId);
          }
          throw enqueueErr;
        }
        const admitted = res.admitted ?? (res.jobs?.length ?? 0);
        const skipped = res.skipped ?? 0;
        const rejected = res.rejected ?? 0;
        const unattempted = res.unattempted ?? 0;
        if (admitted > 0) {
          setTab("transfers");
          await refresh();
        }
        if (rejected > 0 || unattempted > 0) {
          const parts: string[] = [];
          if (admitted > 0) parts.push(`${admitted} queued`);
          if (skipped > 0) parts.push(`${skipped} skipped`);
          if (rejected > 0) parts.push(`${rejected} rejected`);
          if (unattempted > 0) parts.push(`${unattempted} unattempted`);
          setActionError(`Batch download incomplete (${parts.join(", ")}).`);
        } else if (admitted > 0) {
          const suffix = skipped > 0 ? `, skipped ${skipped} existing` : "";
          showToast(`Queued ${admitted} download(s)${suffix}`);
        } else if (skipped > 0) {
          showToast(`Skipped ${skipped} existing file(s)`);
        }
        return;
      }

      let queuedCount = 0;
      let skippedCount = 0;
      let rejectedCount = 0;
      for (const entry of entries) {
        try {
          const conflict = await api.checkDownloadConflict(dir, entry.name);
          if (conflict.exists) {
            if (policy === "skip") {
              skippedCount++;
              continue;
            }
            await api.enqueueDownloadWithPolicy(
              entry.id,
              dir,
              policy,
              policy === "replace" ? conflict.approvalToken || "" : ""
            );
            queuedCount++;
          } else {
            await api.enqueueDownload(entry.id, dir);
            queuedCount++;
          }
        } catch {
          rejectedCount++;
        }
      }
      if (queuedCount > 0) {
        setTab("transfers");
        await refresh();
      }
      if (rejectedCount > 0) {
        const parts: string[] = [];
        if (queuedCount > 0) parts.push(`${queuedCount} queued`);
        if (skippedCount > 0) parts.push(`${skippedCount} skipped`);
        parts.push(`${rejectedCount} rejected`);
        setActionError(`Batch download incomplete (${parts.join(", ")}).`);
      } else if (queuedCount > 0) {
        const suffix = skippedCount > 0 ? `, skipped ${skippedCount} existing` : "";
        showToast(`Queued ${queuedCount} download(s)${suffix}`);
      } else if (skippedCount > 0) {
        showToast(`Skipped ${skippedCount} existing file(s)`);
      }
    } catch (err) {
      setActionError(err instanceof Error ? err.message : "Could not enqueue batch download.");
    }
  };

  const handleSavePrefs = async () => {
    setActionError(null);
    try {
      await api.savePreferences(prefs);
      setSavedPrefs(prefs);
      setDraft(current => current === prefs ? null : current);
      await refresh();
      setLifetimeStats(await api.getLifetimeStats());
      showToast("Preferences saved.");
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
  activeJobsRef.current = activeJobs;

  useEffect(() => {
    const id = window.setInterval(() => {
      let up = 0;
      let down = 0;
      for (const j of activeJobsRef.current) {
        if (j.state !== "Transferring") continue;
        const bps = typeof j.speedBps === "number" ? j.speedBps : 0;
        if (j.direction === "upload") up += bps;
        else if (j.direction === "download") down += bps;
      }
      setGlobalSpeedSamples((prev) => {
        const next = [...prev, { t: Date.now(), up, down }];
        return next.length > 10800 ? next.slice(next.length - 10800) : next;
      });
    }, 1000);
    return () => window.clearInterval(id);
  }, []);
  const historyJobs = jobs.filter((j) => j.state === "Completed" || j.state === "Cancelled").slice().reverse();
  const completedHistoryCount = historyJobs.filter((j) => j.state === "Completed").length;
  useEffect(() => {
    void api.getLifetimeStats().then(setLifetimeStats).catch(() => undefined);
  }, [api, completedHistoryCount]);
  const filteredHistoryJobs = useMemo(
    () =>
      filterAndSortHistory(historyJobs, {
        query: historyQuery,
        direction: historyDir,
        status: historyStatus,
        sort: historySort
      }),
    [historyJobs, historyQuery, historyDir, historyStatus, historySort]
  );
  const HISTORY_PAGE_SIZE = 20;
  const totalHistoryPages = Math.max(1, Math.ceil(filteredHistoryJobs.length / HISTORY_PAGE_SIZE));
  const safeHistoryPage = Math.min(historyPage, totalHistoryPages);
  const pagedHistoryJobs = filteredHistoryJobs.slice(
    (safeHistoryPage - 1) * HISTORY_PAGE_SIZE,
    safeHistoryPage * HISTORY_PAGE_SIZE
  );

  const [transfersPage, setTransfersPage] = useState(1);
  const TRANSFERS_PAGE_SIZE = 20;
  const totalTransfersPages = Math.max(1, Math.ceil(activeJobs.length / TRANSFERS_PAGE_SIZE));
  const safeTransfersPage = Math.min(transfersPage, totalTransfersPages);
  const pagedActiveJobs = activeJobs.slice(
    (safeTransfersPage - 1) * TRANSFERS_PAGE_SIZE,
    safeTransfersPage * TRANSFERS_PAGE_SIZE
  );

  useEffect(() => {
    setHistoryPage(1);
  }, [historyQuery, historyDir, historyStatus, historySort]);
  const primaryJob = primaryTransfer(activeJobs);
  const primaryJobId = primaryJob?.id;
  const primaryJobState = primaryJob?.state;
  const primaryJobEtaSec = primaryJob?.etaSeconds;

  useEffect(() => {
    if (!primaryJobId || primaryJobState !== "Transferring" || !primaryJobEtaSec || primaryJobEtaSec <= 0) {
      etaAnchorRef.current = null;
      return;
    }
    const prev = etaAnchorRef.current;
    if (!prev || prev.id !== primaryJobId || prev.baseSec !== primaryJobEtaSec) {
      etaAnchorRef.current = { id: primaryJobId, baseSec: primaryJobEtaSec, atMs: Date.now() };
    }
    const id = window.setInterval(() => setEtaTick((t) => t + 1), 1000);
    return () => window.clearInterval(id);
  }, [primaryJobId, primaryJobState, primaryJobEtaSec]);

  void etaTick;
  const livePrimaryEtaText = useMemo(() => {
    if (!primaryJob) return "—";
    const anchor = etaAnchorRef.current;
    if (
      primaryJob.state === "Transferring" &&
      anchor &&
      anchor.id === primaryJob.id &&
      (primaryJob.etaSeconds ?? 0) > 0
    ) {
      const elapsed = Math.floor((Date.now() - anchor.atMs) / 1000);
      return formatETASeconds(Math.max(0, anchor.baseSec - elapsed), prefs.etaFormat);
    }
    return primaryJob.etaText;
  }, [primaryJob, prefs.etaFormat, etaTick]);
  const inspectedJob = jobs.find((j) => j.id === selectedJobId) ?? null;

  useEffect(() => {
    if (!inspectedJob) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") setSelectedJobId(null);
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [inspectedJob]);

  const allPageHistorySelected =
    pagedHistoryJobs.length > 0 && pagedHistoryJobs.every((j) => selectedHistoryIds.has(j.id));

  const toggleHistorySelection = (id: string) => {
    setSelectedHistoryIds((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  const togglePageHistory = () => {
    setSelectedHistoryIds((prev) => {
      const next = new Set(prev);
      if (allPageHistorySelected) {
        for (const j of pagedHistoryJobs) next.delete(j.id);
      } else {
        for (const j of pagedHistoryJobs) next.add(j.id);
      }
      return next;
    });
  };

  const toggleAllHistory = () => {
    if (filteredHistoryJobs.length > 0 && filteredHistoryJobs.every((j) => selectedHistoryIds.has(j.id))) {
      setSelectedHistoryIds(new Set());
      return;
    }
    setSelectedHistoryIds(new Set(filteredHistoryJobs.map((j) => j.id)));
  };

  const handleBulkRemoveHistory = async () => {
    const targets = historyJobs.filter((j) => selectedHistoryIds.has(j.id));
    if (targets.length === 0) return;
    if (!window.confirm(`Remove ${targets.length} selected history item(s)?\n\nOriginal local files and completed Drive files are not deleted.`)) {
      return;
    }
    setActionError(null);
    for (const j of targets) {
      try {
        await api.removeJob(j.id);
        forget(j.id);
        if (selectedJobId === j.id) setSelectedJobId(null);
      } catch (err) {
        setActionError(err instanceof Error ? err.message : String(err));
      }
    }
    setSelectedHistoryIds(new Set());
    await refresh();
  };

  const animateNumbers = Boolean(savedPrefs.animateNumbers);
  const numGrouping = savedPrefs.localeGrouping;
  const hasRunnable = activeJobs.some((j) =>
    ["Transferring", "Preparing", "Verifying", "RetryWaiting", "Queued"].includes(j.state)
  );
  const hasPaused = activeJobs.some((j) => j.state === "Paused");

  return (
    <main className="app-shell" data-theme={prefs.theme}>
      <header className="top-bar">
        <div className="brand">gdtm — Google Drive Transfer Manager</div>
        <div className="top-actions">
          <span className={`auth-pill ${auth.connected ? "connected" : ""}`} aria-label="Connection status">
            {auth.connected ? `Connected • ${auth.displayEmail || auth.accountId}` : "Not connected"}
          </span>
          <button type="button" className={tab === "settings" ? "btn-primary" : ""} onClick={() => setTab("settings")}>
            Settings
          </button>
        </div>
      </header>

      <nav className="tab-bar" aria-label="Primary navigation">
        <button type="button" className={tab === "transfers" ? "active" : ""} onClick={() => setTab("transfers")}>
          Transfers {activeJobs.length > 0 && <span className="tab-count">{activeJobs.length}</span>}
        </button>
        <button type="button" className={tab === "queue" ? "active" : ""} onClick={() => setTab("queue")}>
          Queue {activeJobs.length > 0 && <span className="tab-count">{activeJobs.length}</span>}
        </button>
        <button
          type="button"
          className={tab === "drive" ? "active" : ""}
          onClick={() => {
            setTab("drive");
            if (auth.connected) void loadDrive(breadcrumbs[breadcrumbs.length - 1].id, true);
          }}
        >
          Google Drive
        </button>
        <button type="button" className={tab === "history" ? "active" : ""} onClick={() => setTab("history")}>
          History {historyJobs.length > 0 && <span className="tab-count">{historyJobs.length}</span>}
        </button>
        <button type="button" className={tab === "speed" ? "active" : ""} onClick={() => setTab("speed")}>
          Speed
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
        <section className="panel drop-zone">
          <div className="toolbar">
            <button type="button" className="btn-primary" onClick={handleUploadFiles} disabled={!auth.connected}>
              ↑ Upload files
            </button>
            {((savedPrefs.uploadLimitBps ?? 0) > 0 || (savedPrefs.downloadLimitBps ?? 0) > 0) && (
              <button
                type="button"
                className="throttle-badge"
                title="Bandwidth throttle is active. Click to adjust in Settings."
                onClick={() => setTab("settings")}
              >
                Throttle:
                {(savedPrefs.uploadLimitBps ?? 0) > 0
                  ? ` ↑ ${formatSpeed(savedPrefs.uploadLimitBps!, savedPrefs)}`
                  : ""}
                {(savedPrefs.downloadLimitBps ?? 0) > 0
                  ? ` ↓ ${formatSpeed(savedPrefs.downloadLimitBps!, savedPrefs)}`
                  : ""}
              </button>
            )}
            <button
              type="button"
              className="link-btn dest-btn"
              title={`Destination: ${destFolder.fullPath}`}
              onClick={() => {
                setTab("drive");
                if (auth.connected) void loadDrive(breadcrumbs[breadcrumbs.length - 1].id, true);
              }}
            >
              Destination: {destFolder.fullPath}
            </button>
          </div>

          {primaryJob ? (
            <article className="transfer-card" aria-label="Active transfer">
              <div className="card-head">
                <strong className="card-title" title={primaryJob.originalName}>
                  {primaryJob.direction === "upload" ? "↑" : "↓"} {primaryJob.originalName}
                </strong>
                <span
                  className="status-badge"
                  data-state={primaryJob.state}
                  title={primaryJob.state === "FailedRecoverable" ? "Connection or temporary error interrupted this transfer. Reconnect to the internet and click Resume." : undefined}
                >
                  {displayState(primaryJob, pending[primaryJob.id])}
                </span>
              </div>
              <div className="card-path" title={primaryJob.localPath}>{primaryJob.localPath}</div>
              {(() => {
                const lp = computeLiveProgress(primaryJob);
                return (
                  <>
                    <div className="progress-track">
                      <div className="progress-fill-live" style={{ width: `${lp.livePct}%` }} />
                      <div
                        className={`progress-fill-confirmed${primaryJob.state === "Transferring" ? " is-active" : ""}`}
                        style={{ width: `${primaryJob.percentValue}%` }}
                      />
                      <progress
                        className="sr-only"
                        aria-label="Confirmed progress"
                        value={primaryJob.percentValue}
                        max={100}
                      />
                    </div>
                    <div className="card-metrics-row">
                      <span className="num" title={lp.title}>
                        <AnimatedMetricText text={lp.label} enabled={animateNumbers} grouping={numGrouping} />
                      </span>
                      <span className="num" title={`${primaryJob.confirmedBytes} / ${primaryJob.totalBytes} B`}>
                        <AnimatedMetricText text={primaryJob.fractionText} enabled={animateNumbers} grouping={numGrouping} />
                        {primaryJob.remainingText && (
                          <span className="remaining-muted">
                            {" "}(<AnimatedMetricText text={primaryJob.remainingText} enabled={animateNumbers} grouping={numGrouping} /> left)
                          </span>
                        )}
                      </span>
                    </div>
                  </>
                );
              })()}
              {primaryJob.state === "Transferring" && (
                <LocalActivity job={primaryJob} animateNumbers={animateNumbers} grouping={numGrouping} />
              )}
              {(primaryJob.state === "Preparing" || primaryJob.state === "Verifying") && primaryJob.hash && (
                <HashProgressPanel hash={primaryJob.hash} animateNumbers={animateNumbers} grouping={numGrouping} />
              )}
              <div className="metrics-grid">
                <div>
                  <label title="Buffered local read/write rate (may lead server-confirmed progress)">
                    {primaryJob.direction === "upload" ? "Upload speed (buffered)" : "Download speed"}
                  </label>
                  <div className="num">
                    <AnimatedMetricText text={primaryJob.speedText} enabled={animateNumbers} grouping={numGrouping} />
                    {primaryJob.speedLimitText && (
                      <span className="speed-limit-tag"> ({primaryJob.speedLimitText} max)</span>
                    )}
                  </div>
                </div>
                <div>
                  <label>ETA from confirmed progress</label>
                  <div className="num">
                    <AnimatedMetricText text={livePrimaryEtaText} enabled={animateNumbers} grouping={numGrouping} />
                    {primaryJob.finishAtText && (
                      <> (≈ <AnimatedMetricText text={primaryJob.finishAtText} enabled={animateNumbers} grouping={numGrouping} />)</>
                    )}
                  </div>
                </div>
                <div>
                  <label>Confirmed avg</label>
                  <div className="num">
                    <AnimatedMetricText text={primaryJob.avgSpeedText || "—"} enabled={animateNumbers} grouping={numGrouping} />
                  </div>
                </div>
                <div>
                  <label>Elapsed</label>
                  <div className="num">
                    <AnimatedMetricText text={primaryJob.elapsedText || "—"} enabled={animateNumbers} grouping={numGrouping} />
                  </div>
                </div>
                <div>
                  <label>Chunk size</label>
                  <div className="num">
                    <AnimatedMetricText text={primaryJob.chunkSizeText} enabled={animateNumbers} grouping={numGrouping} />
                  </div>
                </div>
                <div>
                  <label>Chunks completed</label>
                  <div className="num">
                    <AnimatedMetricText text={primaryJob.chunksText} enabled={animateNumbers} grouping={numGrouping} />
                  </div>
                </div>
                <div>
                  <label>Current chunk</label>
                  <div className="num">
                    <AnimatedMetricText text={primaryJob.currentChunkText} enabled={animateNumbers} grouping={numGrouping} />
                  </div>
                </div>
                <div>
                  <label>Checkpoint</label>
                  <div className="num">
                    <AnimatedMetricText text={primaryJob.checkpointText} enabled={animateNumbers} grouping={numGrouping} />
                  </div>
                </div>
              </div>
              {primaryJob.verificationResult && <p>Verification: {verificationText(primaryJob)}</p>}
              {primaryJob.sessionWarning && <div className="banner warn" role="alert">{primaryJob.sessionWarning}</div>}
              {primaryJob.sanitizedError && <p role="alert">{primaryJob.sanitizedError}</p>}
              <div className="card-actions">
                <div className="card-actions-group">{jobActions(primaryJob, "card")}</div>
                <button type="button" onClick={() => setSelectedJobId(primaryJob.id)}>
                  Details
                </button>
              </div>
            </article>
          ) : (
            <p className="empty-state">No active transfers queued.</p>
          )}

          {activeJobs.length > 0 && (
            <>
              <div className="queue-bulk-bar">
                <div className="card-actions-group">
                  {selectedTransferIds.size > 0 ? (
                    <>
                      <button
                        type="button"
                        disabled={hasRunnable}
                        title={hasRunnable ? "Pause all transfers first before bulk cancel or clear queue" : undefined}
                        onClick={() => {
                          const ids = activeJobs.filter((j) => selectedTransferIds.has(j.id)).map((j) => j.id);
                          if (ids.length > 0) {
                            setBulkConfirm({ action: "cancel", ids, label: `Cancel ${ids.length} selected transfer(s)?` });
                          }
                        }}
                      >
                        Cancel selected ({selectedTransferIds.size})
                      </button>
                      <button
                        type="button"
                        className="btn-danger"
                        disabled={hasRunnable}
                        title={hasRunnable ? "Pause all transfers first before bulk cancel or clear queue" : undefined}
                        onClick={() => {
                          const ids = activeJobs.filter((j) => selectedTransferIds.has(j.id)).map((j) => j.id);
                          if (ids.length > 0) {
                            setBulkConfirm({ action: "remove", ids, label: `Remove ${ids.length} selected transfer(s) from queue?` });
                          }
                        }}
                      >
                        Remove selected ({selectedTransferIds.size})
                      </button>
                      <button type="button" onClick={() => setSelectedTransferIds(new Set())}>
                        Clear selection
                      </button>
                    </>
                  ) : (
                    <span className="settings-note" style={{ margin: 0 }}>
                      Select transfers for bulk actions
                    </span>
                  )}
                </div>
                <div className="card-actions-group">
                  {hasRunnable && (
                    <button type="button" onClick={() => void handlePauseAll()}>
                      Pause all
                    </button>
                  )}
                  {hasPaused && (
                    <button type="button" className="btn-primary" onClick={() => void handleResumeAll()}>
                      Resume all
                    </button>
                  )}
                  <button
                    type="button"
                    disabled={hasRunnable}
                    title={hasRunnable ? "Pause all transfers first before bulk cancel or clear queue" : undefined}
                    onClick={() =>
                      setBulkConfirm({
                        action: "cancel",
                        ids: activeJobs.map((j) => j.id),
                        label: `Cancel all ${activeJobs.length} paused/idle transfer(s)?`
                      })
                    }
                  >
                    Cancel all
                  </button>
                  <button
                    type="button"
                    className="btn-danger"
                    disabled={hasRunnable}
                    title={hasRunnable ? "Pause all transfers first before bulk cancel or clear queue" : undefined}
                    onClick={() =>
                      setBulkConfirm({
                        action: "remove",
                        ids: activeJobs.map((j) => j.id),
                        label: `Clear all ${activeJobs.length} transfer(s) from queue?`
                      })
                    }
                  >
                    Clear queue
                  </button>
                </div>
              </div>
              <table className="queue-table">
                <thead>
                  <tr>
                    <th className="col-check">
                      <input
                        type="checkbox"
                        aria-label="Select all transfers"
                        checked={activeJobs.length > 0 && activeJobs.every((j) => selectedTransferIds.has(j.id))}
                        onChange={(e) => {
                          if (e.target.checked) {
                            setSelectedTransferIds(new Set(activeJobs.map((j) => j.id)));
                          } else {
                            setSelectedTransferIds(new Set());
                          }
                        }}
                      />
                    </th>
                    <th>File</th>
                  <th className="col-dir">Direction</th>
                  <th className="col-status">Status</th>
                  <th className="num col-progress">Progress</th>
                  <th className="num col-speed" title="Buffered read/write speed (may lead server-confirmed progress)">Speed</th>
                  <th className="num col-eta">ETA</th>
                  <th className="col-actions">Actions</th>
                </tr>
              </thead>
              <tbody>
                {pagedActiveJobs.map((j) => (
                  <tr key={j.id} className={selectedJobId === j.id ? "selected" : ""} onClick={() => setSelectedJobId(j.id)}>
                    <td className="col-check" onClick={(e) => e.stopPropagation()}>
                      <input
                        type="checkbox"
                        aria-label={`Select ${j.originalName}`}
                        checked={selectedTransferIds.has(j.id)}
                        onChange={(e) => {
                          setSelectedTransferIds((prev) => {
                            const next = new Set(prev);
                            if (e.target.checked) next.add(j.id);
                            else next.delete(j.id);
                            return next;
                          });
                        }}
                      />
                    </td>
                    <td className="cell-truncate" title={j.originalName}>{j.originalName}</td>
                    <td>{j.direction}</td>
                    <td>
                      <span className="status-badge" data-state={j.state}>{displayState(j, pending[j.id])}</span>
                    </td>
                    {(() => {
                      const lp = computeLiveProgress(j);
                      return (
                        <td className="num" title={lp.title}>
                          <AnimatedMetricText text={lp.label} enabled={animateNumbers} grouping={numGrouping} />
                        </td>
                      );
                    })()}
                    <td className="num">
                      <AnimatedMetricText text={j.speedText} enabled={animateNumbers} grouping={numGrouping} />
                      {j.speedLimitText && <span className="speed-limit-tag"> ({j.speedLimitText} max)</span>}
                    </td>
                    <td className="num">
                      <AnimatedMetricText
                        text={j.id === primaryJob?.id ? livePrimaryEtaText : j.etaText}
                        enabled={animateNumbers}
                        grouping={numGrouping}
                      />
                    </td>
                    <td className="actions-cell" onClick={(e) => e.stopPropagation()}>
                      <div className="actions-group">{jobActions(j, "queue")}</div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
            <PaginationBar
              page={safeTransfersPage}
              totalPages={totalTransfersPages}
              totalItems={activeJobs.length}
              pageSize={TRANSFERS_PAGE_SIZE}
              onPageChange={setTransfersPage}
            />
            </>
          )}
        </section>
      )}

      {tab === "queue" && (
        <QueueOverview
          jobs={activeJobs}
          lastCompleted={historyJobs.find((j) => j.state === "Completed") ?? null}
          sessionCompleted={queueBatch}
          selectedJobId={selectedJobId}
          prefs={savedPrefs}
          onSelectJob={(id) => {
            setSelectedJobId(id);
            setTab("transfers");
          }}
          onMoveJob={async (id, delta) => {
            setActionError(null);
            try {
              await api.moveJob(id, delta);
              await refresh();
            } catch (err) {
              setActionError(err instanceof Error ? err.message : "Could not reorder queue item.");
            }
          }}
        />
      )}

      {tab === "drive" && (
        <DriveBrowser
          breadcrumbs={breadcrumbs}
          entries={driveEntries}
          loading={driveLoading}
          accountKey={auth.connected ? (auth.accountId ?? auth.displayEmail ?? "") : ""}
          prefs={prefs}
          onNavigate={(next, id) => {
            const currentId = breadcrumbs[breadcrumbs.length - 1]?.id;
            if (id === currentId && driveLoading) return;
            const firstIdx = next.findIndex((b) => b.id === id);
            const deduped = firstIdx >= 0 ? next.slice(0, firstIdx + 1) : next;
            setBreadcrumbs(deduped);
            void loadDrive(id);
          }}
          onSetDestination={(cur, pathCrumbs) => {
            const targetCrumbs = pathCrumbs ?? breadcrumbs;
            const fullPath = targetCrumbs.map((b) => b.name).join(" / ");
            setDestFolder({
              id: cur.id,
              name: cur.name,
              fullPath
            });
            const nextPrefs: Preferences = {
              ...savedPrefs,
              uploadDestId: cur.id,
              uploadDestPath: fullPath,
              uploadDestBreadcrumbs: targetCrumbs
            };
            setSavedPrefs(nextPrefs);
            setDraft((prev) =>
              prev ? { ...prev, uploadDestId: cur.id, uploadDestPath: fullPath, uploadDestBreadcrumbs: targetCrumbs } : null
            );
            void api.savePreferences(nextPrefs).catch(() => {
              setActionError("Could not persist upload destination.");
            });
            showToast(`Upload destination set to ${fullPath}`);
          }}
          onRefresh={(id) => void loadDrive(id)}
          onCreateFolder={async (parentId, name) => {
            await api.createDriveFolder(parentId, name);
            await loadDrive(parentId);
            showToast(`Created folder "${name}"`);
          }}
          onRenameEntry={async (entry, newName) => {
            await api.renameDriveEntry(entry.id, newName);
            if (entry.isFolder) {
              const currentCrumbs = savedPrefs.uploadDestBreadcrumbs ?? [];
              const affectsDest = entry.id === destFolder.id || currentCrumbs.some((b) => b.id === entry.id);
              if (affectsDest) {
                const updatedCrumbs = currentCrumbs.map((b) => (b.id === entry.id ? { ...b, name: newName } : b));
                const updatedPath = updatedCrumbs.length > 0 ? updatedCrumbs.map((b) => b.name).join(" / ") : newName;
                setDestFolder((prev) => ({
                  ...prev,
                  name: entry.id === prev.id ? newName : prev.name,
                  fullPath: updatedPath
                }));
                const nextPrefs: Preferences = {
                  ...savedPrefs,
                  uploadDestPath: updatedPath,
                  uploadDestBreadcrumbs: updatedCrumbs.length > 0 ? updatedCrumbs : savedPrefs.uploadDestBreadcrumbs
                };
                setSavedPrefs(nextPrefs);
                setDraft((prev) =>
                  prev
                    ? {
                        ...prev,
                        uploadDestPath: updatedPath,
                        uploadDestBreadcrumbs: updatedCrumbs.length > 0 ? updatedCrumbs : prev.uploadDestBreadcrumbs
                      }
                    : null
                );
                void api.savePreferences(nextPrefs).catch(() => {});
              }
            }
            await loadDrive(breadcrumbs[breadcrumbs.length - 1].id);
            showToast(`Renamed to "${newName}"`);
          }}
          onTrashEntries={async (list) => {
            const trashedIds = new Set<string>();
            const failedNames: string[] = [];
            for (const item of list) {
              try {
                await api.trashDriveEntry(item.id);
                trashedIds.add(item.id);
              } catch {
                failedNames.push(item.name);
              }
            }
            if (trashedIds.size > 0) {
              const currentCrumbs = savedPrefs.uploadDestBreadcrumbs ?? [];
              if (trashedIds.has(destFolder.id) || currentCrumbs.some((b) => trashedIds.has(b.id))) {
                revertDestinationToRoot("Upload destination was moved to Trash; reverted to My Drive.");
              }
              await loadDrive(breadcrumbs[breadcrumbs.length - 1].id);
            }
            if (failedNames.length > 0) {
              setActionError(
                trashedIds.size > 0
                  ? `Moved ${trashedIds.size} item(s) to trash, but failed to trash ${failedNames.length} item(s).`
                  : `Could not move ${failedNames.length} item(s) to trash.`
              );
              return;
            }
            showToast(list.length === 1 ? `Moved "${list[0].name}" to trash` : `Moved ${list.length} items to trash`);
          }}
          onDownload={(e) => void handleDownloadEntry(e)}
          onDownloadBatch={(list) => void handleDownloadBatch(list)}
          onGetThumbnail={(id) => api.getDriveThumbnail(id)}
          onOpenInDrive={(e) => void api.openDriveFile(e.id, e.isFolder).catch((err) => setActionError(String(err)))}
        />
      )}

      {tab === "history" && (
        <section className="panel">
          {lifetimeStats && (
            <div className="stats-strip" aria-label="Lifetime transfer statistics">
              <div className="stat-card">
                <span className="stat-label">Total Uploaded</span>
                <strong className="stat-value num">
                  <AnimatedMetricText text={lifetimeStats.uploadedText} enabled={animateNumbers} grouping={numGrouping} />
                </strong>
                <span className="stat-sub num">
                  <AnimatedMetricText text={`${lifetimeStats.uploadedFiles} file(s)`} enabled={animateNumbers} grouping={numGrouping} />
                </span>
              </div>
              <div className="stat-card">
                <span className="stat-label">Total Downloaded</span>
                <strong className="stat-value num">
                  <AnimatedMetricText text={lifetimeStats.downloadedText} enabled={animateNumbers} grouping={numGrouping} />
                </strong>
                <span className="stat-sub num">
                  <AnimatedMetricText text={`${lifetimeStats.downloadedFiles} file(s)`} enabled={animateNumbers} grouping={numGrouping} />
                </span>
              </div>
              <div className="stat-card">
                <span className="stat-label">Completed Transfers</span>
                <strong className="stat-value num">
                  <AnimatedMetricText text={String(lifetimeStats.totalFiles)} enabled={animateNumbers} grouping={numGrouping} />
                </strong>
                <span className="stat-sub">Lifetime total</span>
              </div>
            </div>
          )}
          {historyJobs.length > 0 ? (
            <>
              <div className="history-controls">
                <input
                  type="search"
                  className="history-search"
                  placeholder="Search name, path, hash, or error..."
                  aria-label="Search history"
                  value={historyQuery}
                  onChange={(e) => setHistoryQuery(e.target.value)}
                />
                <select
                  aria-label="Filter by direction"
                  value={historyDir}
                  onChange={(e) => setHistoryDir(e.target.value as HistoryDirectionFilter)}
                >
                  <option value="all">All directions</option>
                  <option value="upload">Upload</option>
                  <option value="download">Download</option>
                </select>
                <select
                  aria-label="Filter by status"
                  value={historyStatus}
                  onChange={(e) => setHistoryStatus(e.target.value as HistoryStatusFilter)}
                >
                  <option value="all">All statuses</option>
                  <option value="Completed">Completed</option>
                  <option value="Cancelled">Cancelled</option>
                </select>
                <select
                  aria-label="Sort history"
                  value={historySort}
                  onChange={(e) => setHistorySort(e.target.value as HistorySort)}
                >
                  <option value="newest">Newest first</option>
                  <option value="oldest">Oldest first</option>
                  <option value="largest">Largest first</option>
                  <option value="smallest">Smallest first</option>
                  <option value="name_asc">Name (A → Z / Unicode)</option>
                  <option value="name_desc">Name (Z → A / Unicode)</option>
                </select>
              </div>
              <div className="toolbar">
                <div className="card-actions-group">
                  <button type="button" onClick={toggleAllHistory}>
                    {filteredHistoryJobs.length > 0 && filteredHistoryJobs.every((j) => selectedHistoryIds.has(j.id))
                      ? "Clear selection"
                      : `Select all (${filteredHistoryJobs.length})`}
                  </button>
                  {selectedHistoryIds.size > 0 && (
                    <button type="button" className="btn-danger" onClick={() => void handleBulkRemoveHistory()}>
                      Remove selected ({selectedHistoryIds.size})
                    </button>
                  )}
                </div>
                <span className="settings-note" style={{ margin: 0 }}>
                  {filteredHistoryJobs.length !== historyJobs.length
                    ? `Showing ${filteredHistoryJobs.length} of ${historyJobs.length} · Click any row to view full details`
                    : "Click any row to view full details"}
                </span>
              </div>
              <table className="queue-table">
                <thead>
                  <tr>
                    <th className="col-check">
                      <input
                        type="checkbox"
                        aria-label="Select all on page"
                        checked={allPageHistorySelected}
                        onChange={togglePageHistory}
                      />
                    </th>
                    <th>File</th>
                    <th className="col-date">Date</th>
                    <th className="col-dir">Direction</th>
                    <th className="col-status">Status</th>
                    <th className="num col-size">Size</th>
                    <th className="col-verif">Verification</th>
                    <th className="col-history-actions">Actions</th>
                  </tr>
                </thead>
                <tbody>
                  {pagedHistoryJobs.map((j) => (
                    <tr key={j.id} className={selectedJobId === j.id ? "selected" : ""} onClick={() => setSelectedJobId(j.id)}>
                      <td className="col-check" onClick={(e) => e.stopPropagation()}>
                        <input
                          type="checkbox"
                          aria-label={`Select ${j.originalName}`}
                          checked={selectedHistoryIds.has(j.id)}
                          onChange={() => toggleHistorySelection(j.id)}
                        />
                      </td>
                      <td className="cell-truncate" title={j.originalName}>{j.originalName}</td>
                      <td className="num col-date" title={j.updatedAtText || "—"}>{compactDate(j.updatedAtText)}</td>
                      <td>{j.direction}</td>
                      <td>
                        <span
                          className="status-badge"
                          data-state={j.state}
                          title={j.state === "FailedRecoverable" ? "Connection or temporary error interrupted this transfer. Reconnect to the internet and click Resume." : undefined}
                        >
                          {displayState(j, pending[j.id])}
                        </span>
                      </td>
                      <td className="num" title={`${j.confirmedBytes} / ${j.totalBytes} B`}>
                        <AnimatedMetricText text={j.fractionText} enabled={animateNumbers} grouping={numGrouping} />
                      </td>
                      <td className="cell-truncate" title={verificationText(j)}>{verificationText(j)}</td>
                      <td className="actions-cell" onClick={(e) => e.stopPropagation()}>
                        <div className="actions-group">{jobActions(j, "history")}</div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
              <PaginationBar
                page={safeHistoryPage}
                totalPages={totalHistoryPages}
                totalItems={filteredHistoryJobs.length}
                pageSize={HISTORY_PAGE_SIZE}
                onPageChange={setHistoryPage}
              />
            </>
          ) : (
            <p className="empty-state">No completed or cancelled transfers yet.</p>
          )}
        </section>
      )}

      {tab === "speed" && (
        <SpeedGraph
          samples={globalSpeedSamples}
          speedUnit={prefs.speedUnit}
          speedPrecision={prefs.speedPrecision}
          animateNumbers={animateNumbers}
          grouping={numGrouping}
        />
      )}

      {tab === "settings" && (
        <SettingsPanel
          auth={auth}
          oauthJson={oauthJson}
          prefs={prefs}
          onOAuthJsonChange={setOauthJson}
          onImportOAuth={() =>
            void api
              .importOAuthClientJSON(oauthJson)
              .then(() => {
                setOauthJson("");
                showToast("OAuth client settings imported.");
              })
              .catch(() => setActionError("Could not import OAuth settings."))
          }
          onChangeAccount={changeAccount}
          onChangePrefs={setDraft}
          onSavePrefs={handleSavePrefs}
          hasActiveTransfer={activeJobs.some((j) =>
            ["Queued", "Preparing", "Transferring", "RetryWaiting", "Verifying", "Pausing", "Cancelling"].includes(j.state)
          )}
          clearingData={clearingData}
          onOpenDataFolder={() =>
            void api.openDataFolder().catch(() => setActionError("Could not open local data folder."))
          }
          onRequestClearData={() => setConfirmClearData(true)}
          appVersion={appVersion}
          checkingUpdate={checkingUpdate}
          updateStatus={updateStatus}
          onCheckUpdates={() => void handleCheckUpdates()}
          onOpenExternalURL={(url) =>
            void api.openExternalURL(url).catch((err) => setActionError(String(err)))
          }
        />
      )}

      {downloadConflict && (
        <div className="modal-backdrop" onClick={() => setDownloadConflict(null)}>
          <aside
            className="details-drawer modal-dialog"
            role="dialog"
            aria-modal="true"
            aria-label="Download file conflict"
            onClick={(e) => e.stopPropagation()}
          >
            <div className="details-header">
              <strong>File already exists</strong>
              <button type="button" onClick={() => setDownloadConflict(null)}>
                Cancel
              </button>
            </div>
            <p className="settings-note" style={{ marginTop: 8 }}>
              A file already exists at <code>{downloadConflict.targetPath}</code>. Choose whether to rename the new
              download or replace the existing file.
            </p>
            <label style={{ display: "block", marginTop: 10 }}>
              New file name
              <input
                type="text"
                value={downloadConflict.renameValue}
                onChange={(e) =>
                  setDownloadConflict((prev) => (prev ? { ...prev, renameValue: e.target.value } : null))
                }
                style={{ width: "100%", marginTop: 4 }}
              />
            </label>
            <div className="toolbar" style={{ marginTop: 14, marginBottom: 0, justifyContent: "flex-end" }}>
              <button type="button" onClick={() => setDownloadConflict(null)}>
                Cancel
              </button>
              <button
                type="button"
                className="btn-danger"
                disabled={!downloadConflict.approvalToken}
                title={
                  downloadConflict.approvalToken
                    ? "Replace the existing file"
                    : "Existing destination cannot be safely replaced; choose Rename instead"
                }
                onClick={() => {
                  const c = downloadConflict;
                  setDownloadConflict(null);
                  void api
                    .enqueueDownloadWithPolicy(c.entry.id, c.destDir, "replace", c.approvalToken || "")
                    .then(async () => {
                      setTab("transfers");
                      await refresh();
                      showToast(`Queued download (replacing existing): ${c.entry.name}`);
                    })
                    .catch((err) => setActionError(err instanceof Error ? err.message : "Could not enqueue download."));
                }}
              >
                Replace Existing
              </button>
              <button
                type="button"
                className="btn-primary"
                disabled={!downloadConflict.renameValue.trim()}
                onClick={() => {
                  const c = downloadConflict;
                  setDownloadConflict(null);
                  void api
                    .enqueueDownloadWithPolicy(c.entry.id, c.destDir, "rename", c.renameValue.trim())
                    .then(async () => {
                      setTab("transfers");
                      await refresh();
                      showToast(`Queued download as ${c.renameValue.trim()}`);
                    })
                    .catch((err) => setActionError(err instanceof Error ? err.message : "Could not enqueue download."));
                }}
              >
                Rename & Download
              </button>
            </div>
          </aside>
        </div>
      )}

      {bulkConfirm && (
        <div className="modal-backdrop" onClick={() => !bulkBusy && setBulkConfirm(null)}>
          <div className="modal-card" onClick={(e) => e.stopPropagation()}>
            <div className="modal-header">
              <strong>{bulkConfirm.action === "cancel" ? "Confirm Bulk Cancel" : "Confirm Bulk Remove"}</strong>
              <button type="button" disabled={bulkBusy} onClick={() => setBulkConfirm(null)}>
                Close
              </button>
            </div>
            <p className="settings-note">{bulkConfirm.label}</p>
            <div className="toolbar" style={{ marginTop: 12, marginBottom: 0 }}>
              <button type="button" disabled={bulkBusy} onClick={() => setBulkConfirm(null)}>
                Cancel
              </button>
              <button
                type="button"
                className={bulkConfirm.action === "remove" ? "btn-danger" : "btn-primary"}
                disabled={bulkBusy}
                onClick={() => void executeBulkAction()}
              >
                {bulkBusy
                  ? "Working..."
                  : bulkConfirm.action === "cancel"
                    ? "Confirm Cancel"
                    : "Confirm Remove"}
              </button>
            </div>
          </div>
        </div>
      )}
      {confirmClearData && (
        <div className="modal-backdrop" onClick={() => !clearingData && setConfirmClearData(false)}>
          <aside
            className="details-drawer modal-dialog"
            role="dialog"
            aria-modal="true"
            aria-label="Confirm clear local data"
            onClick={(e) => e.stopPropagation()}
          >
            <div className="details-header">
              <strong>Clear local data?</strong>
              <button type="button" disabled={clearingData} onClick={() => setConfirmClearData(false)}>
                Cancel
              </button>
            </div>
            <p className="settings-note" style={{ marginTop: 10 }}>
              This will permanently delete your local SQLite database, transfer checkpoints, history, preferences, and
              saved OAuth credentials/tokens.
              {auth.connected ? " You will be signed out and must re-import your OAuth JSON to sign in again." : ""}{" "}
              Files in Google Drive and completed downloads will not be affected.
            </p>
            <div className="toolbar" style={{ marginTop: 14, marginBottom: 0, justifyContent: "flex-end" }}>
              <button type="button" disabled={clearingData} onClick={() => setConfirmClearData(false)}>
                Cancel
              </button>
              <button
                type="button"
                className="btn-danger"
                disabled={clearingData}
                onClick={async () => {
                  setClearingData(true);
                  setActionError(null);
                  try {
                    await api.clearLocalData();
                    setConfirmClearData(false);
                    setAuth({ connected: false });
                    setOauthJson("");
                    setSelectedJobId(null);
                    setSelectedHistoryIds(new Set());
                    setHistoryPage(1);
                    setDriveEntries([]);
                    setBreadcrumbs([{ id: "root", name: "My Drive" }]);
                    setDestFolder({ id: "root", name: "My Drive", fullPath: "My Drive" });
                    setSavedPrefs(await api.getPreferences());
                    setDraft(null);
                    await refresh();
                    setLifetimeStats(await api.getLifetimeStats());
                    showToast("Local data cleared.");
                  } catch (err) {
                    setActionError(err instanceof Error ? err.message : "Could not clear local data.");
                  } finally {
                    setClearingData(false);
                  }
                }}
              >
                {clearingData ? "Clearing..." : "Confirm Clear"}
              </button>
            </div>
          </aside>
        </div>
      )}

      {inspectedJob && (
        <div className="modal-backdrop" onClick={() => setSelectedJobId(null)}>
          <aside
            className="details-drawer modal-dialog"
            role="dialog"
            aria-modal="true"
            aria-label="Job details"
            onClick={(e) => e.stopPropagation()}
          >
            <div className="card-head">
              <strong className="card-title" title={inspectedJob.originalName}>Details: {inspectedJob.originalName}</strong>
              <div className="card-actions-group">
                {inspectedJob.remoteFileId && inspectedJob.state === "Completed" && (
                  <button
                    type="button"
                    onClick={() => void api.openDriveFile(inspectedJob.remoteFileId!, false).catch((err) => setActionError(String(err)))}
                  >
                    Open in Google Drive
                  </button>
                )}
                <button type="button" className="btn-primary" onClick={() => setSelectedJobId(null)}>
                  Close
                </button>
              </div>
            </div>
            <div className="details-grid">
              <div className="detail-row">
                <span className="detail-value">File: {inspectedJob.originalName}</span>
                <button type="button" className="copy-btn" onClick={() => { void navigator.clipboard?.writeText(inspectedJob.originalName); showToast("Copied to clipboard"); }}>Copy</button>
              </div>
              <div>Status: {inspectedJob.direction} · {inspectedJob.state} ({inspectedJob.percentText})</div>
              <div>Size: {inspectedJob.fractionText} ({inspectedJob.totalBytes} B)</div>
              <div className="detail-row">
                <span className="detail-value">Exact bytes: {inspectedJob.confirmedBytes} / {inspectedJob.totalBytes}</span>
                <button type="button" className="copy-btn" onClick={() => { void navigator.clipboard?.writeText(`${inspectedJob.confirmedBytes} / ${inspectedJob.totalBytes}`); showToast("Copied to clipboard"); }}>Copy</button>
              </div>
              <div>Retries: {inspectedJob.retryCount}</div>
              <div className="detail-row">
                <span className="detail-value">Created: {inspectedJob.createdAtText || "—"}</span>
                {inspectedJob.createdAtText && (
                  <button type="button" className="copy-btn" onClick={() => { void navigator.clipboard?.writeText(inspectedJob.createdAtText!); showToast("Copied to clipboard"); }}>Copy</button>
                )}
              </div>
              <div className="detail-row">
                <span className="detail-value">Updated: {inspectedJob.updatedAtText || "—"}</span>
                {inspectedJob.updatedAtText && (
                  <button type="button" className="copy-btn" onClick={() => { void navigator.clipboard?.writeText(inspectedJob.updatedAtText!); showToast("Copied to clipboard"); }}>Copy</button>
                )}
              </div>
              <div>Checkpoint: {inspectedJob.checkpointText}</div>
              <div>Verification: {verificationText(inspectedJob)}</div>
              <div className="detail-row">
                <span className="detail-value">Source SHA-256: {inspectedJob.sourceChecksum || "—"}</span>
                {inspectedJob.sourceChecksum && (
                  <button type="button" className="copy-btn" onClick={() => { void navigator.clipboard?.writeText(inspectedJob.sourceChecksum!); showToast("Copied to clipboard"); }}>Copy</button>
                )}
              </div>
              <div className="detail-row">
                <span className="detail-value">Remote checksum: {inspectedJob.remoteChecksum || "—"}</span>
                {inspectedJob.remoteChecksum && (
                  <button type="button" className="copy-btn" onClick={() => { void navigator.clipboard?.writeText(inspectedJob.remoteChecksum!); showToast("Copied to clipboard"); }}>Copy</button>
                )}
              </div>
              <div className="detail-row">
                <span className="detail-value card-path" style={{ margin: 0 }}>Path: {inspectedJob.localPath}</span>
                <button type="button" className="copy-btn" onClick={() => { void navigator.clipboard?.writeText(inspectedJob.localPath); showToast("Copied to clipboard"); }}>Copy</button>
              </div>
            </div>
            {inspectedJob.sessionWarning && <div className="banner warn" role="alert" style={{ marginTop: 8 }}>{inspectedJob.sessionWarning}</div>}
            <div style={{ marginTop: 6 }}>Last error: {inspectedJob.sanitizedError || "None"}</div>
          </aside>
        </div>
      )}
      {toast && (
        <div className={`toast${toast.kind === "warn" ? " toast-warn" : ""}`} role="status" aria-live="polite">
          {toast.message}
        </div>
      )}
    </main>
  );
}

function formatETASeconds(totalSeconds: number, format: "hhmmss" | "compact") {
  const s = Math.max(0, Math.floor(totalSeconds));
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  const sec = s % 60;
  if (format === "compact") {
    if (h > 0) return `${h}h ${m}m ${sec}s`;
    if (m > 0) return `${m}m ${sec}s`;
    return `${sec}s`;
  }
  return `${String(h).padStart(2, "0")}:${String(m).padStart(2, "0")}:${String(sec).padStart(2, "0")}`;
}

function compactDate(text?: string) {
  if (!text) return "—";
  return text.length >= 16 ? text.slice(5, 16) : text;
}

function computeLiveProgress(job: JobView) {
  const totalNum = Number(job.totalBytes);
  const livePct =
    job.state === "Transferring" && job.inFlightBytes > 0 && totalNum > 0
      ? Math.min(100, ((Number(job.confirmedBytes) + job.inFlightBytes) / totalNum) * 100)
      : job.percentValue;
  const hasLiveLead = livePct > job.percentValue;
  return {
    livePct,
    hasLiveLead,
    label: hasLiveLead ? `~${livePct.toFixed(4)}%` : job.percentText,
    title: hasLiveLead ? `Confirmed: ${job.percentText}` : undefined
  };
}

function verificationText(job: JobView) {
  const missing = job.direction === "upload" && job.state === "Completed" ? "Not verified" : "—";
  if (job.verificationResult === "acknowledged_unverified") return "Unverified (accepted)";
  if (job.verificationResult === "no_remote_checksum") return "Unverified (no Drive checksum)";
  const result = job.verificationResult || missing;
  return job.verificationLevel ? `${job.verificationLevel} · ${result}` : result;
}

export default App;
