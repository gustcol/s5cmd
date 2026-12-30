package orderedwriter

import (
	"bytes"
	"errors"
	"io"
	"math/rand"
	"sync"
	"testing"

	"gotest.tools/v3/assert"
)

// A downloader that retries a part after its body was cut writes the same
// offsets again. Every byte has to come out once, in order.

type write struct{ from, to int }

func TestRewrite(t *testing.T) {
	t.Parallel()

	const data = "abcdefghijklmnopqrstuvwxyz"

	testcases := []struct {
		name   string
		writes []write
	}{
		{"fully written range", []write{{0, 10}, {0, 10}, {10, 26}}},
		{"inside the written range", []write{{0, 10}, {2, 5}, {10, 26}}},
		{"partly written range", []write{{0, 6}, {0, 10}, {10, 26}}},
		{"across the written mark", []write{{0, 10}, {5, 15}, {15, 26}}},
		{"queued range", []write{{10, 20}, {10, 20}, {0, 10}, {20, 26}}},
		{"queued, shorter then longer", []write{{10, 13}, {10, 20}, {0, 10}, {20, 26}}},
		{"queued, longer then shorter", []write{{10, 20}, {10, 13}, {0, 10}, {20, 26}}},
		{"overlapping queued chunks", []write{{8, 18}, {12, 22}, {0, 10}, {22, 26}}},
		{"rewrite after later parts queued", []write{{0, 4}, {10, 20}, {20, 26}, {0, 10}}},
		{"cut part retried while another waits", []write{{13, 26}, {0, 5}, {0, 13}}},
	}

	for _, tc := range testcases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer
			w := New(&out)
			for _, wr := range tc.writes {
				n, err := w.WriteAt([]byte(data[wr.from:wr.to]), int64(wr.from))
				assert.NilError(t, err)
				assert.Equal(t, n, wr.to-wr.from)
			}
			assert.Equal(t, out.String(), data)
			assert.Equal(t, w.list.Len(), 0)
		})
	}
}

// Parts are written concurrently, each in pieces, and some are cut and started
// over from their beginning.
func TestRewriteRandomOrders(t *testing.T) {
	t.Parallel()

	for run := 0; run < 500; run++ {
		rng := rand.New(rand.NewSource(int64(run)))
		data := randomBytes(1 + rng.Intn(600))
		partSize := 1 + rng.Intn(100)

		var out bytes.Buffer
		w := New(&out)

		var wg sync.WaitGroup
		for start := 0; start < len(data); start += partSize {
			part := data[start:min(start+partSize, len(data))]
			wg.Add(1)
			go func(start int, part []byte, seed int64) {
				defer wg.Done()
				rng := rand.New(rand.NewSource(seed))
				for try := rng.Intn(4); try >= 0; try-- {
					// only the last try reaches the end of the part
					end := len(part)
					if try > 0 {
						end = rng.Intn(len(part) + 1)
					}
					for at := 0; at < end; {
						n := min(1+rng.Intn(32), end-at)
						_, err := w.WriteAt(part[at:at+n], int64(start+at))
						assert.Check(t, err)
						at += n
					}
				}
			}(start, part, rng.Int63())
		}
		wg.Wait()

		assert.Equal(t, out.String(), string(data), "seed %d", run)
		assert.Equal(t, w.list.Len(), 0, "seed %d", run)
	}
}

// flaky refuses one write after taking part of it, then works again.
type flaky struct {
	out    bytes.Buffer
	broken bool
	calls  int
}

func (f *flaky) Write(p []byte) (int, error) {
	f.calls++
	if f.calls == 2 && !f.broken {
		f.broken = true
		n, _ := f.out.Write(p[:len(p)/2])
		return n, errors.New("output is gone")
	}
	return f.out.Write(p)
}

// A downloader takes a failed write for a broken body and tries the part again.
// Writing again would repeat what already got out.
func TestOutputErrorIsKept(t *testing.T) {
	t.Parallel()

	f := &flaky{}
	w := New(f)

	_, err := w.WriteAt([]byte("abcd"), 0)
	assert.NilError(t, err)
	_, err = w.WriteAt([]byte("efgh"), 4)
	assert.ErrorContains(t, err, "output is gone")

	_, err = w.WriteAt([]byte("efgh"), 4)
	assert.ErrorContains(t, err, "output is gone")
	assert.Equal(t, f.out.String(), "abcdef")
	assert.ErrorContains(t, w.Finish(8), "output is gone")
}

type short struct{}

func (short) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestShortWriteIsAnError(t *testing.T) {
	t.Parallel()

	_, err := New(short{}).WriteAt([]byte("abcd"), 0)
	assert.ErrorIs(t, err, io.ErrShortWrite)
}

func TestFinish(t *testing.T) {
	t.Parallel()

	testcases := []struct {
		name    string
		writes  map[int64]string
		size    int64
		wantErr string
	}{
		{"complete", map[int64]string{0: "abcd", 4: "efgh"}, 8, ""},
		{"empty object", nil, 0, ""},
		{"more than expected", map[int64]string{0: "abcd"}, 3, ""},
		{"nothing written", nil, 8, "wrote 0 of 8 bytes"},
		{"end is missing", map[int64]string{0: "abcd"}, 8, "wrote 4 of 8 bytes"},
		{"middle is missing", map[int64]string{0: "abcd", 6: "gh"}, 8, "wrote 4 of 8 bytes"},
		{"still queued past the size", map[int64]string{0: "abcd", 6: "gh"}, 4, "wrote 4 of 4 bytes"},
	}

	for _, tc := range testcases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := New(&bytes.Buffer{})
			for offset, value := range tc.writes {
				_, err := w.WriteAt([]byte(value), offset)
				assert.NilError(t, err)
			}
			if tc.wantErr == "" {
				assert.NilError(t, w.Finish(tc.size))
				return
			}
			assert.ErrorContains(t, w.Finish(tc.size), tc.wantErr)
		})
	}
}
