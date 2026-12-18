package integrity

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// ErrChecksumMismatch is returned when local and remote content hashes disagree.
var ErrChecksumMismatch = errors.New("content checksum mismatch")

const hashReadBufferSize = 4 * 1024 * 1024 // 4 MiB read buffer to reduce syscall overhead on large files

// VerificationOutcome describes how content was verified.
type VerificationOutcome struct {
	Level  string // "sha256", "md5", or "size_only"
	Result string
}

// StreamingVerifier computes streaming checksums with bounded memory.
type StreamingVerifier struct{}

// NewStreamingVerifier returns a new StreamingVerifier.
func NewStreamingVerifier() *StreamingVerifier {
	return &StreamingVerifier{}
}

// SHA256 computes the lowercase hex SHA-256 digest of r, honoring ctx cancellation.
func (v *StreamingVerifier) SHA256(ctx context.Context, r io.Reader) (string, error) {
	h := sha256.New()
	buf := make([]byte, hashReadBufferSize)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := r.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// HashFile computes both SHA-256 and MD5 in a single streaming pass over path.
func (v *StreamingVerifier) HashFile(ctx context.Context, path string) (sha256Hex, md5Hex string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	return v.HashReader(ctx, f)
}

// HashReader computes both digests in one bounded pass.
func (v *StreamingVerifier) HashReader(ctx context.Context, f io.Reader) (sha256Hex, md5Hex string, err error) {
	h256 := sha256.New()
	hMD5 := md5.New()
	mw := io.MultiWriter(h256, hMD5)
	buf := make([]byte, hashReadBufferSize)

	for {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		n, readErr := f.Read(buf)
		if n > 0 {
			_, _ = mw.Write(buf[:n])
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return "", "", readErr
		}
	}
	return hex.EncodeToString(h256.Sum(nil)), hex.EncodeToString(hMD5.Sum(nil)), nil
}

// VerifyContent compares local hashes against the strongest available remote checksum (SHA-256 > MD5 > size-only).
func VerifyContent(localSHA256, localMD5, remoteSHA256, remoteMD5 string) (VerificationOutcome, error) {
	if remoteSHA256 != "" {
		if !strings.EqualFold(localSHA256, remoteSHA256) {
			return VerificationOutcome{Level: "sha256", Result: "mismatch"}, fmt.Errorf("%w: sha256 local=%s remote=%s", ErrChecksumMismatch, localSHA256, remoteSHA256)
		}
		return VerificationOutcome{Level: "sha256", Result: "matched"}, nil
	}
	if remoteMD5 != "" {
		if !strings.EqualFold(localMD5, remoteMD5) {
			return VerificationOutcome{Level: "md5", Result: "mismatch"}, fmt.Errorf("%w: md5 local=%s remote=%s", ErrChecksumMismatch, localMD5, remoteMD5)
		}
		return VerificationOutcome{Level: "md5", Result: "matched"}, nil
	}
	return VerificationOutcome{Level: "size_only", Result: "no_remote_checksum"}, nil
}
