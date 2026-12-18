package drive

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLargeVirtualOffsets(t *testing.T) {
	const total int64 = 300 << 30
	for _, start := range []int64{(4 << 30) + 17, total - 17} {
		t.Run(fmt.Sprint(start), func(t *testing.T) {
			data := make([]byte, 17)
			for i := range data {
				data[i] = byte((start + int64(i)) % 251)
			}
			end := start + int64(len(data)) - 1
			cr := fmt.Sprintf("bytes %d-%d/%d", start, end, total)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case "PUT":
					if r.Header.Get("Content-Range") != cr || r.ContentLength != 17 {
						t.Error("truncated upload range")
					}
					got, err := io.ReadAll(r.Body)
					if err != nil || !bytes.Equal(data, got) {
						t.Error("wrong payload")
					}
					if end+1 == total {
						fmt.Fprintf(w, `{"id":"f","size":"%d"}`, total)
						return
					}
					w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", end))
					w.WriteHeader(308)
				case "GET":
					if r.Header.Get("Range") != fmt.Sprintf("bytes=%d-%d", start, end) {
						t.Error("truncated download range")
					}
					w.Header().Set("Content-Range", cr)
					w.WriteHeader(206)
					if _, err := w.Write(data); err != nil {
						t.Error(err)
					}
				default:
					t.Error("unexpected method")
				}
			}))
			defer server.Close()
			c := NewClient(staticTokenSource("fixture"))
			c.BaseURL = server.URL
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			result, err := c.UploadChunk(ctx, server.URL, bytes.NewReader(data), start, 17, total)
			if err != nil || result.ConfirmedBytes != end+1 || result.Completed != (end+1 == total) {
				t.Fatalf("bad ACK %+v err=%v", result, err)
			}
			var got bytes.Buffer
			n, err := c.DownloadRange(ctx, "f", start, end, total, &got)
			if err != nil || n != 17 || !bytes.Equal(got.Bytes(), data) {
				t.Fatalf("bad GET n=%d err=%v", n, err)
			}
			t.Logf("PUT and GET %s confirmed=%d", cr, result.ConfirmedBytes)
		})
	}
}

func TestDownloadRejectsOversizedFullResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "abcde") }))
	defer srv.Close()
	c := NewClient(staticTokenSource("fixture"))
	c.BaseURL = srv.URL
	if _, err := c.DownloadRange(context.Background(), "f", 0, 3, 4, io.Discard); !errors.Is(err, ErrInvalidRange) {
		t.Errorf("accepted extra full-response bytes: %v", err)
	}
}
