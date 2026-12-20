import { useState } from "react";
import { AnimatedMetricText } from "./AnimatedMetricText";
import { PaginationBar } from "./PaginationBar";
import { formatSize, formatSpeed } from "./format";
import type { JobView, Preferences } from "./types";

interface Props {
  jobs: JobView[];
  lastCompleted?: JobView | null;
  sessionCompleted?: { completedFiles: number; completedBytes: number };
  selectedJobId: string | null;
  prefs: Preferences;
  onSelectJob: (id: string) => void;
  onMoveJob?: (id: string, delta: -1 | 1) => void;
}

const ACTIVE_STATES = new Set(["Transferring", "Preparing", "Verifying", "RetryWaiting"]);
const PAGE_SIZE = 20;

export function QueueOverview({ jobs, lastCompleted, sessionCompleted, selectedJobId, prefs, onSelectJob, onMoveJob }: Props) {
  const animate = Boolean(prefs.animateNumbers);
  const grouping = prefs.localeGrouping;
  const [listFilter, setListFilter] = useState<"auto" | "runnable" | "hold" | "all">("auto");
  const [page, setPage] = useState(1);

  const activeJobs = jobs.filter((j) => ACTIVE_STATES.has(j.state));
  const activeJob = activeJobs[0] ?? null;
  const queuedJobs = jobs.filter((j) => j.state === "Queued");
  const pausedJobs = jobs.filter((j) => j.state === "Paused");
  const queuedIndexMap = new Map(queuedJobs.map((j, idx) => [j.id, idx]));
  const pausedIndexMap = new Map(pausedJobs.map((j, idx) => [j.id, idx]));
  const onHoldJobs = jobs.filter((j) => !ACTIVE_STATES.has(j.state) && j.state !== "Queued");
  const runnableJobs = [...activeJobs, ...queuedJobs];

  let uploadCount = 0;
  let downloadCount = 0;
  for (const j of jobs) {
    if (j.direction === "upload") uploadCount++;
    else downloadCount++;
  }

  const sumBytes = (list: JobView[], includeInFlight: boolean) => {
    let total = 0;
    let done = 0;
    for (const j of list) {
      const t = Number(j.totalBytes);
      const c = Number(j.confirmedBytes);
      if (Number.isFinite(t) && t > 0) total += t;
      if (Number.isFinite(c) && c > 0) {
        const cur = includeInFlight && j.state === "Transferring" ? c + Math.max(0, j.inFlightBytes || 0) : c;
        done += Math.min(cur, Number.isFinite(t) ? t : cur);
      }
    }
    return { total, done, remaining: Math.max(0, total - done) };
  };

  const runnableStats = sumBytes(runnableJobs, true);
  const holdStats = sumBytes(onHoldJobs, false);

  const sessFiles = sessionCompleted?.completedFiles ?? 0;
  const sessBytes = sessionCompleted?.completedBytes ?? 0;
  const hasBatch = runnableJobs.length > 0 || sessFiles > 0;

  const progressNumer = hasBatch ? sessBytes + runnableStats.done : holdStats.done;
  const progressDenom = hasBatch ? sessBytes + runnableStats.total : holdStats.total;
  const totalCount = sessFiles + runnableJobs.length;
  const overallPct =
    progressDenom > 0
      ? Math.min(100, (progressNumer / progressDenom) * 100)
      : hasBatch && totalCount > 0
        ? Math.min(100, (sessFiles / totalCount) * 100)
        : 0;
  const pctText = `${overallPct.toFixed(prefs.percentPrecision)}%`;

  const maxSlots = prefs.maxConcurrentFiles ?? 4;
  let aggUpBps = 0;
  let aggDownBps = 0;
  for (const j of activeJobs) {
    const spd = j.speedBps ?? 0;
    if (spd > 0) {
      if (j.direction === "upload") aggUpBps += spd;
      else aggDownBps += spd;
    }
  }

  const displayRemaining = runnableJobs.length > 0 ? runnableStats.remaining : holdStats.remaining;
  const displayDone = runnableJobs.length > 0 ? runnableStats.done : holdStats.done;
  const displayTotal = runnableJobs.length > 0 ? runnableStats.total : holdStats.total;

  if (jobs.length === 0) {
    return (
      <section className="panel" aria-label="Task queue overview">
        <div className="queue-empty-box">
          <strong>Queue is empty</strong>
          <p className="settings-note" style={{ margin: "6px 0 0" }}>
            Add files from <strong>Transfers</strong> or <strong>Google Drive</strong> to see the live FIFO queue.
          </p>
        </div>
      </section>
    );
  }

  type CellItem =
    | { kind: "job"; job: JobView; pos: number; isFront: boolean; isBack: boolean }
    | { kind: "ellipsis"; hiddenCount: number }
    | { kind: "empty" };

  const cells: CellItem[] = [];
  if (queuedJobs.length === 0) {
    cells.push({ kind: "empty" });
  } else if (queuedJobs.length <= 5) {
    queuedJobs.forEach((job, i) => {
      cells.push({ kind: "job", job, pos: i + 1, isFront: i === 0, isBack: i === queuedJobs.length - 1 });
    });
  } else {
    for (let i = 0; i < 3; i++) {
      cells.push({ kind: "job", job: queuedJobs[i], pos: i + 1, isFront: i === 0, isBack: false });
    }
    cells.push({ kind: "ellipsis", hiddenCount: queuedJobs.length - 4 });
    const last = queuedJobs[queuedJobs.length - 1];
    cells.push({ kind: "job", job: last, pos: queuedJobs.length, isFront: false, isBack: true });
  }

  const effectiveFilter = listFilter === "auto" ? (runnableJobs.length > 0 ? "runnable" : "all") : listFilter;
  const filteredList =
    effectiveFilter === "runnable" ? runnableJobs : effectiveFilter === "hold" ? onHoldJobs : jobs;
  const totalPages = Math.max(1, Math.ceil(filteredList.length / PAGE_SIZE));
  const safePage = Math.min(page, totalPages);
  const pageItems = filteredList.slice((safePage - 1) * PAGE_SIZE, safePage * PAGE_SIZE);

  const stateParts: string[] = [];
  if (activeJobs.length > 0) stateParts.push(`${activeJobs.length}/${maxSlots} active`);
  if (queuedJobs.length > 0) stateParts.push(`${queuedJobs.length} queued`);
  if (onHoldJobs.length > 0) stateParts.push(`${onHoldJobs.length} paused`);

  return (
    <section className="panel" aria-label="Task queue overview">
      <div className="stats-strip">
        <div className="stat-card">
          <span className="stat-label">Queue Items</span>
          <strong className="stat-value num">
            <AnimatedMetricText text={String(jobs.length)} enabled={animate} grouping={grouping} />{" "}
            {jobs.length === 1 ? "file" : "files"}
          </strong>
          <span className="stat-sub num">
            ↑ <AnimatedMetricText text={String(uploadCount)} enabled={animate} grouping={grouping} /> · ↓{" "}
            <AnimatedMetricText text={String(downloadCount)} enabled={animate} grouping={grouping} /> ·{" "}
            <AnimatedMetricText text={stateParts.join(", ")} enabled={animate} grouping={grouping} />
          </span>
        </div>
        <div className="stat-card">
          <span className="stat-label">{runnableJobs.length > 0 ? "Runnable Remaining" : "On Hold Remaining"}</span>
          <strong className="stat-value num">
            <AnimatedMetricText text={formatSize(displayRemaining, prefs)} enabled={animate} grouping={grouping} />
          </strong>
          <span className="stat-sub num">
            <AnimatedMetricText
              text={`${formatSize(displayDone, prefs)} / ${formatSize(displayTotal, prefs)}`}
              enabled={animate}
              grouping={grouping}
            />
            {runnableJobs.length > 0 && onHoldJobs.length > 0 && (
              <>
                {" "}· +<AnimatedMetricText text={String(onHoldJobs.length)} enabled={animate} grouping={grouping} /> paused
              </>
            )}
          </span>
        </div>
        <div className="stat-card">
          <span className="stat-label">{hasBatch ? "Queue Progress" : "Paused Progress"}</span>
          <strong className="stat-value num">
            <AnimatedMetricText text={pctText} enabled={animate} grouping={grouping} />
          </strong>
          <div className="queue-progress-track" style={{ marginTop: 6, marginBottom: 4 }}>
            <div className="queue-progress-fill" style={{ width: `${overallPct}%` }} />
          </div>
          {sessFiles > 0 && (
            <span className="stat-sub num">
              <AnimatedMetricText
                text={`${sessFiles} / ${sessFiles + runnableJobs.length} files done`}
                enabled={animate}
                grouping={grouping}
              />
            </span>
          )}
          {(aggUpBps > 0 || aggDownBps > 0) && (
            <span className="stat-sub num">
              {aggUpBps > 0 ? `↑ ${formatSpeed(aggUpBps, prefs)}` : ""}
              {aggUpBps > 0 && aggDownBps > 0 ? " · " : ""}
              {aggDownBps > 0 ? `↓ ${formatSpeed(aggDownBps, prefs)}` : ""}
            </span>
          )}
        </div>
      </div>

      <div className="queue-diagram" aria-label="FIFO queue data structure">
        <div className="queue-stage-grid">
          {/* Col 1: Active / Processing */}
          <div className="queue-side-col">
            {activeJobs.length > 1 ? (
              <div className="queue-side-box is-working">
                <span className="queue-side-tag">
                  <span className="queue-live-dot" aria-hidden="true" />
                  Processing ({activeJobs.length} / {maxSlots})
                </span>
                {activeJobs.map((aj) => (
                  <button
                    key={aj.id}
                    type="button"
                    className={`link-btn cell-truncate${selectedJobId === aj.id ? " is-selected" : ""}`}
                    style={{ textAlign: "left", width: "100%", fontSize: "0.78rem" }}
                    title={`${aj.originalName} (${aj.state})`}
                    onClick={() => onSelectJob(aj.id)}
                  >
                    {aj.direction === "upload" ? "↑" : "↓"} {aj.originalName} ({aj.percentText})
                  </button>
                ))}
              </div>
            ) : activeJob ? (
              <button
                type="button"
                className={`queue-side-box is-working${selectedJobId === activeJob.id ? " is-selected" : ""}`}
                title={`${activeJob.originalName} (${activeJob.state})`}
                onClick={() => onSelectJob(activeJob.id)}
              >
                <span className="queue-side-tag">
                  <span className="queue-live-dot" aria-hidden="true" />
                  Processing ({activeJob.state})
                </span>
                <span className="queue-cell-name">
                  {activeJob.direction === "upload" ? "↑" : "↓"} {activeJob.originalName}
                </span>
                <span className="queue-cell-sub num">
                  <AnimatedMetricText text={activeJob.percentText} enabled={animate} grouping={grouping} />
                </span>
                <span
                  className="queue-node-bar"
                  style={{ width: `${Math.min(100, Math.max(0, activeJob.percentValue))}%` }}
                />
              </button>
            ) : (
              <div className="queue-side-box is-incoming">
                <span className="queue-side-tag">Dequeue</span>
                <span className="queue-cell-name">Idle</span>
                <span className="queue-cell-sub">
                  {onHoldJobs.length > 0 ? `${onHoldJobs.length} paused` : "Waiting"}
                </span>
              </div>
            )}
          </div>

          {/* Col 2: Horizontal Dequeue Arrow */}
          <div className="queue-connector-col">
            <span className={`queue-op-label${activeJob ? " is-active" : ""}`}>Dequeue</span>
            <svg
              className={`queue-connector-svg${activeJob ? " is-active" : ""}`}
              viewBox="0 0 72 24"
              fill="none"
              aria-hidden="true"
            >
              <line x1="70" y1="12" x2="6" y2="12" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" />
              <polyline
                points="13 5 5 12 13 19"
                stroke="currentColor"
                strokeWidth="2.4"
                strokeLinecap="round"
                strokeLinejoin="round"
              />
            </svg>
          </div>

          {/* Col 3: Contiguous Waiting Queue Buffer */}
          <div className="queue-center-col">
            <div className="queue-pointer-row">
              <span className="queue-pointer is-front">Front / Head</span>
              <span className="queue-pointer is-back">Back / Tail</span>
            </div>
            <div className="queue-buffer-cells">
              {cells.map((item, idx) => {
                if (item.kind === "empty") {
                  return (
                    <div key="empty" className="queue-cell is-empty">
                      <span className="queue-cell-name">No queued items</span>
                      <span className="queue-cell-sub">
                        {onHoldJobs.length > 0 ? `${onHoldJobs.length} paused on hold` : "Ready for new files"}
                      </span>
                    </div>
                  );
                }
                if (item.kind === "ellipsis") {
                  return (
                    <div key={`ellipsis-${idx}`} className="queue-cell is-ellipsis">
                      <span className="queue-cell-pos">···</span>
                      <span className="queue-cell-name num">+{item.hiddenCount} more</span>
                    </div>
                  );
                }
                const { job, pos, isFront, isBack } = item;
                return (
                  <button
                    key={job.id}
                    type="button"
                    className={`queue-cell${isFront ? " is-front" : ""}${isBack ? " is-back" : ""}${selectedJobId === job.id ? " is-selected" : ""}`}
                    title={`${job.originalName} (${job.state})`}
                    onClick={() => onSelectJob(job.id)}
                  >
                    <span className="queue-cell-pos num">#{pos}</span>
                    <span className="queue-cell-name">
                      {job.direction === "upload" ? "↑" : "↓"} {job.originalName}
                    </span>
                    <span className="queue-cell-sub num">
                      <AnimatedMetricText text={formatSize(Number(job.totalBytes), prefs)} enabled={animate} grouping={grouping} />
                    </span>
                  </button>
                );
              })}
            </div>
          </div>

          {/* Col 4: Horizontal Enqueue Arrow */}
          <div className="queue-connector-col">
            <span className="queue-op-label">Enqueue</span>
            <svg className="queue-connector-svg" viewBox="0 0 72 24" fill="none" aria-hidden="true">
              <line x1="70" y1="12" x2="6" y2="12" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" />
              <polyline
                points="13 5 5 12 13 19"
                stroke="currentColor"
                strokeWidth="2.4"
                strokeLinecap="round"
                strokeLinejoin="round"
              />
            </svg>
          </div>

          {/* Col 5: Incoming */}
          <div className="queue-side-col">
            <div className="queue-side-box is-incoming">
              <span className="queue-side-tag">Incoming</span>
              <span className="queue-cell-name">+ New files</span>
              <span className="queue-cell-sub">FIFO tail</span>
            </div>
          </div>
        </div>
        {lastCompleted && (
          <div className="queue-last-done" title={`Last completed: ${lastCompleted.originalName}`}>
            Last out: {lastCompleted.originalName}
          </div>
        )}
      </div>

      <div className="queue-order-section">
        <div className="queue-order-header">
          <div className="queue-filter-pills">
            <strong>Queue Order</strong>
            <button
              type="button"
              className={effectiveFilter === "runnable" ? "btn-primary" : ""}
              onClick={() => {
                setListFilter("runnable");
                setPage(1);
              }}
            >
              Runnable (<AnimatedMetricText text={String(runnableJobs.length)} enabled={animate} grouping={grouping} />)
            </button>
            <button
              type="button"
              className={effectiveFilter === "hold" ? "btn-primary" : ""}
              onClick={() => {
                setListFilter("hold");
                setPage(1);
              }}
            >
              On Hold (<AnimatedMetricText text={String(onHoldJobs.length)} enabled={animate} grouping={grouping} />)
            </button>
            <button
              type="button"
              className={effectiveFilter === "all" ? "btn-primary" : ""}
              onClick={() => {
                setListFilter("all");
                setPage(1);
              }}
            >
              All (<AnimatedMetricText text={String(jobs.length)} enabled={animate} grouping={grouping} />)
            </button>
          </div>
        </div>
        <div className="queue-order-list">
          {pageItems.length > 0 ? (
            pageItems.map((j, idx) => {
              const isQueued = j.state === "Queued";
              const isPaused = j.state === "Paused";
              const isReorderable = isQueued || isPaused;
              const groupIdx = isQueued
                ? (queuedIndexMap.get(j.id) ?? -1)
                : isPaused
                  ? (pausedIndexMap.get(j.id) ?? -1)
                  : -1;
              const groupLen = isQueued ? queuedJobs.length : isPaused ? pausedJobs.length : 0;
              const isActive = ACTIVE_STATES.has(j.state) || j.state === "Pausing" || j.state === "Cancelling";
              return (
                <div
                  key={j.id}
                  className={`queue-order-row${selectedJobId === j.id ? " is-selected" : ""}`}
                >
                  <button
                    type="button"
                    className="queue-order-main"
                    onClick={() => onSelectJob(j.id)}
                  >
                    <span className="queue-order-idx num">#{(safePage - 1) * PAGE_SIZE + idx + 1}</span>
                    <span className="cell-truncate" title={j.originalName}>
                      {j.direction === "upload" ? "↑" : "↓"} {j.originalName}
                    </span>
                    <span className="status-badge" data-state={j.state}>
                      {j.state}
                    </span>
                    <span className="num">{formatSize(Number(j.totalBytes), prefs)}</span>
                  </button>
                  <div className="queue-order-actions">
                    {isReorderable ? (
                      <>
                        <button
                          type="button"
                          className="btn-secondary btn-compact"
                          aria-label={`Move ${j.originalName} up`}
                          disabled={groupIdx <= 0}
                          onClick={(e) => {
                            e.stopPropagation();
                            onMoveJob?.(j.id, -1);
                          }}
                        >
                          ↑
                        </button>
                        <button
                          type="button"
                          className="btn-secondary btn-compact"
                          aria-label={`Move ${j.originalName} down`}
                          disabled={groupIdx < 0 || groupIdx >= groupLen - 1}
                          onClick={(e) => {
                            e.stopPropagation();
                            onMoveJob?.(j.id, 1);
                          }}
                        >
                          ↓
                        </button>
                      </>
                    ) : isActive ? (
                      <span
                        className="muted"
                        style={{ fontSize: "0.75rem" }}
                        title="Active transfer cannot be reordered; pause it first"
                      >
                        Running
                      </span>
                    ) : null}
                  </div>
                </div>
              );
            })
          ) : (
            <p className="settings-note" style={{ margin: "8px 0" }}>
              No items in this view.
            </p>
          )}
        </div>
        <PaginationBar
          page={safePage}
          totalPages={totalPages}
          totalItems={filteredList.length}
          pageSize={PAGE_SIZE}
          onPageChange={setPage}
        />
      </div>
    </section>
  );
}
