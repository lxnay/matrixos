package runner

import (
	"fmt"
	"io"
	"os"
	"strings"
)

// SystemctlRootEnv returns a copy of base with SYSTEMCTL_SKIP_SYSV=1 set so
// host-side `systemctl --root=` never invokes systemd-sysv-install (which
// attempts to chroot into the target rootfs on Debian/Ubuntu).
func SystemctlRootEnv(base []string) []string {
	return WithEnvVar(base, "SYSTEMCTL_SKIP_SYSV", "1")
}

// RunSystemctlRoot executes host-side `systemctl` with SYSTEMCTL_SKIP_SYSV=1.
// If run is nil, Run is used.
func RunSystemctlRoot(run Func, args []string, stdout, stderr io.Writer) error {
	if run == nil {
		run = Run
	}
	if err := run(&Cmd{
		Name:   "systemctl",
		Args:   args,
		Env:    SystemctlRootEnv(os.Environ()),
		Stdout: stdout,
		Stderr: stderr,
	}); err != nil {
		return fmt.Errorf("systemctl %s failed: %w", strings.Join(args, " "), err)
	}
	return nil
}
