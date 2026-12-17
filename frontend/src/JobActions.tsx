import type { JobView } from "./types";

export type JobCommand = "Pause" | "Restart upload" | "Accept unverified" | "Resume" | "Cancel" | "Remove";

const runningStates = new Set(["Preparing", "Transferring", "RetryWaiting", "Verifying"]);
const transitionStates = new Set(["Pausing", "Cancelling"]);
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
  const canResume = job.state !== "ActionRequired" || Boolean(job.accountResolved);

  function button(command: JobCommand, allowed = true) {
    return (
      <button type="button" disabled={busy || !allowed} onClick={() => onCommand(job, command)}>
        {command}
      </button>
    );
  }

  return (
    <>
      {location === "card" && (needsResume ? button("Resume", canResume) : button("Pause", canPause(job)))}
      {job.direction === "upload" && job.state === "ActionRequired" &&
        job.errorCategory === "session_expired" && button("Restart upload")}
      {job.state === "ActionRequired" && job.errorCategory === "checksum_missing" &&
        job.verificationResult === "no_remote_checksum" && button("Accept unverified")}
      {location !== "history" && button("Cancel")}
      {button("Remove")}
    </>
  );
}
