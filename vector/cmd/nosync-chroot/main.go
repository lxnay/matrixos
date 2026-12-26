// nosync-chroot enters a chroot with a seccomp-bpf filter that turns sync
// syscalls (fsync, fdatasync, sync, syncfs, sync_file_range) into no-ops.
// Built as a standalone binary so build/init/init.sh never invokes vector
// recursively inside vector.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"golang.org/x/sys/unix"

	"matrixos/vector/lib/runner"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintf(os.Stderr, "Usage: %s <chroot_dir> <target_exec> [args...]\n", os.Args[0])
		os.Exit(2)
	}
	chrootDir := os.Args[1]
	targetExec := os.Args[2]
	argv := append([]string{targetExec}, os.Args[3:]...)

	runtime.LockOSThread()

	if err := unix.Chroot(chrootDir); err != nil {
		fmt.Fprintf(os.Stderr, "nosync-chroot: chroot %s failed: %v\n", chrootDir, err)
		os.Exit(1)
	}
	if err := unix.Chdir("/"); err != nil {
		fmt.Fprintf(os.Stderr, "nosync-chroot: chdir / failed: %v\n", err)
		os.Exit(1)
	}

	resolved := targetExec
	if !strings.Contains(targetExec, "/") {
		p, err := exec.LookPath(targetExec)
		if err != nil {
			fmt.Fprintf(os.Stderr, "nosync-chroot: command not found: %s: %v\n", targetExec, err)
			os.Exit(127)
		}
		resolved = p
	}

	if err := runner.ApplyNoSyncSeccomp(); err != nil {
		if errors.Is(err, runner.ErrNoSyncUnsupportedArch) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EPERM) {
			fmt.Fprintf(os.Stderr, "WARNING: nosync-chroot: %v; continuing with normal fsync.\n", err)
		} else {
			fmt.Fprintf(os.Stderr, "nosync-chroot: failed to install seccomp no-sync filter: %v\n", err)
			os.Exit(1)
		}
	}

	if err := unix.Exec(resolved, argv, os.Environ()); err != nil {
		fmt.Fprintf(os.Stderr, "nosync-chroot: exec %s failed: %v\n", resolved, err)
		os.Exit(126)
	}
}
