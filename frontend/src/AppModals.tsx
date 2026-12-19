import { AnimatedMetricText } from "./AnimatedMetricText";
import type { JobView } from "./types";

const HASH_PHASE_LABELS: Record<string, string> = {
  fingerprint: "Fingerprinting source file",
  revalidate: "Revalidating source file",
  verify_upload: "Verifying uploaded source",
  verify_download: "Verifying downloaded file"
};

export function LocalActivity({
  job,
  animateNumbers = false,
  grouping = true
}: {
  job: JobView;
  animateNumbers?: boolean;
  grouping?: boolean;
}) {
  const upload = job.direction === "upload";
  const chunkTotal = job.chunkBytes ?? 0;
  const chunkPct = chunkTotal > 0 ? Math.min(100, (job.inFlightBytes / chunkTotal) * 100) : 0;
  const chunkLabel = job.chunkTotalText ? `${job.activityText} / ${job.chunkTotalText}` : job.activityText;
  return (
    <div className="local-activity">
      <div className="card-metrics-row">
        <span>
          Local activity · {upload ? "Request body read" : "Temporary file written"} (Chunk{" "}
          <AnimatedMetricText text={job.currentChunkText} enabled={animateNumbers} grouping={grouping} />)
        </span>
        <strong className="num" title={`${job.inFlightBytes} / ${chunkTotal} B`}>
          <AnimatedMetricText text={chunkLabel} enabled={animateNumbers} grouping={grouping} />
        </strong>
      </div>
      {chunkTotal > 0 && <progress aria-label="Current chunk activity" value={chunkPct} max={100} />}
      <small>
        {upload
          ? "Reads may be buffered before upload. Progress changes only after confirmation."
          : "Writes are committed only after flush and checkpoint."}
      </small>
    </div>
  );
}

export function HashProgressPanel({
  hash,
  animateNumbers = false,
  grouping = true
}: {
  hash: NonNullable<JobView["hash"]>;
  animateNumbers?: boolean;
  grouping?: boolean;
}) {
  const label = HASH_PHASE_LABELS[hash.phase] ?? "Hashing file";
  return (
    <div className="local-activity hash-progress">
      <span>{label}</span>
      <progress aria-label={label} value={hash.percentValue} max={100} />
      <div className="card-metrics-row">
        <span className="num">
          <AnimatedMetricText text={hash.percentText} enabled={animateNumbers} grouping={grouping} />
        </span>
        <span className="num" title={`${hash.processedBytes} / ${hash.totalBytes} B`}>
          <AnimatedMetricText text={hash.fractionText} enabled={animateNumbers} grouping={grouping} />
        </span>
        <span className="num">
          <AnimatedMetricText text={hash.speedText} enabled={animateNumbers} grouping={grouping} /> · ETA{" "}
          <AnimatedMetricText text={hash.etaText} enabled={animateNumbers} grouping={grouping} />
        </span>
      </div>
      <small>Local scan only — not a resumable transfer checkpoint.</small>
    </div>
  );
}
