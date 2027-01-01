package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestValidateTestVMOptions(t *testing.T) {
	dir := t.TempDir()
	qcow := filepath.Join(dir, "m.qcow2")
	raw := filepath.Join(dir, "m.img")
	xz := filepath.Join(dir, "m.img.xz")
	gz := filepath.Join(dir, "m.img.gz")
	bz2 := filepath.Join(dir, "m.img.bz2")
	iso := filepath.Join(dir, "m.iso")
	for _, p := range []string{qcow, raw, xz, gz, bz2, iso} {
		_ = os.WriteFile(p, []byte("x"), 0o644)
	}

	if fmtName, err := ValidateTestVMOptions(TestVMOptions{ImagePath: qcow, MemoryGiB: 4, CPUs: 2, DisplayMode: "serial", SSHPort: 2222}); err != nil || fmtName != "qcow2" {
		t.Fatalf("expected qcow2, got (%q, %v)", fmtName, err)
	}
	for _, p := range []string{raw, xz, gz, bz2} {
		if fmtName, err := ValidateTestVMOptions(TestVMOptions{ImagePath: p, MemoryGiB: 4, CPUs: 2, DisplayMode: "vnc"}); err != nil || fmtName != "raw" {
			t.Fatalf("expected raw for %s, got (%q, %v)", filepath.Base(p), fmtName, err)
		}
	}
	if _, err := ValidateTestVMOptions(TestVMOptions{ImagePath: iso, MemoryGiB: 4, CPUs: 2, DisplayMode: "serial"}); err == nil {
		t.Fatal("expected error for unsupported .iso")
	}
	if _, err := ValidateTestVMOptions(TestVMOptions{ImagePath: xz, MemoryGiB: 4, CPUs: 2, DisplayMode: "serial", PersistWrites: true}); err == nil {
		t.Fatal("expected error for PersistWrites on compressed image")
	}
	if _, err := ValidateTestVMOptions(TestVMOptions{ImagePath: qcow, MemoryGiB: 4, CPUs: 2, DisplayMode: "serial", PersistWrites: true}); err != nil {
		t.Fatalf("expected PersistWrites=true allowed for qcow2, got %v", err)
	}
	if _, err := ValidateTestVMOptions(TestVMOptions{ImagePath: qcow, MemoryGiB: 1, CPUs: 2, DisplayMode: "serial"}); err == nil {
		t.Fatal("expected error for low memory")
	}
	if _, err := ValidateTestVMOptions(TestVMOptions{ImagePath: qcow, MemoryGiB: maxVMMemoryGiB + 1, CPUs: 2, DisplayMode: "serial"}); err == nil {
		t.Fatal("expected error for memory above maxVMMemoryGiB")
	}
	if _, err := ValidateTestVMOptions(TestVMOptions{ImagePath: qcow, MemoryGiB: 4, CPUs: 0, DisplayMode: "serial"}); err == nil {
		t.Fatal("expected error for zero CPUs")
	}
	if _, err := ValidateTestVMOptions(TestVMOptions{ImagePath: qcow, MemoryGiB: 4, CPUs: maxVMCPUs + 1, DisplayMode: "serial"}); err == nil {
		t.Fatal("expected error for CPUs above maxVMCPUs")
	}
	if _, err := ValidateTestVMOptions(TestVMOptions{ImagePath: qcow, MemoryGiB: 4, CPUs: 2, DisplayMode: "bogus"}); err == nil {
		t.Fatal("expected error for invalid display mode")
	}
	if _, err := ValidateTestVMOptions(TestVMOptions{ImagePath: qcow, MemoryGiB: 4, CPUs: 2, DisplayMode: "serial", SSHPort: 80}); err == nil {
		t.Fatal("expected error for privileged SSH port")
	}
}

func TestListBootableImages(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a.qcow2", "b.img", "c.img.xz", "d.img.gz", "e.img.bz2", "c.img.xz.sha256", "c.img.xz.asc", "f.packages.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := ListBootableImages(dir)
	seen := make(map[string]bool)
	for _, it := range got {
		seen[it.Name] = true
	}
	if len(got) != 5 || !seen["a.qcow2"] || !seen["b.img"] || !seen["c.img.xz"] || !seen["d.img.gz"] || !seen["e.img.bz2"] {
		t.Fatalf("unexpected bootable images: %+v", got)
	}
}

