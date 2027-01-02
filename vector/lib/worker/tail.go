package worker

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
)

const (
	// DefaultTailLines is the default number of trailing lines captured per
	// parallel worker and appended to failure errors.
	DefaultTailLines = 80
	// maxTailLineBytes caps the partial-line buffer and stored line length so
	// a single giant line cannot grow per-worker memory without bound.
	maxTailLineBytes = 4096
)

// TailBuffer is a thread-safe bounded ring buffer capturing the last N lines
// written by a worker (across stdout and stderr). ANSI escape sequences are
// stripped lazily when Lines is called so successful runs pay no regex cost.
type TailBuffer struct {
	mu        sync.Mutex
	ring      []string
	next      int
	count     int
	cur       []byte
	pendingCR bool
}

// NewTailBuffer creates a TailBuffer retaining up to maxLines lines.
// Values <= 0 default to DefaultTailLines.
func NewTailBuffer(maxLines int) *TailBuffer {
	if maxLines <= 0 {
		maxLines = DefaultTailLines
	}
	return &TailBuffer{
		ring: make([]string, maxLines),
	}
}

// Write implements io.Writer, splitting lines on \n and \r\n while discarding
// progress-bar segments overwritten by standalone \r. Always returns len(p), nil.
func (tb *TailBuffer) Write(p []byte) (int, error) {
	tb.mu.Lock()
	defer tb.mu.Unlock()

	for _, b := range p {
		if tb.pendingCR {
			tb.pendingCR = false
			if b == '\n' {
				tb.commitLocked()
				continue
			}
			if b == '\r' {
				tb.pendingCR = true
				continue
			}
			// Standalone \r followed by overwrite text: discard prior segment.
			tb.cur = tb.cur[:0]
		}

		switch b {
		case '\r':
			tb.pendingCR = true
		case '\n':
			tb.commitLocked()
		default:
			if len(tb.cur) < maxTailLineBytes {
				tb.cur = append(tb.cur, b)
			}
		}
	}
	return len(p), nil
}

func (tb *TailBuffer) commitLocked() {
	tb.ring[tb.next] = string(tb.cur)
	tb.next = (tb.next + 1) % len(tb.ring)
	if tb.count < len(tb.ring) {
		tb.count++
	}
	tb.cur = tb.cur[:0]
}

// Lines returns up to maxLines captured lines in chronological order with ANSI
// escape sequences stripped.
func (tb *TailBuffer) Lines() []string {
	tb.mu.Lock()
	defer tb.mu.Unlock()

	hasCur := len(tb.cur) > 0
	total := tb.count
	if hasCur {
		total++
	}
	if total == 0 {
		return nil
	}

	skip := 0
	if total > len(tb.ring) {
		skip = total - len(tb.ring)
		total = len(tb.ring)
	}

	out := make([]string, 0, total)
	start := (tb.next - tb.count + len(tb.ring) + skip) % len(tb.ring)
	for i := skip; i < tb.count; i++ {
		out = append(out, StripANSI(tb.ring[start]))
		start = (start + 1) % len(tb.ring)
	}
	if hasCur {
		out = append(out, StripANSI(string(tb.cur)))
	}
	return out
}

// Tee wraps w so bytes written to it are also recorded in tb. Returns nil when
// w is nil so worker.IO preserves its nil-writer fallback to os.Stdout/os.Stderr.
func (tb *TailBuffer) Tee(w io.Writer) io.Writer {
	if w == nil {
		return nil
	}
	return &teeWriter{dst: w, tail: tb}
}

type teeWriter struct {
	dst  io.Writer
	tail *TailBuffer
}

func (t *teeWriter) Write(p []byte) (int, error) {
	_, _ = t.tail.Write(p)
	return t.dst.Write(p)
}

// Flush forwards flushes to the underlying writer (e.g. styledWriter).
func (t *teeWriter) Flush() {
	FlushWriters(t.dst)
}

// WrapError attaches the captured lines to err when err is non-nil and at least
// one line was recorded.
func (tb *TailBuffer) WrapError(label string, err error) error {
	if err == nil {
		return nil
	}
	lines := tb.Lines()
	if len(lines) == 0 {
		return err
	}
	return &TailError{
		Err:   err,
		Label: label,
		Lines: lines,
	}
}

// TailError wraps a worker error with the trailing output lines captured from
// that worker.
type TailError struct {
	Err   error
	Label string
	Lines []string
}

func (e *TailError) Unwrap() error {
	return e.Err
}

func (e *TailError) Error() string {
	var b strings.Builder
	b.WriteString(e.Err.Error())
	fmt.Fprintf(&b, "\n--- last %d lines of %s ---\n", len(e.Lines), e.Label)
	for _, line := range e.Lines {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "--- end of %s ---", e.Label)
	return b.String()
}

// SummaryError returns the underlying concise error without trailing worker
// output when err wraps one or more *TailError values (including via
// errors.Join); otherwise it returns err unchanged.
func SummaryError(err error) error {
	if err == nil {
		return nil
	}
	var te *TailError
	if !errors.As(err, &te) {
		return err
	}
	if direct, ok := err.(*TailError); ok {
		return SummaryError(direct.Err)
	}
	if multi, ok := err.(interface{ Unwrap() []error }); ok {
		subs := multi.Unwrap()
		summarized := make([]error, 0, len(subs))
		for _, sub := range subs {
			if s := SummaryError(sub); s != nil {
				summarized = append(summarized, s)
			}
		}
		return errors.Join(summarized...)
	}
	if inner := errors.Unwrap(err); inner != nil {
		return SummaryError(inner)
	}
	return te.Err
}
