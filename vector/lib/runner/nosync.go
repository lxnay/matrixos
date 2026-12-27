package runner

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	bpfLD  = 0x00
	bpfJMP = 0x05
	bpfRET = 0x06
	bpfW   = 0x00
	bpfABS = 0x20
	bpfJEQ = 0x10
	bpfK   = 0x00

	seccompDataOffsetNR   = 0
	seccompDataOffsetArch = 4

	seccompSetModeFilter   = 1
	seccompFilterFlagTsync = 1

	seccompRetAllow = 0x7fff0000
	seccompRetErrno = 0x00050000
)

// ErrNoSyncUnsupportedArch is returned when no seccomp no-sync syscall table
// is registered for runtime.GOARCH.
var ErrNoSyncUnsupportedArch = errors.New("no-sync seccomp filter unsupported on this architecture")

// NoSyncArchSpec describes one Linux audit architecture and the sync syscall
// numbers to short-circuit to 0 (success) via seccomp-bpf.
// msync is intentionally excluded to preserve MS_INVALIDATE semantics.
type NoSyncArchSpec struct {
	Name      string
	AuditArch uint32
	Syscalls  []uint32
}

// Add new architectures here (e.g. riscv64, ppc64le) as needed.
var noSyncArchTable = map[string][]NoSyncArchSpec{
	"amd64": {
		{
			Name:      "x86_64",
			AuditArch: unix.AUDIT_ARCH_X86_64,
			Syscalls: []uint32{
				74,  // fsync
				75,  // fdatasync
				162, // sync
				277, // sync_file_range
				306, // syncfs
			},
		},
		{
			Name:      "i386",
			AuditArch: unix.AUDIT_ARCH_I386,
			Syscalls: []uint32{
				36,  // sync
				118, // fsync
				148, // fdatasync
				314, // sync_file_range
				344, // syncfs
			},
		},
	},
	"arm64": {
		{
			Name:      "aarch64",
			AuditArch: unix.AUDIT_ARCH_AARCH64,
			Syscalls: []uint32{
				81,  // sync
				82,  // fsync
				83,  // fdatasync
				84,  // sync_file_range
				267, // syncfs
			},
		},
		{
			Name:      "arm",
			AuditArch: unix.AUDIT_ARCH_ARM,
			Syscalls: []uint32{
				36,  // sync
				118, // fsync
				148, // fdatasync
				341, // sync_file_range2
				373, // syncfs
			},
		},
	},
}

// NoSyncArchSpecsForGOARCH returns a defensive copy of the registered seccomp
// no-sync architecture specs for goarch.
func NoSyncArchSpecsForGOARCH(goarch string) ([]NoSyncArchSpec, bool) {
	src, ok := noSyncArchTable[goarch]
	if !ok {
		return nil, false
	}
	out := make([]NoSyncArchSpec, len(src))
	for i, s := range src {
		syscalls := make([]uint32, len(s.Syscalls))
		copy(syscalls, s.Syscalls)
		out[i] = NoSyncArchSpec{
			Name:      s.Name,
			AuditArch: s.AuditArch,
			Syscalls:  syscalls,
		}
	}
	return out, true
}

func bpfStmt(code uint16, k uint32) unix.SockFilter {
	return unix.SockFilter{Code: code, K: k}
}

func bpfJump(code uint16, k uint32, jt, jf uint8) unix.SockFilter {
	return unix.SockFilter{Code: code, Jt: jt, Jf: jf, K: k}
}

