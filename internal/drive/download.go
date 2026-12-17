package drive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

var (
	// ErrUnexpectedFullResponse is returned when Drive responds 200 OK to a nonzero-offset Range request.
	ErrUnexpectedFullResponse = errors.New("server ignored Range header and returned 200 OK")
	// ErrRangeNotSatisfiable is returned when Drive responds 416 Range Not Satisfiable.
	ErrRangeNotSatisfiable = errors.New("range not satisfiable (416)")
	// ErrShortRead is returned when the response body is shorter than the validated Content-Range.
	ErrShortRead = errors.New("short read from drive download")
)

// ParseContentRange parses a 206 Content-Range header ("bytes start-end/total").
func ParseContentRange(hdr string) (start, end, total int64, err error) {
	hdr = strings.TrimSpace(hdr)
	const prefix = "bytes "
	if !strings.HasPrefix(hdr, prefix) || strings.Contains(hdr, "+") {
		return 0, 0, 0, fmt.Errorf("%w: %q", ErrInvalidRange, hdr)
	}
	rest := strings.TrimPrefix(hdr, prefix)
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		return 0, 0, 0, fmt.Errorf("%w: %q", ErrInvalidRange, hdr)
	}
	rangePart := rest[:slash]
	totalPart := rest[slash+1:]

	total, err = strconv.ParseInt(totalPart, 10, 64)
	if err != nil || total <= 0 {
		return 0, 0, 0, fmt.Errorf("%w: %q", ErrInvalidRange, hdr)
	}
	dash := strings.IndexByte(rangePart, '-')
	if dash < 0 {
		return 0, 0, 0, fmt.Errorf("%w: %q", ErrInvalidRange, hdr)
	}
	start, err = strconv.ParseInt(rangePart[:dash], 10, 64)
	if err != nil || start < 0 {
		return 0, 0, 0, fmt.Errorf("%w: %q", ErrInvalidRange, hdr)
	}
	end, err = strconv.ParseInt(rangePart[dash+1:], 10, 64)
	if err != nil || end < start || end >= total {
		return 0, 0, 0, fmt.Errorf("%w: %q", ErrInvalidRange, hdr)
	}
	return start, end, total, nil
}

// DownloadRange fetches bytes [start, end] of fileID using identity encoding and strict 206 validation.
func (c *Client) DownloadRange(ctx context.Context, fileID string, start, end, expectedTotal int64, w io.Writer) (int64, error) {
	if fileID == "" {
		return 0, errors.New("fileID must not be empty")
	}
	if start < 0 || end < start || (expectedTotal > 0 && end >= expectedTotal) {
		return 0, fmt.Errorf("%w: start=%d end=%d total=%d", ErrInvalidRange, start, end, expectedTotal)
	}
	tok, err := c.TokenSource.AccessToken(ctx)
	if err != nil {
		return 0, err
	}

	u := strings.TrimRight(c.BaseURL, "/") + "/files/" + url.PathEscape(fileID) + "?alt=media"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))

	resp, err := c.payload(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusPartialContent: // 206
		if len(resp.Header.Values("Content-Range")) != 1 {
			return 0, ErrInvalidRange
		}
		gotStart, gotEnd, gotTotal, err := ParseContentRange(resp.Header.Get("Content-Range"))
		if err != nil {
			return 0, err
		}
		if gotStart != start || gotEnd > end || (expectedTotal > 0 && gotTotal != expectedTotal) {
			return 0, fmt.Errorf("%w: got %d-%d/%d, want %d-%d/%d",
				ErrInvalidRange, gotStart, gotEnd, gotTotal, start, end, expectedTotal)
		}
		return copyExactResponse(w, resp, gotEnd-gotStart+1)

	case http.StatusOK:
		if start > 0 {
			return 0, ErrUnexpectedFullResponse
		}
		if expectedTotal <= 0 {
			return 0, ErrUnexpectedFullResponse
		}
		return copyExactResponse(w, resp, expectedTotal)

	case http.StatusRequestedRangeNotSatisfiable: // 416
		return 0, ErrRangeNotSatisfiable

	default:
		return 0, responseError(resp)
	}
}

// Copy at most the declared range. For an unknown length, check the
// framing boundary without ever writing an extra byte to the partial file.
func copyExactResponse(dst io.Writer, resp *http.Response, want int64) (int64, error) {
	if resp.ContentLength > want {
		return 0, ErrInvalidRange
	}
	n, err := io.Copy(dst, io.LimitReader(resp.Body, want))
	if err != nil {
		return n, err
	}
	if n != want {
		return n, fmt.Errorf("%w: got %d of %d bytes", ErrShortRead, n, want)
	}
	if resp.ContentLength < 0 {
		var extra [1]byte
		if _, err := io.ReadFull(resp.Body, extra[:]); err == nil {
			return n, ErrInvalidRange
		} else if !errors.Is(err, io.EOF) {
			return n, err
		}
	}
	return n, nil
}
