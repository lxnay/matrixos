package worker

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestTailBufferRingWrapAround(t *testing.T) {
	tb := NewTailBuffer(DefaultTailLines)
	for i := 1; i <= 150; i++ {
		fmt.Fprintf(tb, "line %d\n", i)
	}

	got := tb.Lines()
	if len(got) != DefaultTailLines {
		t.Fatalf("len(Lines()) = %d, want %d", len(got), DefaultTailLines)
	}
	if got[0] != "line 71" {
		t.Errorf("first line = %q, want %q", got[0], "line 71")
	}
	if got[len(got)-1] != "line 150" {
		t.Errorf("last line = %q, want %q", got[len(got)-1], "line 150")
	}
}

func TestTailBufferFewerLinesAndDefaults(t *testing.T) {
	tb := NewTailBuffer(0)
	if len(tb.ring) != DefaultTailLines {
		t.Fatalf("default ring size = %d, want %d", len(tb.ring), DefaultTailLines)
	}
	fmt.Fprint(tb, "one\ntwo\n")
	got := tb.Lines()
	if len(got) != 2 || got[0] != "one" || got[1] != "two" {
		t.Fatalf("Lines() = %v, want [one two]", got)
	}

	empty := NewTailBuffer(-5)
	if len(empty.Lines()) != 0 {
		t.Fatalf("expected empty lines, got %v", empty.Lines())
	}
	sentinel := errors.New("boom")
	if err := empty.WrapError("seeds:test", sentinel); err != sentinel {
		t.Fatalf("WrapError on empty buffer = %v, want exact sentinel", err)
	}
	if err := empty.WrapError("seeds:test", nil); err != nil {
		t.Fatalf("WrapError(nil) = %v, want nil", err)
	}
}

func TestTailBufferPartialLineAndRingCap(t *testing.T) {
	tb := NewTailBuffer(3)
	fmt.Fprint(tb, "a\nb")
	got := tb.Lines()
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("Lines() = %v, want [a b]", got)
	}

	fmt.Fprint(tb, "\nc\nd\npartial")
	got = tb.Lines()
	if len(got) != 3 {
		t.Fatalf("len(Lines()) = %d, want 3 (%v)", len(got), got)
	}
	if got[0] != "c" || got[1] != "d" || got[2] != "partial" {
		t.Fatalf("Lines() = %v, want [c d partial]", got)
	}
}

