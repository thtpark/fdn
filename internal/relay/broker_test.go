package relay

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"
)

func TestBufferedConnPairNonBlockingDeadlinesAndEOFDrain(t *testing.T) {
	left, right := newBufferedConnPair(64 << 10)
	defer left.Close()
	defer right.Close()

	payload := bytes.Repeat([]byte{1, 2, 3, 4, 5, 6}, 4000)
	done := make(chan error, 1)
	go func() {
		n, err := left.Write(payload)
		if err == nil && n != len(payload) {
			err = io.ErrShortWrite
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("buffered relay pipe blocked a sub-capacity write on a waiting reader")
	}

	got := make([]byte, len(payload))
	if _, err := io.ReadFull(right, got); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("buffered relay pipe corrupted payload: %v", err)
	}

	if err := right.SetReadDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := right.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("expected read deadline exceeded, got %v", err)
	}
	if err := right.SetReadDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}

	tail := []byte("clean-eof-bytes")
	if _, err := left.Write(tail); err != nil {
		t.Fatal(err)
	}
	if err := left.Close(); err != nil {
		t.Fatal(err)
	}
	rest, err := io.ReadAll(right)
	if err != nil || !bytes.Equal(rest, tail) {
		t.Fatalf("clean writer close dropped buffered bytes: %q, %v", rest, err)
	}
	if _, err := left.Write([]byte{1}); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("closed pipe accepted a write: %v", err)
	}
}
