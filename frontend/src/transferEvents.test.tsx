import { StrictMode } from "react";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { App } from "./App";
import { defaultBackend } from "./api";
import type { JobView } from "./types";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

function job(revision: number, changes: Partial<JobView> = {}) {
  return {
    id: "a", revision, direction: "upload", originalName: "data.bin",
    localPath: "data.bin", state: "Transferring", totalBytes: "100",
    inFlightBytes: 0, activityText: "0 B",
    confirmedBytes: "0", percentText: "0%", percentValue: 0,
    fractionText: "0 / 100 B", speedText: "—", etaText: "—",
    chunkSizeText: "10 B", chunksText: "0 / 10", currentChunkText: "1",
    checkpointText: "—", retryCount: 0, ...changes
  };
}

type Snapshot = { job: ReturnType<typeof job> };

function bridge(initial: JobView[] = []) {
  const listeners = new Set<(event: Snapshot) => void>();
  const subscribe = vi.fn((name: string, callback: (event: Snapshot) => void, limit: number) => {
    expect(name).toBe("transfer:snapshot");
    expect(limit).toBe(-1);
    listeners.add(callback);
    return () => listeners.delete(callback);
  });
  vi.stubGlobal("runtime", { EventsOnMultiple: subscribe });
  const api = {
    ...defaultBackend,
    listJobs: vi.fn(async () => initial),
    getPreferences: vi.fn(defaultBackend.getPreferences),
    getAuthStatus: vi.fn(async () => ({ connected: true, accountId: "owner" })),
    pauseJob: vi.fn(async (_id: string) => {})
  };
  function send(update: Snapshot["job"]) {
    act(() => listeners.forEach(listener => listener({ job: update })));
  }
  return { api, send, listeners, subscribe };
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>(done => { resolve = done; });
  return { promise, resolve };
}

const card = () => within(screen.getByLabelText("Active transfer"));
const halfway = job(3, {
  confirmedBytes: "50", percentValue: 50, percentText: "50%",
  fractionText: "50 / 100 B", checkpointText: "12:34:56"
});

it("subscribes once in StrictMode and moves an unsolicited completion into history", async () => {
  const { api, send, listeners, subscribe } = bridge([job(1)]);
  const view = render(<StrictMode><App api={api} /></StrictMode>);
  await screen.findByLabelText("Active transfer");
  expect(subscribe).toHaveBeenCalledTimes(2);
  expect(listeners.size).toBe(1);
  send(halfway);
  expect(card().getByText("50%")).toBeTruthy();
  expect(card().getByText("12:34:56")).toBeTruthy();
  send(job(4, { state: "Completed", confirmedBytes: "100" }));
  send(halfway);
  expect(screen.queryByLabelText("Active transfer")).toBeNull();
  fireEvent.click(screen.getByText("History"));
  expect(screen.getByText("Completed", { selector: "span" })).toBeTruthy();
  view.unmount();
  expect(listeners.size).toBe(0);
});

it("merges a delayed initial list and prioritizes the actual worker over paused rows", async () => {
  const { api, send } = bridge();
  const pending = deferred<JobView[]>();
  api.listJobs.mockReturnValueOnce(pending.promise);
  render(<App api={api} />);
  send(halfway);
  await act(async () => pending.resolve([
    job(1, { id: "b", originalName: "old.bin", state: "Paused" }), job(1)
  ]));
  expect(screen.getByText("old.bin")).toBeTruthy();
  expect(card().getByText("50%")).toBeTruthy();
  send(job(5, { percentText: "30%", confirmedBytes: "30", percentValue: 30 }));
  send(halfway);
  expect(card().getByText("30%")).toBeTruthy();
});

it("keeps a draft across snapshots and reconciles missed changes on reconnect", async () => {
  const { api, send } = bridge([job(1)]);
  render(<App api={api} />);
  await screen.findByLabelText("Active transfer");
  fireEvent.click(screen.getByText("Settings"));
  const units = screen.getByLabelText("Unit system") as HTMLSelectElement;
  fireEvent.change(units, { target: { value: "si" } });
  send(halfway);
  expect(api.listJobs).toHaveBeenCalledTimes(1);
  api.listJobs.mockResolvedValue([job(6, { state: "Paused" })]);
  fireEvent(window, new Event("online"));
  await waitFor(() => expect(api.listJobs).toHaveBeenCalledTimes(2));
  expect(api.getPreferences).toHaveBeenCalledTimes(1);
  expect(units.value).toBe("si");
  fireEvent.click(screen.getByText("Transfers"));
  expect(card().getByText("Paused")).toBeTruthy();
});

