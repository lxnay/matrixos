package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFakeQemuImgStub(t *testing.T, dir string, argsLog string, fail bool) string {
	t.Helper()
	script := "#!/bin/sh\n"
	if argsLog != "" {
		script += "printf '%s\\n' \"$@\" > '" + argsLog + "'\n"
	}
	if fail {
		script += "echo 'simulated qemu-img failure' >&2\nexit 1\n"
	} else {
		script += "eval \"dst=\\${$#}\"\nprintf 'fake-qcow2-payload' > \"$dst\"\n"
	}
	p := filepath.Join(dir, "qemu-img-stub")
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPreviewAndValidateConvertOptions(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}

	rawImg := filepath.Join(dir, "matrixos.img")
	if err := os.WriteFile(rawImg, []byte("raw"), 0o644); err != nil {
		t.Fatal(err)
	}
	zstImg := filepath.Join(dir, "matrixos.img.zst")
	if err := os.WriteFile(zstImg, []byte("zst"), 0o644); err != nil {
		t.Fatal(err)
	}
	zstdImg := filepath.Join(dir, "matrixos.img.zstd")
	if err := os.WriteFile(zstdImg, []byte("zstd"), 0o644); err != nil {
		t.Fatal(err)
	}
	xzImg := filepath.Join(dir, "matrixos.img.xz")
	if err := os.WriteFile(xzImg, []byte("xz"), 0o644); err != nil {
		t.Fatal(err)
	}
	qcowImg := filepath.Join(dir, "matrixos.img.qcow2")
	if err := os.WriteFile(qcowImg, []byte("q"), 0o644); err != nil {
		t.Fatal(err)
	}

	p := PreviewConvertOutput(rawImg, outDir)
	if p.Error != "" || p.Exists || p.OutputPath != filepath.Join(outDir, "matrixos.img.qcow2") {
		t.Fatalf("unexpected preview for raw img: %+v", p)
	}
	for _, src := range []string{zstImg, zstdImg, xzImg} {
		p = PreviewConvertOutput(src, outDir)
		if p.Error != "" || p.Exists || p.OutputPath != filepath.Join(outDir, "matrixos.img.qcow2") {
			t.Fatalf("unexpected preview for %s: %+v", src, p)
		}
	}
	if p := PreviewConvertOutput(qcowImg, outDir); p.Error == "" {
		t.Fatalf("expected error for .qcow2 source, got %+v", p)
	}
	if p := PreviewConvertOutput("/dev/sdb", outDir); p.Error == "" {
		t.Fatalf("expected error for physical disk, got %+v", p)
	}

	symOut := filepath.Join(dir, "sym-out")
	if err := os.Symlink(outDir, symOut); err != nil {
		t.Fatal(err)
	}
	if p := PreviewConvertOutput(rawImg, symOut); p.Error == "" {
		t.Fatalf("expected error for symlinked output dir, got %+v", p)
	}

	if _, err := ValidateConvertOptions(ConvertOptions{ImagePath: rawImg, OutputDir: outDir}, ""); err == nil {
		t.Fatal("expected error when qemu-img path is empty")
	}

	// Existing output blocks without Overwrite, succeeds with Overwrite.
	dst := filepath.Join(outDir, "matrixos.img.qcow2")
	if err := os.WriteFile(dst, []byte("existing"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateConvertOptions(ConvertOptions{ImagePath: rawImg, OutputDir: outDir}, "/bin/true"); err == nil {
		t.Fatal("expected overwrite protection error")
	}
	got, err := ValidateConvertOptions(ConvertOptions{ImagePath: rawImg, OutputDir: outDir, Overwrite: true}, "/bin/true")
	if err != nil || got != dst {
		t.Fatalf("ValidateConvertOptions(Overwrite=true) = (%q, %v), want (%q, nil)", got, err, dst)
	}
}

func TestConvertRunner_CompressedSuccessAndFailureCleanup(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "out")
	cacheDir := filepath.Join(dir, "cache")
	argsLog := filepath.Join(dir, "args.txt")
	stub := writeFakeQemuImgStub(t, dir, argsLog, false)

	var gzBuf bytes.Buffer
	zw := gzip.NewWriter(&gzBuf)
	_, _ = zw.Write([]byte("synthetic-raw-bytes"))
	_ = zw.Close()
	srcGz := filepath.Join(dir, "demo.img.gz")
	if err := os.WriteFile(srcGz, gzBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	conv := NewConvertRunner(AssetPaths{QemuImgBin: stub})
	var lines []string
	res := conv.Run(context.Background(), ConvertOptions{
		ImagePath: srcGz,
		OutputDir: outDir,
		CacheDir:  cacheDir,
		Compress:  true,
		Overwrite: false,
	}, func(l string) { lines = append(lines, l) })
	if !res.Success {
		t.Fatalf("ConvertRunner.Run failed: %+v", res)
	}
	wantDst := filepath.Join(outDir, "demo.img.qcow2")
	if res.OutputPath != wantDst || res.Sha256Path != wantDst+".sha256" || res.SizeBytes == 0 {
		t.Fatalf("unexpected ConvertResult: %+v", res)
	}
	argsData, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	gotArgs := strings.Split(strings.TrimSpace(string(argsData)), "\n")
	if len(gotArgs) != 9 || gotArgs[0] != "convert" || gotArgs[2] != "raw" || gotArgs[3] != "-c" || gotArgs[4] != "-O" || gotArgs[5] != "qcow2" || gotArgs[6] != "-p" {
		t.Fatalf("unexpected qemu-img args: %v", gotArgs)
	}
	if _, err := os.Stat(res.Sha256Path); err != nil {
		t.Fatalf("expected sha256 file: %v", err)
	}

	// Failure leaves no temp .convert-*.qcow2.tmp behind.
	failDir := filepath.Join(dir, "fail-out")
	failStub := writeFakeQemuImgStub(t, dir, "", true)
	failConv := NewConvertRunner(AssetPaths{QemuImgBin: failStub})
	fres := failConv.Run(context.Background(), ConvertOptions{
		ImagePath: srcGz,
		OutputDir: failDir,
		CacheDir:  cacheDir,
		Compress:  false,
	}, nil)
	if fres.Success || !strings.Contains(fres.Error, "qemu-img failed") {
		t.Fatalf("expected qemu-img failure, got %+v", fres)
	}
	entries, err := os.ReadDir(failDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected temp files cleaned up on failure, found %v", entries)
	}
}

func TestConvertRunner_OverwriteCancelSymlinkShaAndLeadingDash(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	argsLog := filepath.Join(dir, "args.txt")
	stub := writeFakeQemuImgStub(t, dir, argsLog, false)

	// 1. Overwrite=true replaces existing QCOW2 and updates .sha256 atomically.
	src := filepath.Join(dir, "demo.img")
	if err := os.WriteFile(src, []byte("raw"), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(outDir, "demo.img.qcow2")
	sha := dst + ".sha256"
	if err := os.WriteFile(dst, []byte("old-qcow2"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sha, []byte("old-hash  demo.img.qcow2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	conv := NewConvertRunner(AssetPaths{QemuImgBin: stub})
	res := conv.Run(context.Background(), ConvertOptions{ImagePath: src, OutputDir: outDir, Overwrite: true}, nil)
	if !res.Success || res.Cancelled || res.OutputPath != dst {
		t.Fatalf("overwrite run failed: %+v", res)
	}
	if data, _ := os.ReadFile(dst); string(data) != "fake-qcow2-payload" {
		t.Fatalf("unexpected dst contents: %q", string(data))
	}
	if data, _ := os.ReadFile(sha); !strings.HasSuffix(string(data), "  demo.img.qcow2\n") || strings.HasPrefix(string(data), "old-hash") {
		t.Fatalf("unexpected sha contents: %q", string(data))
	}

	// 2. Symlinked .sha256 is refused before modifying dst.
	_ = os.Remove(sha)
	target := filepath.Join(dir, "victim.txt")
	_ = os.WriteFile(target, []byte("keep"), 0o644)
	if err := os.Symlink(target, sha); err != nil {
		t.Fatal(err)
	}
	if p := PreviewConvertOutput(src, outDir); p.Error == "" {
		t.Fatalf("expected symlinked .sha256 error, got %+v", p)
	}
	sres := conv.Run(context.Background(), ConvertOptions{ImagePath: src, OutputDir: outDir, Overwrite: true}, nil)
	if sres.Success {
		t.Fatalf("expected failure on symlinked .sha256, got %+v", sres)
	}
	if v, _ := os.ReadFile(target); string(v) != "keep" {
		t.Fatalf("symlink victim was modified: %q", string(v))
	}
	_ = os.Remove(sha)

	// 3. Cancellation returns Cancelled=true, Success=false, and empty OutputPath.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	cres := conv.Run(cancelCtx, ConvertOptions{ImagePath: src, OutputDir: outDir, Overwrite: true}, nil)
	if cres.Success || !cres.Cancelled || cres.OutputPath != "" {
		t.Fatalf("expected Cancelled=true, Success=false, empty OutputPath, got %+v", cres)
	}

	// 4. Relative leading-dash filename is normalized to an absolute path.
	dashName := "-disk.img"
	dashFile := filepath.Join(dir, dashName)
	if err := os.WriteFile(dashFile, []byte("raw"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(oldWD) }()
	dres := conv.Run(context.Background(), ConvertOptions{ImagePath: dashName, OutputDir: outDir}, nil)
	if !dres.Success {
		t.Fatalf("leading-dash run failed: %+v", dres)
	}
	argsData, _ := os.ReadFile(argsLog)
	gotArgs := strings.Split(strings.TrimSpace(string(argsData)), "\n")
	if len(gotArgs) < 2 || !filepath.IsAbs(gotArgs[len(gotArgs)-2]) {
		t.Fatalf("expected absolute source path passed to qemu-img, got %v", gotArgs)
	}
}

func TestResolveBundledBinary_QemuImg(t *testing.T) {
	appDir := t.TempDir()
	binDir := filepath.Join(appDir, "usr", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(binDir, "matrixos-qemu-img")
	if err := os.WriteFile(want, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APPDIR", appDir)
	if got := resolveBundledBinary("matrixos-qemu-img", "qemu-img"); got != want {
		t.Fatalf("resolveBundledBinary = %q, want %q", got, want)
	}
	wantZstd := filepath.Join(binDir, "matrixos-zstd")
	if err := os.WriteFile(wantZstd, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := resolveBundledBinary("matrixos-zstd", "zstd"); got != wantZstd {
		t.Fatalf("resolveBundledBinary(zstd) = %q, want %q", got, wantZstd)
	}
}

func TestAppConvertMutualExclusion(t *testing.T) {
	dir := t.TempDir()
	rawImg := filepath.Join(dir, "disk.img")
	if err := os.WriteFile(rawImg, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	stub := writeFakeQemuImgStub(t, dir, "", false)
	a := NewApp()
	a.assets.QemuImgBin = stub
	a.converter.assets.QemuImgBin = stub
	a.startup(context.Background())
	defer a.shutdown(context.Background())

	_, cancelVM, ok := a.testVM.tryStart(context.Background())
	if !ok {
		t.Fatal("failed to start mock testVM")
	}
	if err := a.StartConvertQCOW2(ConvertOptions{ImagePath: rawImg, OutputDir: dir}); err == nil || !strings.Contains(err.Error(), "Boot & Test") {
		a.testVM.finish(cancelVM)
		t.Fatalf("expected busy error while testVM running, got %v", err)
	}
	a.testVM.finish(cancelVM)

	_, cancelConv, ok := a.converter.tryStart(context.Background())
	if !ok {
		t.Fatal("failed to start mock converter")
	}
	defer a.converter.finish(cancelConv)
	if err := a.StartTestVM(TestVMOptions{ImagePath: rawImg, DisplayMode: "serial", MemoryGiB: 2, CPUs: 1}); err == nil || !strings.Contains(err.Error(), "QCOW2") {
		t.Fatalf("expected busy error while converter running, got %v", err)
	}
	cfg := DefaultConfig()
	cfg.OutputDir = dir
	cfg.CacheDir = filepath.Join(dir, "cache")
	if err := a.StartClean(CleanRequest{Config: cfg, Targets: []string{"host-images"}}); err == nil || !strings.Contains(err.Error(), "QCOW2") {
		t.Fatalf("expected clean busy error while converter running, got %v", err)
	}
}