func TestTailBufferCarriageReturns(t *testing.T) {
	tb := NewTailBuffer(10)
	// CRLF split across writes.
	_, _ = tb.Write([]byte("hello\r"))
	_, _ = tb.Write([]byte("\nworld\r\n"))
	// Standalone CR progress overwrite.
	_, _ = tb.Write([]byte("10%\r50%\r100%\n"))
	// Repeated CR before LF.
	_, _ = tb.Write([]byte("done\r\r\n"))

	got := tb.Lines()
	want := []string{"hello", "world", "100%", "done"}
	if len(got) != len(want) {
		t.Fatalf("Lines() = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestTailBufferTruncatesLongLine(t *testing.T) {
	tb := NewTailBuffer(4)
	long := strings.Repeat("x", maxTailLineBytes+500)
	_, _ = tb.Write([]byte(long + "\n"))

	got := tb.Lines()
	if len(got) != 1 {
		t.Fatalf("len(Lines()) = %d, want 1", len(got))
	}
	if len(got[0]) != maxTailLineBytes {
		t.Fatalf("len(line) = %d, want %d", len(got[0]), maxTailLineBytes)
	}
}

func TestStripANSIAndLazyStripping(t *testing.T) {
	raw := "\x1b[1;31mERROR\x1b[0m \x1b]0;title\x07 \x1bPignored\x1b\\ ok"
	if got := StripANSI(raw); got != "ERROR   ok" {
		t.Fatalf("StripANSI() = %q, want %q", got, "ERROR   ok")
	}

	tb := NewTailBuffer(4)
	_, _ = tb.Write([]byte(raw + "\n"))
	got := tb.Lines()
	if len(got) != 1 || got[0] != "ERROR   ok" {
		t.Fatalf("Lines() = %q, want [ERROR   ok]", got)
	}
}

type flushRecorder struct {
	bytes.Buffer
	flushed int
}

func (f *flushRecorder) Flush() { f.flushed++ }

func TestTailBufferTeeAndFlush(t *testing.T) {
	tb := NewTailBuffer(4)
	if tb.Tee(nil) != nil {
		t.Fatal("Tee(nil) must return nil")
	}

	dst := &flushRecorder{}
	tw := tb.Tee(dst)
	if _, err := fmt.Fprint(tw, "hello\n"); err != nil {
		t.Fatalf("Write: %v", err)
	}
	FlushWriters(tw)

	if dst.String() != "hello\n" {
		t.Errorf("dst = %q, want %q", dst.String(), "hello\n")
	}
	if dst.flushed != 1 {
		t.Errorf("dst.flushed = %d, want 1", dst.flushed)
	}
	if got := tb.Lines(); len(got) != 1 || got[0] != "hello" {
		t.Errorf("Lines() = %q, want [hello]", got)
	}
}

func TestTailErrorUnwrapAndSummary(t *testing.T) {
	sentinel := errors.New("exit status 1")
	tb := NewTailBuffer(4)
	fmt.Fprint(tb, "alpha\nbeta\n")

	wrapped := tb.WrapError("seeds:20-gnome", sentinel)
	if !errors.Is(wrapped, sentinel) {
		t.Fatal("errors.Is must match wrapped sentinel")
	}
	var te *TailError
	if !errors.As(wrapped, &te) {
		t.Fatal("errors.As must match *TailError")
	}
	if got := SummaryError(wrapped); got != sentinel {
		t.Errorf("SummaryError(wrapped) = %v, want %v", got, sentinel)
	}
	if got := SummaryError(sentinel); got != sentinel {
		t.Errorf("SummaryError(plain) = %v, want %v", got, sentinel)
	}

	msg := wrapped.Error()
	want := "exit status 1\n--- last 2 lines of seeds:20-gnome ---\nalpha\nbeta\n--- end of seeds:20-gnome ---"
	if msg != want {
		t.Errorf("Error() =\n%q\nwant:\n%q", msg, want)
	}

	// Joined errors: SummaryError must preserve all sibling errors while stripping tails.
	err2 := errors.New("finalize repo failed")
	tb2 := NewTailBuffer(4)
	fmt.Fprint(tb2, "gamma\n")
	wrapped2 := tb2.WrapError("releases:22-kde", errors.New("ostree commit failed"))

	joinedMixed := errors.Join(wrapped, err2)
	sumMixed := SummaryError(joinedMixed)
	if !errors.Is(sumMixed, sentinel) || !errors.Is(sumMixed, err2) {
		t.Errorf("SummaryError(joinedMixed) = %v, want both %v and %v", sumMixed, sentinel, err2)
	}
	if strings.Contains(sumMixed.Error(), "alpha") {
		t.Errorf("SummaryError(joinedMixed) leaked tail: %q", sumMixed.Error())
	}

	joinedTails := errors.Join(wrapped, wrapped2)
	sumTails := SummaryError(joinedTails)
	if !strings.Contains(sumTails.Error(), "exit status 1") || !strings.Contains(sumTails.Error(), "ostree commit failed") {
		t.Errorf("SummaryError(joinedTails) = %q, want both underlying errors", sumTails.Error())
	}
	if strings.Contains(sumTails.Error(), "alpha") || strings.Contains(sumTails.Error(), "gamma") {
		t.Errorf("SummaryError(joinedTails) leaked tail: %q", sumTails.Error())
	}

	if SummaryError(nil) != nil {
		t.Error("SummaryError(nil) must return nil")
	}
}

func TestTailBufferConcurrentWrites(t *testing.T) {
	tb := NewTailBuffer(40)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				fmt.Fprintf(tb, "g%d-line-%d\n", id, i)
			}
		}(g)
	}
	wg.Wait()

	got := tb.Lines()
	if len(got) != 40 {
		t.Fatalf("len(Lines()) = %d, want 40", len(got))
	}
}