it("disables commands while pausing and only allows resume after acknowledgement", async () => {
  const { api, send } = bridge([job(1)]);
  const pending = deferred<void>();
  api.pauseJob.mockReturnValueOnce(pending.promise);
  render(<App api={api} />);
  await screen.findByLabelText("Active transfer");
  fireEvent.click(card().getByText("Pause"));
  send(job(2, { state: "Pausing" }));
  expect(card().getByText("Pausing")).toBeTruthy();
  expect((card().getByText("Cancel") as HTMLButtonElement).disabled).toBe(true);
  expect(screen.queryByText("Resume")).toBeNull();
  send(job(3, { state: "Paused" }));
  await act(async () => pending.resolve());
  expect((card().getByText("Resume") as HTMLButtonElement).disabled).toBe(false);
  send(job(4, { state: "ActionRequired", errorCategory: "session_expired", sanitizedError: "Session expired" }));
  expect((card().getByText("Resume") as HTMLButtonElement).disabled).toBe(true);
  expect(card().getByText("Session expired")).toBeTruthy();
});

it("surfaces a safe failure and releases pending controls", async () => {
  const { api } = bridge([job(1)]);
  api.pauseJob.mockRejectedValueOnce(new Error("private-value"));
  render(<App api={api} />);
  await screen.findByLabelText("Active transfer");
  fireEvent.click(card().getByText("Pause"));
  const alert = await screen.findByRole("alert");
  expect(alert.textContent).not.toContain("private-value");
  expect(alert.textContent).toMatch(/pause/i);
  expect((card().getByText("Pause") as HTMLButtonElement).disabled).toBe(false);
});

it("ignores late events after removal and stale lists after reconnect", async () => {
  const { api, send } = bridge([job(1)]);
  const stale = deferred<JobView[]>();
  api.listJobs.mockReturnValueOnce(stale.promise).mockResolvedValueOnce([halfway]);
  const removeJob = vi.fn().mockResolvedValue(undefined);
  vi.spyOn(window, "confirm").mockReturnValue(true);
  render(<App api={{ ...api, removeJob }} />);
  fireEvent(window, new Event("online"));
  await screen.findByLabelText("Active transfer");
  await act(async () => stale.resolve([job(1)]));
  expect(card().getByText("50%")).toBeTruthy();

  api.listJobs.mockResolvedValue([]);
  fireEvent.click(card().getByText("Remove"));
  await screen.findByText("No active transfers queued.");
  expect(removeJob).toHaveBeenCalledWith("a");
  send(job(4, { state: "Cancelled" }));
  fireEvent.click(screen.getByText("History"));
  expect(screen.queryByText("data.bin")).toBeNull();
});

it("applies unsolicited jobs missing from the initial list and gates account recovery", async () => {
  const { api, send } = bridge();
  const pending = deferred<JobView[]>();
  api.listJobs.mockReturnValueOnce(pending.promise);
  render(<App api={api} />);
  const mismatch = { state: "ActionRequired", errorCategory: "account_mismatch" };
  send(job(2, mismatch));
  await act(async () => pending.resolve([]));
  expect((card().getByText("Resume") as HTMLButtonElement).disabled).toBe(true);
  send(job(3, { ...mismatch, accountResolved: true }));
  expect((card().getByText("Resume") as HTMLButtonElement).disabled).toBe(false);
});

it("separates local activity from saved bytes and clears it while verifying", async () => {
  const { api, send } = bridge([job(1)]);
  render(<App api={api} />);
  await screen.findByLabelText("Active transfer");
  const reading = { ...job(2), inFlightBytes: 80, activityText: "80 B" };
  send(reading);
  expect(card().getByText(/Local activity/i)).toBeTruthy();
  expect(card().getByText("80 B")).toBeTruthy();
  expect(card().getByText("0 / 100 B")).toBeTruthy();
  expect((card().getByRole("progressbar", { name: "Confirmed progress" }) as HTMLProgressElement).value).toBe(0);
  expect(card().getByText(/Reads may be buffered/i)).toBeTruthy();
  send(job(3, { state: "Verifying", confirmedBytes: "100", percentText: "99.99%", percentValue: 99.99 }));
  expect(card().queryByText("80 B")).toBeNull();
  expect(card().getByText("Verifying")).toBeTruthy();
  expect(card().getByText("99.99%")).toBeTruthy();
  send(job(4, { state: "Completed", confirmedBytes: "100" }));
  fireEvent.click(screen.getByText("History"));
  expect(screen.getByText("Not verified")).toBeTruthy();
});

