import type { JobView } from "./types";

export type JobCommand = "Pause" | "Restart upload" | "Accept unverified" | "Resume" | "Cancel" | "Remove";

const runningStates = new Set(["Preparing", "Transferring", "RetryWaiting", "Verifying"]);
const transitionStates = new Set(["Pausing", "Cancelling"]);
const retryCategories = new Set(["auth_required", "permission", "quota"]);
const resumeStates = new Set(["Paused", "FailedRecoverable", "ActionRequired"]);

function canPause(job: JobView) {
  return job.state === "Queued" || runningStates.has(job.state);
}

export function displayState(job: JobView, pending?: JobCommand) {
  return pending === "Pause" && canPause(job) ? "Pausing" : job.state;
}

export function primaryTransfer(active: JobView[]) {
  const worker = active.find(job => runningStates.has(job.state) || transitionStates.has(job.state));
  return worker
    ?? active.find(job => job.state === "Queued")
    ?? active[0];
}

interface Props {
  job: JobView;
  pending?: JobCommand;
  onCommand: (job: JobView, command: JobCommand) => void;
  location: "card" | "queue" | "history";
}

export function JobActions({ job, pending, onCommand, location }: Props) {
  const busy = Boolean(pending) || transitionStates.has(job.state);
  const needsResume = resumeStates.has(job.state);
  const needsRetry = job.canRetry ?? (job.state === "ActionRequired" && retryCategories.has(job.errorCategory ?? ""));
  const canResume = job.canResume ?? (job.state !== "ActionRequired" || needsRetry
    || (job.errorCategory === "account_mismatch" && Boolean(job.accountResolved)));
  const allowPause = job.canPause ?? canPause(job);
  const allowRestart = job.canRestart ?? (job.state === "ActionRequired" &&
    ((job.direction === "upload" && job.errorCategory === "session_expired") ||
      (job.direction === "download" && job.errorCategory === "local_corrupt")));
  const allowAccept = job.canAcceptUnverified ?? (job.state === "ActionRequired" && job.errorCategory === "checksum_missing" && job.verificationResult === "no_remote_checksum");

  function button(command: JobCommand, allowed = true, label: string = command, variant = "") {
    return (
      <button type="button" className={variant || undefined} disabled={busy || !allowed} onClick={() => onCommand(job, command)}>
        {label}
      </button>
    );
  }

  return (
    <>
      {location === "card" && (needsResume ? button("Resume", canResume, needsRetry ? "Retry" : "Resume", "btn-primary") : button("Pause", allowPause))}
      {allowRestart && button("Restart upload", true, job.direction === "download" ? "Restart download" : "Restart upload", "btn-primary")}
      {allowAccept && button("Accept unverified", true, "Accept unverified", "btn-primary")}
      {location !== "history" && button("Cancel")}
      {button("Remove", true, "Remove", "btn-danger")}
    </>
  );
}
