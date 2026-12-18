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
  hash?: HashView;
  percentText: string;
  percentValue: number;
  fractionText: string;
  speedText: string;
  etaText: string;
  chunkSizeText: string;
  chunksText: string;
  currentChunkText: string;
  checkpointText: string;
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
  isFolder: boolean;
  isGoogleNative: boolean;
  isShortcut: boolean;
  unsupportedReason?: string;
}

export interface Preferences {
  unitSystem: "iec" | "si";
  speedUnit: "mib_s" | "mb_s" | "mbps";
  percentPrecision: number;
  bytePrecision: number;
  speedPrecision: number;
  localeGrouping: boolean;
  etaFormat: "hhmmss" | "compact";
  chunkSizeBytes: number;
  theme: "system" | "light" | "dark";
}