it("requires explicit confirmation to restart an expired session", async () => {
  const { api } = bridge([job(1, { state: "ActionRequired", errorCategory: "session_expired" })]);
  const restartExpiredUpload = vi.fn().mockResolvedValue(undefined);
  const adapter = { ...api, restartExpiredUpload };
  const confirm = vi.spyOn(window, "confirm").mockReturnValueOnce(false).mockReturnValueOnce(true);
  render(<App api={adapter} />);
  await screen.findByLabelText("Active transfer");
  const restart = card().getByText("Restart upload");
  fireEvent.click(restart);
  expect(confirm).toHaveBeenCalledTimes(1);
  expect(restartExpiredUpload).not.toHaveBeenCalled();
  fireEvent.click(restart);
  await waitFor(() => expect(restartExpiredUpload).toHaveBeenCalledWith("a"));
  expect(restartExpiredUpload).toHaveBeenCalledTimes(1);
});

it("requires acknowledgment for uploads without a checksum", async () => {
  const { api } = bridge([job(1, { state: "ActionRequired", errorCategory: "checksum_missing", verificationResult: "no_remote_checksum" })]);
  const acknowledgeUnverified = vi.fn().mockResolvedValue(undefined);
  vi.spyOn(window, "confirm").mockReturnValueOnce(false).mockReturnValueOnce(true);
  render(<App api={{ ...api, acknowledgeUnverified }} />);
  await screen.findByLabelText("Active transfer");
  const button = card().getByText("Accept unverified");
  fireEvent.click(button);
  expect(acknowledgeUnverified).not.toHaveBeenCalled();
  fireEvent.click(button);
  await waitFor(() => expect(acknowledgeUnverified).toHaveBeenCalledWith("a"));
});

it("keeps removed jobs out of subsequent stale refreshes", async () => {
  const { api, send } = bridge([job(1)]);
  const removeJob = vi.fn().mockResolvedValue(undefined);
  vi.spyOn(window, "confirm").mockReturnValue(true);
  render(<App api={{ ...api, removeJob }} />);
  await screen.findByLabelText("Active transfer");
  await act(async () => fireEvent.click(card().getByText("Remove")));
  expect(removeJob).toHaveBeenCalledWith("a");
  await waitFor(() => expect(api.listJobs.mock.calls.length).toBeGreaterThan(1));
  send(job(10, { state: "Completed" }));
  expect(screen.queryByLabelText("Active transfer")).toBeNull();
  fireEvent.click(screen.getByText("History"));
  expect(screen.queryByText("data.bin")).toBeNull();
});

it.each(["auth_required", "permission", "quota"])("allows explicit retry for %s without claiming account recovery", async (errorCategory) => {
  const { api } = bridge([job(1, { state: "ActionRequired", errorCategory, accountResolved: false })]);
  api.resumeJob = vi.fn().mockResolvedValue(undefined);
  render(<App api={api} />);
  await screen.findByLabelText("Active transfer");
  expect(api.resumeJob).not.toHaveBeenCalled();
  fireEvent.click(card().getByText("Retry"));
  expect(api.resumeJob).toHaveBeenCalledWith("a");
});

it.each(["source_changed", "checksum_mismatch", "session_expired"])("keeps unrelated %s resume blocked", async (errorCategory) => {
  const { api } = bridge([job(1, { state: "ActionRequired", errorCategory, accountResolved: true })]);
  api.resumeJob = vi.fn().mockResolvedValue(undefined);
  render(<App api={api} />);
  await screen.findByLabelText("Active transfer");
  expect((card().getByText("Resume") as HTMLButtonElement).disabled).toBe(true);
  expect(api.resumeJob).not.toHaveBeenCalled();
});

  it("displays hashing phase progress without user interaction", async () => {
    let emit: ((event: { job?: JobView }) => void) | undefined;
    const api = {
      ...defaultBackend,
      getAuthStatus: vi.fn().mockResolvedValue({ connected: true, displayEmail: "u@example.com" }),
      subscribeTransfers: vi.fn((fn) => {
        emit = fn;
        return () => {};
      }),
      listJobs: vi.fn().mockResolvedValue([])
    };

    render(<App api={api} />);
    await waitFor(() => expect(emit).toBeDefined());

    emit?.({
      job: job(2, {
        id: "h1",
        state: "Preparing",
        confirmedBytes: "0",
        fractionText: "0 / 100 B",
        hash: {
          phase: "fingerprint",
          processedBytes: "50",
          totalBytes: "100",
          percentText: "50.00%",
          percentValue: 50,
          fractionText: "50 / 100 B",
          speedText: "10.00 MiB/s",
          etaText: "00:00:05"
        }
      })
    });

    await waitFor(() => expect(screen.getByText("Fingerprinting source file")).toBeTruthy());
    expect(screen.getByText("50 / 100 B")).toBeTruthy();
    expect(screen.getByText("10.00 MiB/s · ETA 00:00:05")).toBeTruthy();
  });
