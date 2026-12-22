export interface AppInfo {
  name: string;
  version: string;
  status: string;
}

export interface UpdateCheckResult {
  currentVersion: string;
  latestVersion: string;
  hasUpdate: boolean;
  releaseUrl: string;
  checkedAt: string;
}

export interface LifetimeStats {
  uploadedBytes: number;
  downloadedBytes: number;
  uploadedFiles: number;
  downloadedFiles: number;
  totalFiles: number;
  uploadedText: string;
  downloadedText: string;
}

export interface DownloadConflict {
  exists: boolean;
  targetPath: string;
  suggestedName?: string;
  approvalToken?: string;
}

export interface BatchDownloadItem {
  remoteFileId: string;
  name?: string;
  approvalToken?: string;
  batchId?: string;
}

export interface BatchReplacePrep {
  batchId: string;
  items: BatchDownloadItem[];
}

export interface BatchDownloadOutcome {
  remoteFileId: string;
  name?: string;
  status: "admitted" | "skipped" | "rejected" | "unattempted" | string;
  jobId?: string;
  error?: string;
}

export interface BatchDownloadResult {
  jobs: JobView[];
  outcomes: BatchDownloadOutcome[];
  selected: number;
  admitted: number;
  skipped: number;
  rejected: number;
  unattempted: number;
}

export interface AuthStatus {
  connected: boolean;
  accountId?: string;
  displayEmail?: string;
}

export interface TransferSnapshot {
  readonly job?: Readonly<JobView>;
}

export interface HashView {
  phase: string;
  processedBytes: string;
  totalBytes: string;
  percentText: string;
  percentValue: number;
  fractionText: string;
  speedText: string;
  etaText: string;
}

export interface JobView {
  revision: number;
  accountResolved?: boolean;
  canPause?: boolean;
  canResume?: boolean;
  canRetry?: boolean;
  canRestart?: boolean;
  canAcceptUnverified?: boolean;
  sessionWarning?: string;
  id: string;
  direction: "upload" | "download" | string;
  originalName: string;
  localPath: string;
  remoteParentId?: string;
  remoteFileId?: string;
  state: string;
  totalBytes: string;
  confirmedBytes: string;
  inFlightBytes: number;
  activityText: string;
  chunkBytes?: number;
  chunkTotalText?: string;
  hash?: HashView;
  percentText: string;
  percentValue: number;
  fractionText: string;
  remainingText?: string;
  speedText: string;
  speedLimitText?: string;
  avgSpeedText?: string;
  speedBps?: number;
  etaText: string;
  etaSeconds?: number;
  elapsedText?: string;
  finishAtText?: string;
  chunkSizeText: string;
  chunksText: string;
  currentChunkText: string;
  checkpointText: string;
  createdAtText?: string;
  updatedAtText?: string;
  updatedAtUnix?: number;
  sourceChecksum?: string;
  remoteChecksum?: string;
  retryCount: number;
  errorCategory?: string;
  sanitizedError?: string;
  verificationLevel?: string;
  verificationResult?: string;
}

export interface RemoteEntry {
  id: string;
  name: string;
  mimeType: string;
  size: number;
  modifiedTime: string;
  canDownload: boolean;
  canAddChildren?: boolean;
  canRename?: boolean;
  canTrash?: boolean;
  isFolder: boolean;
  isGoogleNative: boolean;
  isShortcut: boolean;
  hasThumbnail?: boolean;
  unsupportedReason?: string;
}

export interface DriveThumbnail {
  dataUrl: string;
  mimeType: string;
}

export type SpeedUnit =
  | "b_s"
  | "kib_s"
  | "mib_s"
  | "gib_s"
  | "kb_s"
  | "mb_s"
  | "gb_s"
  | "kbps"
  | "mbps"
  | "gbps";

export interface Preferences {
  unitSystem: "iec" | "si";
  sizeUnit?: "auto" | "b" | "kib" | "mib" | "gib" | "kb" | "mb" | "gb";
  speedUnit: SpeedUnit;
  percentPrecision: number;
  bytePrecision: number;
  speedPrecision: number;
  localeGrouping: boolean;
  etaFormat: "hhmmss" | "compact";
  chunkSizeBytes: number;
  maxConcurrentFiles?: number;
  parallelFileMaxMiB?: number;
  maxRequestRetries?: number;
  retryBaseSeconds?: number;
  retryCapSeconds?: number;
  uploadLimitBps?: number;
  downloadLimitBps?: number;
  uploadDestId?: string;
  uploadDestPath?: string;
  uploadDestBreadcrumbs?: Array<{ id: string; name: string }>;
  animateNumbers?: boolean;
  batchDownloadConflictPolicy?: "rename" | "skip" | "replace";
  notifyOnQueueComplete?: boolean;
  playSoundOnQueueComplete?: boolean;
  theme: "system" | "light" | "dark";
}