// BuildNoSyncBPF compiles a classic BPF seccomp filter that returns success (0)
// for every (arch, syscall) pair in specs and allows all other syscalls and
// architectures.
func BuildNoSyncBPF(specs []NoSyncArchSpec) ([]unix.SockFilter, error) {
	if len(specs) == 0 {
		return nil, errors.New("no architecture specs provided")
	}
	for _, s := range specs {
		if len(s.Syscalls) == 0 {
			return nil, fmt.Errorf("architecture %q has no syscalls", s.Name)
		}
	}

	// Layout:
	//   [0]      LD arch
	//   For each spec:
	//     JEQ spec.AuditArch, jt=0, jf=len(spec.Syscalls)+2
	//     LD nr
	//     For each nr (i = 0..n-1):
	//       JEQ nr, jt=toNoop, jf=0
	//     RET ALLOW (fallthrough if arch matched but nr did not)
	//   RET ALLOW   (unknown arch)
	//   RET ERRNO|0 (matched sync syscall)
	total := 1 + 2 // initial LD arch + trailing allow + trailing errno(0)
	for _, s := range specs {
		total += 1 + 1 + len(s.Syscalls) + 1 // JEQ arch + LD nr + JEQs + RET allow
	}
	allowIdx := total - 2
	noopIdx := total - 1

	insns := make([]unix.SockFilter, 0, total)
	insns = append(insns, bpfStmt(bpfLD|bpfW|bpfABS, seccompDataOffsetArch))

	for _, s := range specs {
		skipBlock := len(s.Syscalls) + 2 // LD nr + JEQs + RET allow
		if skipBlock > math.MaxUint8 {
			return nil, fmt.Errorf("architecture %q jump offset %d exceeds BPF uint8 limit", s.Name, skipBlock)
		}
		insns = append(insns, bpfJump(bpfJMP|bpfJEQ|bpfK, s.AuditArch, 0, uint8(skipBlock)))
		insns = append(insns, bpfStmt(bpfLD|bpfW|bpfABS, seccompDataOffsetNR))
		for _, nr := range s.Syscalls {
			curIdx := len(insns)
			jt := noopIdx - (curIdx + 1)
			if jt < 0 || jt > math.MaxUint8 {
				return nil, fmt.Errorf("syscall %d on %q jump offset %d exceeds BPF uint8 limit", nr, s.Name, jt)
			}
			insns = append(insns, bpfJump(bpfJMP|bpfJEQ|bpfK, nr, uint8(jt), 0))
		}
		insns = append(insns, bpfStmt(bpfRET|bpfK, seccompRetAllow))
	}

	if len(insns) != allowIdx {
		return nil, fmt.Errorf("internal BPF layout mismatch: got %d, want %d", len(insns), allowIdx)
	}
	insns = append(insns, bpfStmt(bpfRET|bpfK, seccompRetAllow))
	insns = append(insns, bpfStmt(bpfRET|bpfK, seccompRetErrno|0))
	return insns, nil
}

func applySeccompNoSyncProg(prog *unix.SockFprog) error {
	r1, _, errno := unix.Syscall(
		unix.SYS_SECCOMP,
		seccompSetModeFilter,
		seccompFilterFlagTsync,
		uintptr(unsafe.Pointer(prog)),
	)
	if errno != 0 {
		return errno
	}
	if r1 != 0 {
		return fmt.Errorf("seccomp TSYNC failed to synchronize thread tid %d", r1)
	}
	return nil
}

// ApplyNoSyncSeccomp installs a process-wide (TSYNC) seccomp-bpf filter that
// turns sync syscalls into no-ops returning 0 for runtime.GOARCH.
func ApplyNoSyncSeccomp() error {
	specs, ok := NoSyncArchSpecsForGOARCH(runtime.GOARCH)
	if !ok {
		return ErrNoSyncUnsupportedArch
	}
	insns, err := BuildNoSyncBPF(specs)
	if err != nil {
		return err
	}
	prog := unix.SockFprog{
		Len:    uint16(len(insns)),
		Filter: &insns[0],
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer runtime.KeepAlive(insns)

	err = applySeccompNoSyncProg(&prog)
	if errors.Is(err, unix.EACCES) {
		if prErr := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); prErr != nil {
			return fmt.Errorf("prctl(PR_SET_NO_NEW_PRIVS) failed: %w", prErr)
		}
		err = applySeccompNoSyncProg(&prog)
	}
	return err
}
