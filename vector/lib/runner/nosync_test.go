package runner

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

// evalBPF executes a classic seccomp BPF program on (arch, nr).
func evalBPF(t *testing.T, insns []unix.SockFilter, arch, nr uint32) uint32 {
	t.Helper()
	var acc uint32
	pc := 0
	for steps := 0; steps < len(insns)+1; steps++ {
		if pc >= len(insns) {
			t.Fatalf("BPF pc out of range: %d (len=%d)", pc, len(insns))
		}
		in := insns[pc]
		switch in.Code {
		case bpfLD | bpfW | bpfABS:
			switch in.K {
			case seccompDataOffsetArch:
				acc = arch
			case seccompDataOffsetNR:
				acc = nr
			default:
				t.Fatalf("unexpected BPF load offset: %d", in.K)
			}
			pc++
		case bpfJMP | bpfJEQ | bpfK:
			if acc == in.K {
				pc += 1 + int(in.Jt)
			} else {
				pc += 1 + int(in.Jf)
			}
		case bpfRET | bpfK:
			return in.K
		default:
			t.Fatalf("unexpected BPF opcode: 0x%x", in.Code)
		}
	}
	t.Fatal("BPF evaluation exceeded instruction count")
	return 0
}

func TestBuildNoSyncBPF_Validation(t *testing.T) {
	if _, err := BuildNoSyncBPF(nil); err == nil {
		t.Error("expected error for nil specs")
	}
	if _, err := BuildNoSyncBPF([]NoSyncArchSpec{{Name: "empty", AuditArch: 1}}); err == nil {
		t.Error("expected error for empty syscall list")
	}
}

func TestNoSyncArchSpecsDefensiveCopy(t *testing.T) {
	specs, ok := NoSyncArchSpecsForGOARCH("amd64")
	if !ok || len(specs) == 0 {
		t.Fatal("expected amd64 specs")
	}
	orig := specs[0].Syscalls[0]
	specs[0].Syscalls[0] = 99999
	fresh, _ := NoSyncArchSpecsForGOARCH("amd64")
	if fresh[0].Syscalls[0] != orig {
		t.Fatalf("table mutated through returned slice: got %d, want %d", fresh[0].Syscalls[0], orig)
	}
}

func TestBuildNoSyncBPF_Semantics(t *testing.T) {
	for _, goarch := range []string{"amd64", "arm64"} {
		t.Run(goarch, func(t *testing.T) {
			specs, ok := NoSyncArchSpecsForGOARCH(goarch)
			if !ok {
				t.Fatalf("missing specs for %s", goarch)
			}
			insns, err := BuildNoSyncBPF(specs)
			if err != nil {
				t.Fatalf("BuildNoSyncBPF(%s): %v", goarch, err)
			}
			for _, spec := range specs {
				for _, nr := range spec.Syscalls {
					if got := evalBPF(t, insns, spec.AuditArch, nr); got != seccompRetErrno|0 {
						t.Errorf("%s/%s nr=%d: got 0x%x, want 0x%x", goarch, spec.Name, nr, got, seccompRetErrno|0)
					}
				}
				// Unrelated syscall (close/exit-range) must be allowed.
				if got := evalBPF(t, insns, spec.AuditArch, 3); got != seccompRetAllow {
					t.Errorf("%s/%s nr=3: got 0x%x, want ALLOW", goarch, spec.Name, got)
				}
			}
			// Unknown architecture must be allowed.
			if got := evalBPF(t, insns, 0xDEADBEEF, 74); got != seccompRetAllow {
				t.Errorf("%s unknown arch: got 0x%x, want ALLOW", goarch, got)
			}
		})
	}

	// Cross-arch safety: on amd64, syscall 74 is fsync on x86_64 but sethostname on i386.
	specs, _ := NoSyncArchSpecsForGOARCH("amd64")
	insns, err := BuildNoSyncBPF(specs)
	if err != nil {
		t.Fatal(err)
	}
	if got := evalBPF(t, insns, unix.AUDIT_ARCH_I386, 74); got != seccompRetAllow {
		t.Fatalf("i386 syscall 74 (sethostname) must be ALLOWED, got 0x%x", got)
	}
	if got := evalBPF(t, insns, unix.AUDIT_ARCH_X86_64, 74); got != seccompRetErrno|0 {
		t.Fatalf("x86_64 syscall 74 (fsync) must return ERRNO|0, got 0x%x", got)
	}
}

func TestApplyNoSyncSeccomp_Subprocess(t *testing.T) {
	if os.Getenv("MATRIXOS_TEST_NOSYNC_CHILD") == "1" {
		if err := ApplyNoSyncSeccomp(); err != nil {
			if errors.Is(err, ErrNoSyncUnsupportedArch) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EPERM) {
				os.Exit(0)
			}
			os.Stderr.WriteString("ApplyNoSyncSeccomp failed: " + err.Error() + "\n")
			os.Exit(2)
		}
		if err := unix.Fsync(99999); err != nil {
			os.Stderr.WriteString("expected fsync(99999) == nil, got: " + err.Error() + "\n")
			os.Exit(3)
		}
		if err := unix.Fdatasync(99999); err != nil {
			os.Stderr.WriteString("expected fdatasync(99999) == nil, got: " + err.Error() + "\n")
			os.Exit(4)
		}
		if err := unix.Syncfs(99999); err != nil {
			os.Stderr.WriteString("expected syncfs(99999) == nil, got: " + err.Error() + "\n")
			os.Exit(5)
		}
		if err := unix.SyncFileRange(99999, 0, 0, 0); err != nil {
			os.Stderr.WriteString("expected sync_file_range(99999) == nil, got: " + err.Error() + "\n")
			os.Exit(6)
		}
		if err := unix.Close(99999); !errors.Is(err, unix.EBADF) {
			os.Stderr.WriteString("expected close(99999) == EBADF, got: " + err.Error() + "\n")
			os.Exit(7)
		}
		os.Exit(0)
	}

	if _, ok := NoSyncArchSpecsForGOARCH(runtime.GOARCH); !ok {
		t.Skipf("unsupported GOARCH %s", runtime.GOARCH)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestApplyNoSyncSeccomp_Subprocess$")
	cmd.Env = append(os.Environ(), "MATRIXOS_TEST_NOSYNC_CHILD=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child failed: %v\noutput:\n%s", err, string(out))
	}
}
