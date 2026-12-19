import { AnimatedMetricText } from "./AnimatedMetricText";
import { formatSize } from "./format";
import type { JobView, Preferences } from "./types";

interface Props {
  jobs: JobView[];
  selectedJobId: string | null;
  prefs: Preferences;
  onSelectJob: (id: string) => void;
}

const ACTIVE_STATES = new Set(["Transferring", "Preparing", "Verifying", "RetryWaiting"]);
const ATTENTION_STATES = new Set(["ActionRequired", "FailedRecoverable"]);

export function QueueOverview({ jobs, selectedJobId, prefs, onSelectJob }: Props) {
  if (jobs.length === 0) return null;

  const animate = Boolean(prefs.animateNumbers);
  const grouping = prefs.localeGrouping;

  let totalBytes = 0;
  let confirmedBytes = 0;
  let uploadCount = 0;
  let downloadCount = 0;
  let activeCount = 0;
  let queuedCount = 0;
  let pausedCount = 0;

  for (const j of jobs) {
    const t = Number(j.totalBytes);
    const c = Number(j.confirmedBytes);
    if (Number.isFinite(t) && t > 0) totalBytes += t;
    if (Number.isFinite(c) && c > 0) confirmedBytes += Math.min(c, Number.isFinite(t) ? t : c);
    if (j.direction === "upload") uploadCount++;
    else downloadCount++;
    if (ACTIVE_STATES.has(j.state)) activeCount++;
    else if (j.state === "Queued") queuedCount++;
    else pausedCount++;
  }

  const remainingBytes = Math.max(0, totalBytes - confirmedBytes);
  const overallPct = totalBytes > 0 ? Math.min(100, (confirmedBytes / totalBytes) * 100) : 0;
  const pctText = `${overallPct.toFixed(prefs.percentPrecision)}%`;
  const confirmedText = formatSize(confirmedBytes, prefs);
  const totalText = formatSize(totalBytes, prefs);
  const remainingText = formatSize(remainingBytes, prefs);

  const headJob = jobs[0];
  const tailJobs = jobs.slice(1);
  const visibleTail = tailJobs.slice(0, 5);
  const hiddenTail = tailJobs.slice(5);
  const hiddenRemaining = hiddenTail.reduce((acc, j) => {
    const rem = Math.max(0, Number(j.totalBytes) - Number(j.confirmedBytes));
    return acc + (Number.isFinite(rem) ? rem : 0);
  }, 0);

  const headWorking = ACTIVE_STATES.has(headJob.state);

  return (
    <section className="queue-overview" aria-label="Task queue overview">
      <div className="queue-summary-top">
        <div className="queue-pills">
          <span className="queue-title">Task Queue</span>
          <span className="queue-pill num">
            <AnimatedMetricText text={String(jobs.length)} enabled={animate} grouping={grouping} />{" "}
            {jobs.length === 1 ? "file" : "files"}
          </span>
          {uploadCount > 0 && (
            <span className="queue-pill num">
              ↑ <AnimatedMetricText text={String(uploadCount)} enabled={animate} grouping={grouping} />
            </span>
          )}
          {downloadCount > 0 && (
            <span className="queue-pill num">
              ↓ <AnimatedMetricText text={String(downloadCount)} enabled={animate} grouping={grouping} />
            </span>
          )}
          {activeCount > 0 && (
            <span className="queue-pill is-active num">
              <AnimatedMetricText text={String(activeCount)} enabled={animate} grouping={grouping} /> active
            </span>
          )}
          {queuedCount > 0 && (
            <span className="queue-pill num">
              <AnimatedMetricText text={String(queuedCount)} enabled={animate} grouping={grouping} /> queued
            </span>
          )}
          {pausedCount > 0 && (
            <span className="queue-pill num">
              <AnimatedMetricText text={String(pausedCount)} enabled={animate} grouping={grouping} /> paused
            </span>
          )}
        </div>
        <div className="queue-bytes num">
          <AnimatedMetricText text={pctText} enabled={animate} grouping={grouping} /> ·{" "}
          <AnimatedMetricText text={`${confirmedText} / ${totalText}`} enabled={animate} grouping={grouping} />{" "}
          <span className="remaining-muted">
            (<AnimatedMetricText text={remainingText} enabled={animate} grouping={grouping} /> left)
          </span>
        </div>
      </div>

      <div className="queue-progress-track" aria-hidden="true">
        <div
          className={`queue-progress-fill${activeCount > 0 ? " is-active" : ""}`}
          style={{ width: `${overallPct}%` }}
        />
      </div>

      <div className="queue-pipeline" aria-label="Queue pipeline">
        <button
          type="button"
          className={`queue-node is-head${headWorking ? " is-working" : ""}${selectedJobId === headJob.id ? " is-selected" : ""}`}
          title={`${headJob.originalName} (${headJob.state})`}
          onClick={() => onSelectJob(headJob.id)}
        >
          <span className="queue-node-label">
            {headWorking && <span className="queue-live-dot" aria-hidden="true" />}
            <span className="queue-node-name">
              {headJob.direction === "upload" ? "↑" : "↓"} {headJob.originalName}
            </span>
          </span>
          <span className="queue-node-sub num">
            <AnimatedMetricText text={headJob.percentText} enabled={animate} grouping={grouping} />
          </span>
          <span className="queue-node-bar" style={{ width: `${Math.min(100, Math.max(0, headJob.percentValue))}%` }} />
        </button>

        {tailJobs.length > 0 && (
          <>
            <span className={`queue-flow-arrow${headWorking ? " is-flowing" : ""}`} aria-hidden="true">
              ‹‹‹
            </span>
            <div className="queue-tail-list">
              {visibleTail.map((j, idx) => {
                const stateClass = ATTENTION_STATES.has(j.state)
                  ? " is-attention"
                  : j.state === "Queued"
                    ? " is-queued"
                    : " is-paused";
                const sizeText = formatSize(Number(j.totalBytes), prefs);
                return (
                  <button
                    key={j.id}
                    type="button"
                    className={`queue-node${stateClass}${selectedJobId === j.id ? " is-selected" : ""}`}
                    title={`${j.originalName} (${j.state})`}
                    onClick={() => onSelectJob(j.id)}
                  >
                    <span className="queue-node-name">
                      #{idx + 2} · {j.direction === "upload" ? "↑" : "↓"} {j.originalName}
                    </span>
                    <span className="queue-node-sub num">
                      <AnimatedMetricText text={sizeText} enabled={animate} grouping={grouping} />
                    </span>
                  </button>
                );
              })}
              {hiddenTail.length > 0 && (
                <span className="queue-tail-pill num">
                  +<AnimatedMetricText text={String(hiddenTail.length)} enabled={animate} grouping={grouping} /> more (
                  <AnimatedMetricText text={formatSize(hiddenRemaining, prefs)} enabled={animate} grouping={grouping} /> left)
                </span>
              )}
            </div>
          </>
        )}
      </div>
    </section>
  );
}
