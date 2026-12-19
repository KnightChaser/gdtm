import { describe, expect, it } from "vitest";
import { filterAndSortHistory } from "./historyFilter";
import type { JobView } from "./types";

function makeJob(overrides: Partial<JobView>): JobView {
  return {
    revision: 1,
    id: "j1",
    direction: "upload",
    originalName: "file.bin",
    localPath: "C:\\Data\\file.bin",
    state: "Completed",
    totalBytes: "100",
    confirmedBytes: "100",
    inFlightBytes: 0,
    activityText: "0 B",
    percentText: "100%",
    percentValue: 100,
    fractionText: "100 / 100 B",
    speedText: "—",
    etaText: "—",
    chunkSizeText: "4 MiB",
    chunksText: "1 / 1",
    currentChunkText: "1",
    checkpointText: "12:00:00",
    createdAtText: "2026-12-19 10:00:00",
    updatedAtText: "2026-12-19 12:00:00",
    updatedAtUnix: 1000,
    retryCount: 0,
    ...overrides
  };
}

describe("filterAndSortHistory", () => {
  const jobs = [
    makeJob({ id: "1", originalName: "가나다.zip", direction: "upload", state: "Completed", totalBytes: "300", updatedAtUnix: 100, sourceChecksum: "abc123deadbeef" }),
    makeJob({ id: "2", originalName: "alpha2.png", direction: "download", state: "Cancelled", totalBytes: "100", updatedAtUnix: 300, localPath: "D:\\Pictures\\alpha2.png", sanitizedError: "network timeout" }),
    makeJob({ id: "3", originalName: "alpha10.png", direction: "download", state: "Completed", totalBytes: "200", updatedAtUnix: 200, remoteChecksum: "cafe9999" })
  ];

  it("searches across name, path, checksums, and error", () => {
    expect(filterAndSortHistory(jobs, { query: "deadbeef", direction: "all", status: "all", sort: "newest" }).map((j) => j.id)).toEqual(["1"]);
    expect(filterAndSortHistory(jobs, { query: "pictures", direction: "all", status: "all", sort: "newest" }).map((j) => j.id)).toEqual(["2"]);
    expect(filterAndSortHistory(jobs, { query: "timeout", direction: "all", status: "all", sort: "newest" }).map((j) => j.id)).toEqual(["2"]);
    expect(filterAndSortHistory(jobs, { query: "cafe9999", direction: "all", status: "all", sort: "newest" }).map((j) => j.id)).toEqual(["3"]);
  });

  it("filters by direction and status", () => {
    expect(filterAndSortHistory(jobs, { query: "", direction: "download", status: "Completed", sort: "newest" }).map((j) => j.id)).toEqual(["3"]);
  });

  it("sorts by time, size, and full Unicode with natural numbers", () => {
    expect(filterAndSortHistory(jobs, { query: "", direction: "all", status: "all", sort: "newest" }).map((j) => j.id)).toEqual(["2", "3", "1"]);
    expect(filterAndSortHistory(jobs, { query: "", direction: "all", status: "all", sort: "oldest" }).map((j) => j.id)).toEqual(["1", "3", "2"]);
    expect(filterAndSortHistory(jobs, { query: "", direction: "all", status: "all", sort: "largest" }).map((j) => j.id)).toEqual(["1", "3", "2"]);
    expect(filterAndSortHistory(jobs, { query: "", direction: "all", status: "all", sort: "smallest" }).map((j) => j.id)).toEqual(["2", "3", "1"]);
    expect(filterAndSortHistory(jobs, { query: "", direction: "all", status: "all", sort: "name_asc" }).map((j) => j.id)).toEqual(["2", "3", "1"]);
    expect(filterAndSortHistory(jobs, { query: "", direction: "all", status: "all", sort: "name_desc" }).map((j) => j.id)).toEqual(["1", "3", "2"]);
  });
});
