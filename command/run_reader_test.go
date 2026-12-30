package command

import (
	"context"
	"io"
	"testing"
)

// Run asks for the error of the reader when it stops early, while the reader
// may still be reading. Meaningful with -race only.
func TestReaderErrWhileStillReading(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	input, output := io.Pipe()
	defer output.Close()

	reader := NewReader(ctx, input)
	for i := 0; i < 1000; i++ {
		_ = reader.Err()
	}

	for range reader.Read() {
	}
	if reader.Err() != context.Canceled {
		t.Errorf("Err() = %v, want %v", reader.Err(), context.Canceled)
	}
}
