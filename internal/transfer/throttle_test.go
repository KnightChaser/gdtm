package transfer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

func TestBandwidthLimiterUnlimited(t *testing.T) {
	l := NewBandwidthLimiter(0)
	n, err := l.Acquire(context.Background(), 64*1024)
	if err != nil || n != 64*1024 {
		t.Fatalf("Acquire() = (%d, %v), want (%d, nil)", n, err, 64*1024)
	}
}

func TestBandwidthLimiterThrottlesReadAndWrite(t *testing.T) {
	payload := bytes.Repeat([]byte("a"), 64*1024)
	limiter := NewBandwidthLimiter(128 * 1024) // 128 KiB/s -> 64 KiB takes ~500ms

	start := time.Now()
	var dst bytes.Buffer
	tr := newThrottledReader(context.Background(), bytes.NewReader(payload), limiter)
	if _, err := io.CopyBuffer(&dst, tr, make([]byte, 16*1024)); err != nil {
		t.Fatalf("throttled read failed: %v", err)
	}
	elapsed := time.Since(start)
	if dst.Len() != len(payload) {
		t.Fatalf("read len = %d, want %d", dst.Len(), len(payload))
	}
	if elapsed < 200*time.Millisecond {
		t.Fatalf("throttled read completed too fast: %v", elapsed)
	}

	// Test throttledWriter with a fresh limiter.
	wLimiter := NewBandwidthLimiter(128 * 1024)
	wStart := time.Now()
	dst.Reset()
	tw := newThrottledWriter(context.Background(), &dst, wLimiter)
	if _, err := tw.Write(payload); err != nil {
		t.Fatalf("throttled write failed: %v", err)
	}
	wElapsed := time.Since(wStart)
	if dst.Len() != len(payload) {
		t.Fatalf("write len = %d, want %d", dst.Len(), len(payload))
	}
	if wElapsed < 200*time.Millisecond {
		t.Fatalf("throttled write completed too fast: %v", wElapsed)
	}
}

func TestBandwidthLimiterContextCancel(t *testing.T) {
	limiter := NewBandwidthLimiter(4096) // 4 KiB/s
	ctx, cancel := context.WithCancel(context.Background())

	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	_, err := limiter.Acquire(ctx, 4096)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Acquire() error = %v, want context.Canceled", err)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("Acquire() took too long to cancel: %v", time.Since(start))
	}
}

func TestBandwidthLimiterLiveUpdateUnblocks(t *testing.T) {
	limiter := NewBandwidthLimiter(1024) // 1 KiB/s -> 4 KiB step would take ~4s
	done := make(chan error, 1)
	go func() {
		_, err := limiter.Acquire(context.Background(), 4096)
		done <- err
	}()

	time.Sleep(30 * time.Millisecond)
	limiter.SetLimit(0) // Switch to unlimited

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Acquire() after SetLimit(0) error = %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Acquire() did not unblock promptly after SetLimit(0)")
	}
}
