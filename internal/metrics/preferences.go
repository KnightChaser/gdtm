package metrics

import "errors"

const (
	MinChunkSizeBytes     int64 = 4 * 1024 * 1024
	MaxChunkSizeBytes     int64 = 256 * 1024 * 1024
	ChunkAlignmentBytes   int64 = 256 * 1024
	DefaultChunkSizeBytes int64 = 64 * 1024 * 1024
)

// UnitSystem selects IEC (1024-based) or SI (1000-based) byte units.
type UnitSystem string

const (
	UnitIEC UnitSystem = "iec"
	UnitSI  UnitSystem = "si"
)

// SpeedUnit selects how transfer throughput is displayed.
type SpeedUnit string

const (
	SpeedBs   SpeedUnit = "b_s"
	SpeedKiBs SpeedUnit = "kib_s"
	SpeedMiBs SpeedUnit = "mib_s"
	SpeedGiBs SpeedUnit = "gib_s"
	SpeedKBs  SpeedUnit = "kb_s"
	SpeedMBs  SpeedUnit = "mb_s"
	SpeedGBs  SpeedUnit = "gb_s"
	SpeedKbps SpeedUnit = "kbps"
	SpeedMbps SpeedUnit = "mbps"
	SpeedGbps SpeedUnit = "gbps"
)

// SizeUnit selects automatic or fixed byte-size display units.
type SizeUnit string

const (
	SizeAuto SizeUnit = "auto"
	SizeB    SizeUnit = "b"
	SizeKiB  SizeUnit = "kib"
	SizeMiB  SizeUnit = "mib"
	SizeGiB  SizeUnit = "gib"
	SizeKB   SizeUnit = "kb"
	SizeMB   SizeUnit = "mb"
	SizeGB   SizeUnit = "gb"
)

// Breadcrumb identifies a folder in the Drive navigation path.
type Breadcrumb struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

const (
	DefaultMaxConcurrentFiles = 4
	MinMaxConcurrentFiles     = 1
	MaxMaxConcurrentFiles     = 16

	DefaultParallelFileMaxMiB = 4
	MinParallelFileMaxMiB     = 1
	MaxParallelFileMaxMiB     = 64

	DefaultMaxRequestRetries = 3
	MinMaxRequestRetries     = 0
	MaxMaxRequestRetries     = 8

	DefaultRetryBaseSeconds = 1
	MinRetryBaseSeconds     = 1
	MaxRetryBaseSeconds     = 10

	DefaultRetryCapSeconds = 60
	MinRetryCapSeconds     = 1
	MaxRetryCapSeconds     = 300
)

// Preferences stores user display and transfer configuration (§3.3).
type Preferences struct {
	UnitSystem            UnitSystem   `json:"unitSystem"`
	SizeUnit              SizeUnit     `json:"sizeUnit"`
	SpeedUnit             SpeedUnit    `json:"speedUnit"`
	PercentPrecision      int          `json:"percentPrecision"` // 0..6, default 2
	BytePrecision         int          `json:"bytePrecision"`    // 0..4, default 2
	SpeedPrecision        int          `json:"speedPrecision"`   // 0..4, default 2
	LocaleGrouping        bool         `json:"localeGrouping"`
	ETAFormat             string       `json:"etaFormat"`      // "hhmmss" or "compact"
	ChunkSizeBytes        int64        `json:"chunkSizeBytes"` // default 64 MiB
	MaxConcurrentFiles    int          `json:"maxConcurrentFiles"`
	ParallelFileMaxMiB    int          `json:"parallelFileMaxMiB"`
	MaxRequestRetries     int          `json:"maxRequestRetries"`
	RetryBaseSeconds      int          `json:"retryBaseSeconds"`
	RetryCapSeconds       int          `json:"retryCapSeconds"`
	UploadLimitBPS        int64        `json:"uploadLimitBps,omitempty"`
	DownloadLimitBPS      int64        `json:"downloadLimitBps,omitempty"`
	UploadDestID          string       `json:"uploadDestId,omitempty"`
	UploadDestPath        string       `json:"uploadDestPath,omitempty"`
	UploadDestBreadcrumbs []Breadcrumb `json:"uploadDestBreadcrumbs,omitempty"`
	AnimateNumbers        bool         `json:"animateNumbers,omitempty"`
	BatchDownloadConflictPolicy string `json:"batchDownloadConflictPolicy,omitempty"`
	NotifyOnQueueComplete    bool `json:"notifyOnQueueComplete"`
	PlaySoundOnQueueComplete bool `json:"playSoundOnQueueComplete,omitempty"`
	Theme                 string       `json:"theme"` // "system", "light", "dark"
}