func TestDecompressImageToSparseFile(t *testing.T) {
	dir := t.TempDir()
	rawSrc := filepath.Join(dir, "synthetic.img")

	var payload bytes.Buffer
	header := bytes.Repeat([]byte{0xA5}, 4096)
	middle := bytes.Repeat([]byte{0x5A}, 128*1024)
	payload.Write(header)
	payload.Write(make([]byte, 2*1024*1024)) // 2 MiB zero hole
	payload.Write(middle)
	payload.Write(make([]byte, 512*1024)) // 512 KiB trailing zero hole
	expected := payload.Bytes()

	if err := os.WriteFile(rawSrc, expected, 0o644); err != nil {
		t.Fatal(err)
	}

	verifySparseRoundTrip := func(t *testing.T, archivePath string) {
		t.Helper()
		dst := filepath.Join(t.TempDir(), "unpacked.img")
		var logs []string
		if err := decompressImageToSparseFile(context.Background(), archivePath, dst, func(s string) { logs = append(logs, s) }); err != nil {
			t.Fatalf("decompressImageToSparseFile(%s) failed: %v", filepath.Base(archivePath), err)
		}
		got, err := os.ReadFile(dst)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, expected) {
			t.Fatalf("decompressed payload mismatch: got %d bytes, want %d bytes", len(got), len(expected))
		}
		st, err := os.Stat(dst)
		if err != nil {
			t.Fatal(err)
		}
		if st.Size() != int64(len(expected)) {
			t.Fatalf("logical size mismatch: got %d, want %d", st.Size(), len(expected))
		}
		if rawStat, ok := st.Sys().(*syscall.Stat_t); ok {
			onDisk := rawStat.Blocks * 512
			if onDisk >= st.Size() {
				t.Errorf("expected sparse allocation (< %d bytes), got %d bytes on disk", st.Size(), onDisk)
			}
		}
		wantLog := "Decompressed " + filepath.Base(archivePath) + ":"
		if len(logs) < 2 || !strings.Contains(strings.Join(logs, "\n"), wantLog) {
			t.Errorf("expected start and completion logs containing %q, got: %v", wantLog, logs)
		}
	}

	t.Run("gz", func(t *testing.T) {
		gzSrc := rawSrc + ".gz"
		writeGzipFile(t, gzSrc, expected)
		verifySparseRoundTrip(t, gzSrc)

		corrupt := filepath.Join(t.TempDir(), "corrupt.img.gz")
		_ = os.WriteFile(corrupt, []byte("not a gzip stream"), 0o644)
		if err := decompressImageToSparseFile(context.Background(), corrupt, filepath.Join(t.TempDir(), "bad.img"), func(string) {}); err == nil {
			t.Fatal("expected error for corrupt .img.gz")
		}
	})

	t.Run("bz2", func(t *testing.T) {
		if _, err := exec.LookPath("bzip2"); err != nil {
			t.Skip("bzip2 not available")
		}
		bz2Src := rawSrc + ".bz2"
		if err := exec.Command("bzip2", "-k", "-f", rawSrc).Run(); err != nil {
			t.Fatalf("bzip2 compress failed: %v", err)
		}
		verifySparseRoundTrip(t, bz2Src)

		corrupt := filepath.Join(t.TempDir(), "corrupt.img.bz2")
		_ = os.WriteFile(corrupt, []byte("not a bzip2 stream"), 0o644)
		if err := decompressImageToSparseFile(context.Background(), corrupt, filepath.Join(t.TempDir(), "bad.img"), func(string) {}); err == nil {
			t.Fatal("expected error for corrupt .img.bz2")
		}
	})

	t.Run("xz", func(t *testing.T) {
		if _, err := exec.LookPath("xz"); err != nil {
			t.Skip("xz not available")
		}
		xzSrc := rawSrc + ".xz"
		if err := exec.Command("xz", "-k", "-f", rawSrc).Run(); err != nil {
			t.Fatalf("xz compress failed: %v", err)
		}
		verifySparseRoundTrip(t, xzSrc)

		corrupt := filepath.Join(t.TempDir(), "corrupt.img.xz")
		if err := os.WriteFile(corrupt, []byte("not an xz stream"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := decompressImageToSparseFile(context.Background(), corrupt, filepath.Join(t.TempDir(), "bad.img"), func(string) {}); err == nil {
			t.Fatal("expected error for corrupt .img.xz")
		} else if !strings.Contains(strings.ToLower(err.Error()), "format") && !strings.Contains(strings.ToLower(err.Error()), "xz") {
			t.Errorf("expected descriptive xz error, got: %v", err)
		}

		emptyRaw := filepath.Join(t.TempDir(), "empty.img")
		_ = os.WriteFile(emptyRaw, nil, 0o644)
		if err := exec.Command("xz", "-k", "-f", emptyRaw).Run(); err != nil {
			t.Fatal(err)
		}
		if err := decompressImageToSparseFile(context.Background(), emptyRaw+".xz", filepath.Join(t.TempDir(), "empty-out.img"), func(string) {}); err == nil || !strings.Contains(err.Error(), "empty") {
			t.Fatalf("expected empty image error, got: %v", err)
		}

		cancelCtx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := decompressImageToSparseFile(cancelCtx, xzSrc, filepath.Join(t.TempDir(), "cancel.img"), func(string) {}); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got: %v", err)
		}
	})

	t.Run("zstd", func(t *testing.T) {
		zstdBin := findHostBinary("zstd")
		if zstdBin == "" {
			t.Skip("zstd not available")
		}
		zstSrc := rawSrc + ".zst"
		if err := exec.Command(zstdBin, "-f", "-q", "-o", zstSrc, rawSrc).Run(); err != nil {
			t.Fatalf("zstd compress failed: %v", err)
		}
		verifySparseRoundTrip(t, zstSrc)

		zstdAlias := rawSrc + ".zstd"
		data, err := os.ReadFile(zstSrc)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(zstdAlias, data, 0o644); err != nil {
			t.Fatal(err)
		}
		verifySparseRoundTrip(t, zstdAlias)

		corrupt := filepath.Join(t.TempDir(), "corrupt.img.zst")
		if err := os.WriteFile(corrupt, []byte("not a zstd stream"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := decompressImageToSparseFile(context.Background(), corrupt, filepath.Join(t.TempDir(), "bad.img"), func(string) {}); err == nil {
			t.Fatal("expected error for corrupt .img.zst")
		} else if !strings.Contains(strings.ToLower(err.Error()), "zstd") && !strings.Contains(strings.ToLower(err.Error()), "unsupported") && !strings.Contains(strings.ToLower(err.Error()), "decompression") {
			t.Errorf("expected descriptive zstd error, got: %v", err)
		}

		emptyRaw := filepath.Join(t.TempDir(), "empty.img")
		_ = os.WriteFile(emptyRaw, nil, 0o644)
		emptyZst := emptyRaw + ".zst"
		if err := exec.Command(zstdBin, "-f", "-q", "-o", emptyZst, emptyRaw).Run(); err != nil {
			t.Fatal(err)
		}
		if err := decompressImageToSparseFile(context.Background(), emptyZst, filepath.Join(t.TempDir(), "empty-out.img"), func(string) {}); err == nil || !strings.Contains(err.Error(), "empty") {
			t.Fatalf("expected empty image error, got: %v", err)
		}

		cancelCtx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := decompressImageToSparseFile(cancelCtx, zstSrc, filepath.Join(t.TempDir(), "cancel.img"), func(string) {}); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got: %v", err)
		}
	})
}

func TestPrepareBootImage(t *testing.T) {
	dir := t.TempDir()
	qcow := filepath.Join(dir, "a.qcow2")
	raw := filepath.Join(dir, "b.img")
	_ = os.WriteFile(qcow, []byte("qcow"), 0o644)
	_ = os.WriteFile(raw, []byte("raw-content"), 0o644)

	if p, err := prepareBootImage(context.Background(), qcow, t.TempDir(), "", func(string) {}); err != nil || p != qcow {
		t.Fatalf("expected passthrough for qcow2, got (%q, %v)", p, err)
	}
	if p, err := prepareBootImage(context.Background(), raw, t.TempDir(), "", func(string) {}); err != nil || p != raw {
		t.Fatalf("expected passthrough for raw, got (%q, %v)", p, err)
	}

	gzSrc := raw + ".gz"
	writeGzipFile(t, gzSrc, []byte("raw-content"))
	tmpGZ := t.TempDir()
	if p, err := prepareBootImage(context.Background(), gzSrc, tmpGZ, "", func(string) {}); err != nil || p != filepath.Join(tmpGZ, "image.img") {
		t.Fatalf("prepareBootImage(.img.gz) got (%q, %v)", p, err)
	} else if data, err := os.ReadFile(p); err != nil || string(data) != "raw-content" {
		t.Fatalf("unexpected unpacked .gz content: %q (err=%v)", string(data), err)
	}

	// Persistent boot-cache: first call unpacks, second reuses, mtime/size/corruption invalidates.
	cacheDir := t.TempDir()
	var logs1 []string
	cachedPath, err := prepareBootImage(context.Background(), gzSrc, t.TempDir(), cacheDir, func(s string) { logs1 = append(logs1, s) })
	if err != nil {
		t.Fatalf("prepareBootImage(cache miss) failed: %v", err)
	}
	if !strings.HasPrefix(cachedPath, filepath.Join(cacheDir, bootCacheDirName)+string(os.PathSeparator)) {
		t.Fatalf("expected cached path under boot-cache, got %s", cachedPath)
	}
	if data, err := os.ReadFile(cachedPath); err != nil || string(data) != "raw-content" {
		t.Fatalf("unexpected cached content: %q (err=%v)", string(data), err)
	}
	info1, err := os.Stat(cachedPath)
	if err != nil {
		t.Fatal(err)
	}
	metaPath := strings.TrimSuffix(cachedPath, ".img") + ".meta.json"
	if mi, err := os.Stat(metaPath); err != nil || mi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 meta file, got err=%v info=%v", err, mi)
	}

	var logs2 []string
	cachedPath2, err := prepareBootImage(context.Background(), gzSrc, t.TempDir(), cacheDir, func(s string) { logs2 = append(logs2, s) })
	if err != nil || cachedPath2 != cachedPath {
		t.Fatalf("prepareBootImage(cache hit) got (%q, %v), want %q", cachedPath2, err, cachedPath)
	}
	if !strings.Contains(strings.Join(logs2, "\n"), "Reusing cached decompressed image") {
		t.Fatalf("expected reuse log on cache hit, got: %v", logs2)
	}
	info2, err := os.Stat(cachedPath2)
	if err != nil || !os.SameFile(info1, info2) {
		t.Fatalf("expected same cached file reused, err=%v", err)
	}

	// Touching mtime invalidates cache.
	future := time.Now().Add(2 * time.Minute)
	if err := os.Chtimes(gzSrc, future, future); err != nil {
		t.Fatal(err)
	}
	var logs3 []string
	cachedPath3, err := prepareBootImage(context.Background(), gzSrc, t.TempDir(), cacheDir, func(s string) { logs3 = append(logs3, s) })
	if err != nil || cachedPath3 != cachedPath {
		t.Fatalf("prepareBootImage(mtime change) got (%q, %v)", cachedPath3, err)
	}
	if !strings.Contains(strings.Join(logs3, "\n"), "Decompressed ") {
		t.Fatalf("expected re-decompression on mtime change, got: %v", logs3)
	}

	// Size/content change invalidates cache.
	writeGzipFile(t, gzSrc, []byte("updated-raw-content"))
	var logs4 []string
	if _, err := prepareBootImage(context.Background(), gzSrc, t.TempDir(), cacheDir, func(s string) { logs4 = append(logs4, s) }); err != nil {
		t.Fatalf("prepareBootImage(size change) failed: %v", err)
	}
	if data, err := os.ReadFile(cachedPath); err != nil || string(data) != "updated-raw-content" {
		t.Fatalf("expected updated cached content, got %q (err=%v)", string(data), err)
	}

	// Truncated cached .img invalidates cache.
	if err := os.Truncate(cachedPath, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareBootImage(context.Background(), gzSrc, t.TempDir(), cacheDir, func(string) {}); err != nil {
		t.Fatalf("prepareBootImage(corrupt cache) failed: %v", err)
	}
	if data, err := os.ReadFile(cachedPath); err != nil || string(data) != "updated-raw-content" {
		t.Fatalf("expected repaired cached content, got %q (err=%v)", string(data), err)
	}

	// Symlinked boot-cache dir must be rejected.
	badCache := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(badCache, bootCacheDirName)); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareBootImage(context.Background(), gzSrc, t.TempDir(), badCache, func(string) {}); err == nil {
		t.Fatal("expected error for symlinked boot-cache dir")
	}

	// Symlinked cached .img must be rejected.
	symImgCache := t.TempDir()
	symBCDir := filepath.Join(symImgCache, bootCacheDirName)
	if err := os.MkdirAll(symBCDir, 0o755); err != nil {
		t.Fatal(err)
	}
	absGZ, _ := filepath.Abs(gzSrc)
	symImgPath := filepath.Join(symBCDir, bootCacheKey(absGZ)+".img")
	if err := os.Symlink(filepath.Join(t.TempDir(), "victim.img"), symImgPath); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareBootImage(context.Background(), gzSrc, t.TempDir(), symImgCache, func(string) {}); err == nil {
		t.Fatal("expected error for symlinked cached .img")
	}

	// Cancelled unpack leaves no partial files behind.
	cancelCache := t.TempDir()
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := prepareBootImage(cancelCtx, gzSrc, t.TempDir(), cancelCache, func(string) {}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if entries, err := os.ReadDir(filepath.Join(cancelCache, bootCacheDirName)); err != nil || len(entries) != 0 {
		t.Fatalf("expected clean boot-cache after cancel, got entries=%v err=%v", entries, err)
	}

	if zstdBin := findHostBinary("zstd"); zstdBin != "" {
		if err := exec.Command(zstdBin, "-f", "-q", "-o", raw+".zst", raw).Run(); err != nil {
			t.Fatal(err)
		}
		tmpZST := t.TempDir()
		if p, err := prepareBootImage(context.Background(), raw+".zst", tmpZST, "", func(string) {}); err != nil || p != filepath.Join(tmpZST, "image.img") {
			t.Fatalf("prepareBootImage(.img.zst) got (%q, %v)", p, err)
		} else if data, err := os.ReadFile(p); err != nil || string(data) != "raw-content" {
			t.Fatalf("unexpected unpacked .zst content: %q (err=%v)", string(data), err)
		}
	}

	if _, err := exec.LookPath("xz"); err == nil {
		if err := exec.Command("xz", "-k", "-f", raw).Run(); err != nil {
			t.Fatal(err)
		}
		tmpXZ := t.TempDir()
		if p, err := prepareBootImage(context.Background(), raw+".xz", tmpXZ, "", func(string) {}); err != nil || p != filepath.Join(tmpXZ, "image.img") {
			t.Fatalf("prepareBootImage(.img.xz) got (%q, %v)", p, err)
		} else if data, err := os.ReadFile(p); err != nil || string(data) != "raw-content" {
			t.Fatalf("unexpected unpacked .xz content: %q (err=%v)", string(data), err)
		}
	}

	if _, err := exec.LookPath("bzip2"); err == nil {
		if err := exec.Command("bzip2", "-k", "-f", raw).Run(); err != nil {
			t.Fatal(err)
		}
		tmpBZ2 := t.TempDir()
		if p, err := prepareBootImage(context.Background(), raw+".bz2", tmpBZ2, "", func(string) {}); err != nil || p != filepath.Join(tmpBZ2, "image.img") {
			t.Fatalf("prepareBootImage(.img.bz2) got (%q, %v)", p, err)
		} else if data, err := os.ReadFile(p); err != nil || string(data) != "raw-content" {
			t.Fatalf("unexpected unpacked .bz2 content: %q (err=%v)", string(data), err)
		}
	}
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatalf("hash %s: %v", path, err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func TestStreamSerialOutputFlushesPrompt(t *testing.T) {
	pr, pw := io.Pipe()
	var mu sync.Mutex
	var got []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		streamSerialOutput(pr, 80*time.Millisecond, func(line string) {
			mu.Lock()
			got = append(got, line)
			mu.Unlock()
		})
	}()

	if _, err := io.WriteString(pw, "boot line\nmatrixos login: "); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	_ = pw.Close()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || got[0] != "boot line" || got[1] != "matrixos login: " {
		t.Fatalf("unexpected streamed lines: %#v", got)
	}
}

func TestLiveBootImgXZ(t *testing.T) {
	imgPath := os.Getenv("MATRIXOS_LIVE_BOOT_IMG")
	if imgPath == "" {
		t.Skip("MATRIXOS_LIVE_BOOT_IMG not set")
	}
	origStat, err := os.Stat(imgPath)
	if err != nil {
		t.Fatalf("stat %s: %v", imgPath, err)
	}
	origHash := sha256File(t, imgPath)
	t.Logf("Pre-boot SHA-256 (%s): %s", filepath.Base(imgPath), origHash)

	cacheDir := t.TempDir()
	runner := NewTestVMRunner(ResolveAssets())
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	var mu sync.Mutex
	var sawDecompress, sawBoot bool
	var recent []string
	var stopOnce sync.Once

	res := runner.Run(ctx, TestVMOptions{
		ImagePath:   imgPath,
		MemoryGiB:   4,
		CPUs:        4,
		DisplayMode: "serial",
		UseKVM:      true,
		CacheDir:    cacheDir,
	}, func(line string) {
		mu.Lock()
		if strings.Contains(line, "Decompressed ") && strings.Contains(line, "logical") {
			sawDecompress = true
		}
		if strings.Contains(line, "systemd[1]") ||
			strings.Contains(line, "Welcome to matrixOS") ||
			strings.Contains(line, "matrixos login:") {
			sawBoot = true
			stopOnce.Do(func() {
				t.Logf("Boot marker seen: %s", line)
				runner.Stop()
			})
		}
		if len(recent) < 60 || strings.HasPrefix(line, "[testvm]") {
			t.Log(line)
		}
		recent = append(recent, line)
		if len(recent) > 100 {
			recent = recent[len(recent)-100:]
		}
		mu.Unlock()
	})

	if !res.Success {
		t.Fatalf("TestVMRunner.Run failed (duration=%s): %s\nTail:\n%s", res.Duration, res.Error, strings.Join(recent, "\n"))
	}
	if isCompressedRawImage(imgPath) && !sawDecompress {
		t.Error("expected decompression completion log message")
	}
	if !sawBoot {
		t.Errorf("did not observe kernel/systemd boot marker before exit\nTail:\n%s", strings.Join(recent, "\n"))
	}

	afterStat, err := os.Stat(imgPath)
	if err != nil {
		t.Fatalf("re-stat %s: %v", imgPath, err)
	}
	if afterStat.Size() != origStat.Size() || !afterStat.ModTime().Equal(origStat.ModTime()) {
		t.Errorf("original image was modified: size %d->%d, mtime %v->%v", origStat.Size(), afterStat.Size(), origStat.ModTime(), afterStat.ModTime())
	}
	afterHash := sha256File(t, imgPath)
	t.Logf("Post-boot SHA-256 (%s): %s", filepath.Base(imgPath), afterHash)
	if afterHash != origHash {
		t.Fatalf("image SHA-256 changed: %s -> %s", origHash, afterHash)
	}

	tmpEntries, err := os.ReadDir(filepath.Join(cacheDir, "testvm-tmp"))
	if err != nil {
		t.Fatalf("readdir testvm-tmp: %v", err)
	}
	if len(tmpEntries) != 0 {
		t.Errorf("expected zero leftover temp dirs in testvm-tmp, got %d", len(tmpEntries))
	}
}

func TestBuildTestVMQemuArgs(t *testing.T) {
	opts := TestVMOptions{
		ImagePath:   "/out,1/matrixos.qcow2",
		MemoryGiB:   4,
		CPUs:        2,
		DisplayMode: "vnc",
		UseKVM:      true,
		SSHPort:     2222,
	}
	args, err := BuildTestVMQemuArgs(opts, "qcow2", "/a,b/OVMF_CODE.fd", "/tmp/vars.fd")
	if err != nil {
		t.Fatalf("BuildTestVMQemuArgs failed: %v", err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-accel kvm -cpu host",
		"-snapshot",
		"if=pflash,format=raw,readonly=on,file=/a,,b/OVMF_CODE.fd",
		"if=pflash,format=raw,file=/tmp/vars.fd",
		"file=/out,,1/matrixos.qcow2,format=qcow2,if=virtio",
		"hostfwd=tcp:127.0.0.1:2222-:22",
		"-display vnc=127.0.0.1:0",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in test VM args:\n%s", want, joined)
		}
	}

	opts.DisplayMode = "serial"
	opts.UseKVM = false
	opts.SSHPort = 0
	serialArgs, err := BuildTestVMQemuArgs(opts, "raw", "/a/OVMF_CODE.fd", "/tmp/vars.fd")
	if err != nil {
		t.Fatal(err)
	}
	sJoined := strings.Join(serialArgs, " ")
	if !strings.Contains(sJoined, "-accel tcg -cpu max") || !strings.Contains(sJoined, "-nographic") || strings.Contains(sJoined, "hostfwd=") {
		t.Errorf("unexpected serial TCG args:\n%s", sJoined)
	}

	opts.DisplayMode = "graphical"
	opts.PersistWrites = true
	gfxArgs, err := BuildTestVMQemuArgs(opts, "raw", "/a/OVMF_CODE.fd", "/tmp/vars.fd")
	if err != nil {
		t.Fatal(err)
	}
	gJoined := strings.Join(gfxArgs, " ")
	if !strings.Contains(gJoined, "-display default") || strings.Contains(gJoined, "-snapshot") {
		t.Errorf("unexpected persistent graphical args: %s", gJoined)
	}
}

func TestListBootableDisksFiltersOSAndDetectsEFI(t *testing.T) {
	sysBlock := t.TempDir()
	udevDir := t.TempDir()
	mountsPath := filepath.Join(t.TempDir(), "mounts")

	// OS NVMe disk (protected via /sysroot)
	createFakeBlock(t, sysBlock, "nvme0n1", "pci/nvme0", "0", "1000000", "NVMe", "OS")
	// Non-OS SATA disk with EFI partition detected via udev PART_ENTRY_TYPE GUID
	createFakeBlock(t, sysBlock, "sdb", "pci/sata0", "0", "2000000", "ATA", "EFISpare")
	sdb1 := filepath.Join(sysBlock, "sdb", "sdb1")
	_ = os.MkdirAll(sdb1, 0o755)
	_ = os.WriteFile(filepath.Join(sdb1, "uevent"), []byte("MAJOR=8\nMINOR=17\n"), 0o644)
	_ = os.WriteFile(filepath.Join(udevDir, "b8:17"), []byte("E:ID_PART_ENTRY_TYPE=c12a7328-f81f-11d2-ba4b-00a0c93ec93b\n"), 0o644)
	// Non-OS USB stick (no EFI metadata)
	createFakeBlock(t, sysBlock, "sdc", "pci/usb1/1-1", "1", "31250000", "SanDisk", "Stick")
	// Non-OS SATA disk with NO EFI and NOT USB (must be excluded)
	createFakeBlock(t, sysBlock, "sdd", "pci/sata1", "0", "2000000", "ATA", "DataOnly")
	// Non-OS SATA disk with EFI PARTNAME fallback but active dm holder (must be excluded)
	createFakeBlock(t, sysBlock, "sde", "pci/sata2", "0", "2000000", "ATA", "LuksEFI")
	_ = os.MkdirAll(filepath.Join(sysBlock, "sde", "sde1", "holders"), 0o755)
	_ = os.WriteFile(filepath.Join(sysBlock, "sde", "sde1", "uevent"), []byte("PARTNAME=EFI system partition\n"), 0o644)
	_ = os.WriteFile(filepath.Join(sysBlock, "sde", "sde1", "holders", "dm-0"), nil, 0o644)

	if err := os.WriteFile(mountsPath, []byte(mountInfoLine(1, "/sysroot", "/dev/nvme0n1p3", "btrfs")), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := listBootableDisksFrom(sysBlock, mountsPath, udevDir)
	if err != nil {
		t.Fatalf("listBootableDisksFrom failed: %v", err)
	}
	if len(got) != 2 || got[0].Path != "/dev/sdb" || got[1].Path != "/dev/sdc" {
		t.Fatalf("expected [/dev/sdb /dev/sdc], got %+v", got)
	}
	if !got[0].HasEFI || got[0].IsUSB {
		t.Errorf("unexpected flags on sdb: %+v", got[0])
	}
	if !got[1].IsUSB {
		t.Errorf("unexpected flags on sdc: %+v", got[1])
	}
}

func TestValidateBootableDiskRejectsPersistWrites(t *testing.T) {
	if _, err := validateBootableDisk(TestVMOptions{ImagePath: "/dev/sdc", PersistWrites: true}, t.TempDir(), "", ""); err == nil {
		t.Fatal("expected error for PersistWrites on physical drive")
	}
}

func TestStreamSerialOutputCapsLongLine(t *testing.T) {
	huge := strings.Repeat("x", maxSerialLineBytes+500)
	var got []string
	streamSerialOutput(strings.NewReader(huge), 5*time.Second, func(line string) {
		got = append(got, line)
	})
	if len(got) < 2 || len(got[0]) != maxSerialLineBytes || len(got[1]) != 500 {
		t.Fatalf("expected split at %d bytes, got lens: %d", maxSerialLineBytes, len(got))
	}
}

func TestValidateTestVMOptionsExtended(t *testing.T) {
	dir := t.TempDir()
	qcow := filepath.Join(dir, "m.qcow2")
	_ = os.WriteFile(qcow, []byte("x"), 0o644)
	share := filepath.Join(dir, "share")
	_ = os.Mkdir(share, 0o755)

	origLookPath := hostLookPath
	defer func() { hostLookPath = origLookPath }()
	hostLookPath = func(name string) (string, error) {
		if name == "swtpm" {
			return "/usr/bin/swtpm", nil
		}
		return "", errors.New("not found")
	}

	for _, tc := range []struct {
		name string
		opts TestVMOptions
		want bool // wantErr
	}{
		{"gtk+virgl+pipewire+share+tpm", TestVMOptions{ImagePath: qcow, MemoryGiB: 4, CPUs: 2, DisplayMode: "gtk", GPUModel: "virtio-vga-gl", NetworkMode: "bridge", BridgeName: "virbr0", AudioBackend: "pipewire", SharedDir: share, USBTablet: true, EnableTPM: true}, false},
		{"spice+spice audio", TestVMOptions{ImagePath: qcow, MemoryGiB: 4, CPUs: 2, DisplayMode: "spice", GPUModel: "qxl", AudioBackend: "spice"}, false},
		{"spice audio without spice display", TestVMOptions{ImagePath: qcow, MemoryGiB: 4, CPUs: 2, DisplayMode: "gtk", AudioBackend: "spice"}, true},
		{"bad gpu", TestVMOptions{ImagePath: qcow, MemoryGiB: 4, CPUs: 2, DisplayMode: "gtk", GPUModel: "bogus"}, true},
		{"bad network", TestVMOptions{ImagePath: qcow, MemoryGiB: 4, CPUs: 2, DisplayMode: "gtk", NetworkMode: "bogus"}, true},
		{"bad bridge", TestVMOptions{ImagePath: qcow, MemoryGiB: 4, CPUs: 2, DisplayMode: "gtk", NetworkMode: "bridge", BridgeName: "bad/name"}, true},
		{"bad audio", TestVMOptions{ImagePath: qcow, MemoryGiB: 4, CPUs: 2, DisplayMode: "gtk", AudioBackend: "bogus"}, true},
		{"missing share dir", TestVMOptions{ImagePath: qcow, MemoryGiB: 4, CPUs: 2, DisplayMode: "gtk", SharedDir: filepath.Join(dir, "nope")}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateTestVMOptions(tc.opts)
			if (err != nil) != tc.want {
				t.Fatalf("err=%v, wantErr=%v", err, tc.want)
			}
		})
	}

	hostLookPath = func(string) (string, error) { return "", errors.New("missing") }
	if _, err := ValidateTestVMOptions(TestVMOptions{ImagePath: qcow, MemoryGiB: 4, CPUs: 2, DisplayMode: "serial", EnableTPM: true}); err == nil {
		t.Fatal("expected error when swtpm is missing")
	}
	if _, _, err := startSwtpm(context.Background(), "/usr/bin/swtpm", "/tmp/a,b", "/tmp/s.sock"); err == nil {
		t.Fatal("expected error when swtpm state dir contains comma")
	}
}

func TestBuildTestVMQemuArgsExtended(t *testing.T) {
	share := t.TempDir()
	base := TestVMOptions{
		ImagePath:        "/tmp/test.qcow2",
		MemoryGiB:        4,
		CPUs:             2,
		UseKVM:           true,
		DisplayMode:      "gtk",
		GPUModel:         "virtio-vga-gl",
		NetworkMode:      "bridge",
		BridgeName:       "virbr0",
		bridgeHelperPath: "/usr/libexec/qemu-bridge-helper",
		AudioBackend:     "pipewire",
		SharedDir:        share,
		USBTablet:        true,
		tpmSocketPath:    "/tmp/swtpm.sock",
	}
	args, err := BuildTestVMQemuArgs(base, "qcow2", "/tmp/OVMF_CODE.fd", "/tmp/OVMF_VARS.fd")
	if err != nil {
		t.Fatalf("BuildTestVMQemuArgs: %v", err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-netdev bridge,id=net0,br=virbr0,helper=/usr/libexec/qemu-bridge-helper",
		"-device virtio-vga-gl",
		"-display gtk,gl=on",
		"-device qemu-xhci -device usb-tablet",
		"-audiodev pipewire,id=snd0",
		"-device ich9-intel-hda",
		"-device hda-duplex,audiodev=snd0",
		"mount_tag=hostshare",
		"-chardev socket,id=chrtpm,path=/tmp/swtpm.sock",
		"-tpmdev emulator,id=tpm0,chardev=chrtpm",
		"-device tpm-crb,tpmdev=tpm0",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in args:\n%s", want, joined)
		}
	}

	offline := base
	offline.NetworkMode = "none"
	offline.DisplayMode = "spice"
	offline.AudioBackend = "spice"
	offline.tpmSocketPath = ""
	args, err = BuildTestVMQemuArgs(offline, "qcow2", "/tmp/OVMF_CODE.fd", "/tmp/OVMF_VARS.fd")
	if err != nil {
		t.Fatalf("BuildTestVMQemuArgs(spice): %v", err)
	}
	joined = strings.Join(args, " ")
	for _, want := range []string{
		"-nic none",
		"-spice port=5930,addr=127.0.0.1,disable-ticketing=on",
		"-display egl-headless",
		"-audiodev spice,id=snd0",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("spice args missing %q:\n%s", want, joined)
		}
	}

	vncGL := base
	vncGL.DisplayMode = "vnc"
	vncGL.AudioBackend = "none"
	vncGL.tpmSocketPath = ""
	args, err = BuildTestVMQemuArgs(vncGL, "qcow2", "/tmp/OVMF_CODE.fd", "/tmp/OVMF_VARS.fd")
	if err != nil {
		t.Fatalf("BuildTestVMQemuArgs(vncGL): %v", err)
	}
	joined = strings.Join(args, " ")
	if !strings.Contains(joined, "-display egl-headless -vnc 127.0.0.1:0") {
		t.Errorf("expected egl-headless + -vnc for virgl vnc:\n%s", joined)
	}
}

func TestTestVMRunner_SendInput(t *testing.T) {
	r := NewTestVMRunner(AssetPaths{})
	if err := r.SendInput("ls\n"); err == nil {
		t.Fatal("expected error when no serial VM is running")
	}

	pr, pw := io.Pipe()
	defer pr.Close()
	r.mu.Lock()
	r.stdin = pw
	r.mu.Unlock()

	done := make(chan string, 1)
	go func() {
		buf := make([]byte, 32)
		n, _ := pr.Read(buf)
		done <- string(buf[:n])
	}()

	if err := r.SendInput("root\n"); err != nil {
		t.Fatalf("SendInput: %v", err)
	}
	if got := <-done; got != "root\n" {
		t.Fatalf("got %q, want %q", got, "root\n")
	}

	_, cancel := context.WithCancel(context.Background())
	r.finish(cancel)
	if err := r.SendInput("x"); err == nil {
		t.Fatal("expected error after finish closes stdin")
	}
}
