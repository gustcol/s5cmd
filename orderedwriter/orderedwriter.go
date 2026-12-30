// Package orderedwriter implements an unbounded buffer for ordering concurrent writes for
// non-seekable writers. It keeps an internal linked list that keeps the chunks in order
// and flushes buffered chunks when the expected offset is available.
//
// A range may be written more than once, as happens when a download of it is
// retried. Each byte is passed on once.
package orderedwriter

import (
	"container/list"
	"fmt"
	"io"
	"sync"
)

type chunk struct {
	offset int64
	value  []byte
}

type OrderedWriterAt struct {
	mu      *sync.Mutex
	list    *list.List
	w       io.Writer
	written int64
	// err is the first error of w. Nothing is written after it, because it is
	// not known how much of a failed write got out.
	err error
}

func New(w io.Writer) *OrderedWriterAt {
	return &OrderedWriterAt{
		mu:      &sync.Mutex{},
		list:    list.New(),
		w:       w,
		written: 0,
	}
}

func (w *OrderedWriterAt) WriteAt(p []byte, offset int64) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.err != nil {
		return 0, w.err
	}

	// If the chunk is writeable, push it without queueing.
	if offset <= w.written {
		if err := w.write(p, offset); err != nil {
			return 0, err
		}
		if err := w.flush(); err != nil {
			return 0, err
		}
		return len(p), nil
	}

	// Copy the chunk, buffered writers can modify
	// the slice before we consume them.
	b := make([]byte, len(p))
	copy(b, p)

	// Keep the list sorted by offset. Parts mostly arrive in order, so look
	// for the place from the end.
	e := w.list.Back()
	for e != nil && e.Value.(*chunk).offset > offset {
		e = e.Prev()
	}
	if e == nil {
		w.list.PushFront(&chunk{offset: offset, value: b})
	} else {
		w.list.InsertAfter(&chunk{offset: offset, value: b}, e)
	}

	return len(p), nil
}

// write passes on the bytes of p that are not written yet. offset must not be
// past what is written.
func (w *OrderedWriterAt) write(p []byte, offset int64) error {
	skip := w.written - offset
	if skip >= int64(len(p)) {
		return nil
	}
	p = p[skip:]

	n, err := w.w.Write(p)
	w.written += int64(n)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	w.err = err
	return err
}

// flush writes the buffered chunks that are next in line.
func (w *OrderedWriterAt) flush() error {
	for e := w.list.Front(); e != nil; e = w.list.Front() {
		v := e.Value.(*chunk)
		if v.offset > w.written {
			break
		}
		if err := w.write(v.value, v.offset); err != nil {
			return err
		}
		w.list.Remove(e)
	}
	return nil
}

// Finish is called after the last WriteAt. It reports an error unless at least
// size bytes were written and nothing is left in the buffer.
func (w *OrderedWriterAt) Finish(size int64) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.err != nil {
		return w.err
	}
	if w.written < size || w.list.Len() > 0 {
		return fmt.Errorf("incomplete output: wrote %d of %d bytes", w.written, size)
	}
	return nil
}