// DefaultPreferences returns the §3.3 default preferences.
func DefaultPreferences() Preferences {
	return Preferences{
		UnitSystem:       UnitIEC,
		SizeUnit:         SizeAuto,
		SpeedUnit:        SpeedMiBs,
		PercentPrecision: 2,
		BytePrecision:    2,
		SpeedPrecision:   2,
		LocaleGrouping:   true,
		ETAFormat:        "hhmmss",
		ChunkSizeBytes:   DefaultChunkSizeBytes,
		MaxConcurrentFiles:          DefaultMaxConcurrentFiles,
		ParallelFileMaxMiB:          DefaultParallelFileMaxMiB,
		MaxRequestRetries:           DefaultMaxRequestRetries,
		RetryBaseSeconds:            DefaultRetryBaseSeconds,
		RetryCapSeconds:             DefaultRetryCapSeconds,
		BatchDownloadConflictPolicy: "rename",
		NotifyOnQueueComplete:       true,
		PlaySoundOnQueueComplete:    false,
		Theme:            "system",
	}
}

// Validate checks bounds on precision and chunk size.
func (p Preferences) Validate() error {
	if p.PercentPrecision < 0 || p.PercentPrecision > 6 {
		return errors.New("percentPrecision must be between 0 and 6")
	}
	if p.BytePrecision < 0 || p.BytePrecision > 4 {
		return errors.New("bytePrecision must be between 0 and 4")
	}
	if p.SpeedPrecision < 0 || p.SpeedPrecision > 4 {
		return errors.New("speedPrecision must be between 0 and 4")
	}
	if p.ChunkSizeBytes < MinChunkSizeBytes || p.ChunkSizeBytes > MaxChunkSizeBytes || p.ChunkSizeBytes%ChunkAlignmentBytes != 0 {
		return errors.New("chunkSizeBytes must be between 4 MiB and 256 MiB and divisible by 256 KiB")
	}
	if p.UploadLimitBPS < 0 || p.DownloadLimitBPS < 0 {
		return errors.New("bandwidth limits must be >= 0")
	}
	if p.MaxConcurrentFiles < MinMaxConcurrentFiles || p.MaxConcurrentFiles > MaxMaxConcurrentFiles {
		return errors.New("maxConcurrentFiles must be between 1 and 16")
	}
	if p.ParallelFileMaxMiB < MinParallelFileMaxMiB || p.ParallelFileMaxMiB > MaxParallelFileMaxMiB {
		return errors.New("parallelFileMaxMiB must be between 1 and 64")
	}
	if p.MaxRequestRetries < MinMaxRequestRetries || p.MaxRequestRetries > MaxMaxRequestRetries {
		return errors.New("maxRequestRetries must be between 0 and 8")
	}
	if p.RetryBaseSeconds < MinRetryBaseSeconds || p.RetryBaseSeconds > MaxRetryBaseSeconds {
		return errors.New("retryBaseSeconds must be between 1 and 10")
	}
	if p.RetryCapSeconds < MinRetryCapSeconds || p.RetryCapSeconds > MaxRetryCapSeconds {
		return errors.New("retryCapSeconds must be between 1 and 300")
	}
	if p.RetryCapSeconds < p.RetryBaseSeconds {
		return errors.New("retryCapSeconds must be >= retryBaseSeconds")
	}
	switch p.BatchDownloadConflictPolicy {
	case "", "rename", "skip", "replace":
	default:
		return errors.New("batchDownloadConflictPolicy must be rename, skip, or replace")
	}
	return nil
}

// ParallelFileMaxBytes converts ParallelFileMaxMiB to bytes with checked bounds.
func (p Preferences) ParallelFileMaxBytes() int64 {
	mib := p.ParallelFileMaxMiB
	if mib < MinParallelFileMaxMiB || mib > MaxParallelFileMaxMiB {
		mib = DefaultParallelFileMaxMiB
	}
	return int64(mib) << 20
}
