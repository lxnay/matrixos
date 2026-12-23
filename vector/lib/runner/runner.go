// Package runner provides a shared command execution abstraction for running
// external programs, plus test helpers (MockRunner) for unit testing.
package runner

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// RootlessEnvVar signals child wrappers (such as build/init/init.sh) that
// execution is running inside an unprivileged multi-UID user namespace.
const RootlessEnvVar = "MATRIXOS_ROOTLESS"

// InUserNSEnvVar marks a process that has already re-executed into an
// unprivileged multi-UID user namespace.
const InUserNSEnvVar = "MATRIXOS_IN_USERNS"

var (
	// getEuid returns the effective user ID. Replaceable in unit tests.
	getEuid = os.Geteuid
	// getEnv looks up an environment variable. Replaceable in unit tests.
	getEnv = os.Getenv
	// executablePath returns the path to the current executable. Replaceable in unit tests.
	executablePath = os.Executable
	// lookPath searches PATH for an executable. Replaceable in unit tests.
	lookPath = exec.LookPath
	// execSyscall replaces the current process image. Replaceable in unit tests.
	execSyscall = syscall.Exec
	// processArgs returns the process command-line arguments. Replaceable in unit tests.
	processArgs = func() []string { return os.Args }
	// processEnviron returns the process environment. Replaceable in unit tests.
	processEnviron = os.Environ

	userNSFlags = []string{
		"--user",
		"--map-auto",
		"--map-root-user",
		"--setgroups=allow",
	}
)

// NeedsUserNS reports whether the caller is unprivileged on the host and must
// enter a multi-UID user namespace to gain namespace/uid-mapping capabilities.
func NeedsUserNS() bool {
	return getEuid() != 0
}

// InUserNS reports whether the current process has already re-executed into a
// rootless multi-UID user namespace.
func InUserNS() bool {
	return getEnv(InUserNSEnvVar) == "1"
}

// IsRootless reports whether execution is rootless (either unprivileged on the
// host or already running inside a rootless multi-UID user namespace).
func IsRootless() bool {
	return NeedsUserNS() || InUserNS()
}

// UserNSArgs builds the unshare argument list to run name [args...] inside
// a multi-UID user namespace where the caller maps to UID/GID 0 and
// subordinate IDs from /etc/subuid and /etc/subgid map to 1..65535.
func UserNSArgs(name string, args []string) []string {
	out := make([]string, 0, len(userNSFlags)+2+len(args))
	out = append(out, userNSFlags...)
	out = append(out, "--", name)
	out = append(out, args...)
	return out
}

// withEnvVars returns a copy of base with existing entries for each key in
// pairs removed and the new key=value pairs appended. It never mutates base.
func withEnvVars(base []string, pairs ...[2]string) []string {
	out := make([]string, 0, len(base)+len(pairs))
	for _, entry := range base {
		replace := false
		for _, p := range pairs {
			if strings.HasPrefix(entry, p[0]+"=") {
				replace = true
				break
			}
		}
		if !replace {
			out = append(out, entry)
		}
	}
	for _, p := range pairs {
		out = append(out, p[0]+"="+p[1])
	}
	return out
}

// ReexecInUserNS replaces the current process with itself inside a multi-UID
// user namespace when running as a non-root user. It returns nil immediately
// when NeedsUserNS() is false, and refuses to loop if InUserNSEnvVar is
// already set while euid is non-zero.
func ReexecInUserNS() error {
	if !NeedsUserNS() {
		return nil
	}
	if InUserNS() {
		return fmt.Errorf(
			"%s=1 is set while euid=%d; refusing to loop user namespace re-exec",
			InUserNSEnvVar, getEuid(),
		)
	}
	// Resolve the real binary path before execve; /proc/self/exe would point to
	// unshare after unshare starts.
	exe, err := executablePath()
	if err != nil {
		return fmt.Errorf("failed to resolve executable path: %w", err)
	}
	unsharePath, err := lookPath("unshare")
	if err != nil {
		return fmt.Errorf("failed to locate unshare: %w", err)
	}
	var childArgs []string
	if args := processArgs(); len(args) > 1 {
		childArgs = args[1:]
	}
	argv := append([]string{unsharePath}, UserNSArgs(exe, childArgs)...)
	env := withEnvVars(
		processEnviron(),
		[2]string{InUserNSEnvVar, "1"},
		[2]string{RootlessEnvVar, "1"},
	)
	return execSyscall(unsharePath, argv, env)
}

// chrootEnv returns a copy of env with MATRIXOS_ROOTLESS=1 set when running
// rootless. When env is nil in rootless mode, it starts from os.Environ() so
// callers relying on environment inheritance keep PATH and standard variables.
func chrootEnv(env []string) []string {
	if !IsRootless() {
		return env
	}
	base := env
	if base == nil {
		base = processEnviron()
	}
	return withEnvVars(base, [2]string{RootlessEnvVar, "1"})
}

// Cmd describes an external command to execute. Zero-value fields are
// treated as "inherit from parent" or "not set":
//   - Dir=""      → inherit working directory
//   - Env=nil     → inherit environment
//   - Stdin=nil   → no standard input
//   - Stdout=nil  → output discarded
//   - Stderr=nil  → output discarded
type Cmd struct {
	Name        string
	Args        []string
	Dir         string   // working directory; empty inherits parent
	Env         []string // environment; nil inherits parent
	Stdin       io.Reader
	Stdout      io.Writer
	Stderr      io.Writer
	SysProcAttr *syscall.SysProcAttr // optional process attributes (e.g. UseCgroupFD)
}

// Func is the canonical function type for executing an external command.
// Consumers store a value of this type and call it to run shell commands;
// tests replace it with MockRunner.Run (or a custom closure) to avoid
// real process execution.
type Func func(cmd *Cmd) error

// OutputFunc is a function type that executes an external command and
// returns its standard output. It mirrors the (*exec.Cmd).Output() pattern.
// Tests can replace the default with a mock to avoid real process execution.
type OutputFunc func(cmd *Cmd) ([]byte, error)

func buildExecCmd(c *Cmd) *exec.Cmd {
	cmd := exec.Command(c.Name, c.Args...)
	cmd.Dir = c.Dir
	cmd.Env = c.Env
	cmd.Stdin = c.Stdin
	cmd.SysProcAttr = c.SysProcAttr
	return cmd
}

// Run is the default Func implementation. It executes the named program
// with the given arguments, wiring all Cmd fields to the underlying
// exec.Cmd.
var Run Func = func(c *Cmd) error {
	cmd := buildExecCmd(c)
	cmd.Stdout = c.Stdout
	cmd.Stderr = c.Stderr
	return cmd.Run()
}

// UserNSRun executes c inside a multi-UID user namespace when the caller
// needs one (unprivileged host user), or directly via Run when running as
// host root or already inside a multi-UID user namespace.
var UserNSRun Func = func(c *Cmd) error {
	if !NeedsUserNS() {
		return Run(c)
	}
	if c.Name == "" {
		return fmt.Errorf("missing command name parameter")
	}
	return Run(&Cmd{
		Name:        "unshare",
		Args:        UserNSArgs(c.Name, c.Args),
		Dir:         c.Dir,
		Env:         chrootEnv(c.Env),
		Stdin:       c.Stdin,
		Stdout:      c.Stdout,
		Stderr:      c.Stderr,
		SysProcAttr: c.SysProcAttr,
	})
}

// Output is the default OutputFunc implementation. It executes the named
// program and returns its standard output, mirroring (*exec.Cmd).Output().
var Output OutputFunc = func(c *Cmd) ([]byte, error) {
	return buildExecCmd(c).Output()
}

// chrootArgs builds the unshare argument list for running a command inside
// a chroot. It preserves the exact invocation pattern:
//
//	unshare --pid --fork --kill-child --mount --uts --ipc --wd=<Dir> \
//	    --mount-proc=<chrootDir>/proc chroot <chrootDir> <chrootExec> [args...]
func chrootArgs(c *ChrootCmd) ([]string, error) {
	if c.ChrootDir == "" {
		return nil, fmt.Errorf("missing chrootDir parameter")
	}
	if c.Name == "" {
		return nil, fmt.Errorf("missing chrootExec parameter")
	}

	var dirArgs []string
	if c.Dir != "" {
		dirArgs = []string{"--wd", c.Dir}
	}

	var unshareArgs []string
	if NeedsUserNS() {
		unshareArgs = append(unshareArgs, userNSFlags...)
	}
	unshareArgs = append(unshareArgs,
		"--pid",
		"--fork",
		"--kill-child",
		"--mount",
		"--uts",
		"--ipc",
		fmt.Sprintf("--mount-proc=%s/proc", c.ChrootDir),
	)
	if c.SysProcAttr != nil && c.SysProcAttr.UseCgroupFD {
		unshareArgs = append(unshareArgs, "--cgroup")
	}
	unshareArgs = append(unshareArgs, dirArgs...)

	chrootExec := c.ChrootExec
	if chrootExec == "" {
		chrootExec = "chroot"
	}

	execArgs := []string{
		chrootExec,
		c.ChrootDir,
		c.Name,
	}

	var cmdArgs []string
	cmdArgs = append(cmdArgs, unshareArgs...)
	cmdArgs = append(cmdArgs, execArgs...)
	cmdArgs = append(cmdArgs, c.Args...)
	return cmdArgs, nil
}

// ChrootCmd describes a command to execute inside a chroot via unshare.
// It embeds Cmd (where Name is the executable to run inside the chroot)
// and adds the chroot-specific ChrootDir field. The unshare argument
// list is built automatically by the default ChrootRun / ChrootOutput
// implementations.
type ChrootCmd struct {
	Cmd
	// ChrootExec is the executable to run to effectively "chroot".
	// The dumbest possible executable is just "chroot", which is also
	// the default for ChrootCmd if ChrootExec is not set.
	// More complex executables can be specified such that you can inject
	// a custom init logic (e.g. a real init system, the mounting of additional
	// filesystems, etc.) or just to interpose some custom commands before
	// calling exec and leaving the chroot.sh script executed inside the chroot
	// as PID 1. In this case, the chroot.sh script would be responsible for executing
	// the actual command specified in the ChrootCmd.Name field.
	// In the context of this toolkit, this is used mainly for bind mounting additional
	// filesystems privately inside the chroot, leveraging mount namespaces isolated
	// via unshare, such that we avoid leaking mounts to the host, especially when bad
	// things happen inside the chroot and we need to clean up mounts on exit (e.g
	// due to a SIGKILL).
	ChrootExec string
	// ChrootDir is the root directory for the chroot.
	ChrootDir string
}

// ChrootRunFunc is a function type that executes a command inside a chroot
// via unshare, wiring stdin/stdout/stderr to the supplied writers.
type ChrootRunFunc func(cmd *ChrootCmd) error

// ChrootOutputFunc is a function type that executes a command inside a chroot
// via unshare and returns its standard output.
type ChrootOutputFunc func(cmd *ChrootCmd) ([]byte, error)

// ChrootRun is the default ChrootRunFunc implementation.
var ChrootRun ChrootRunFunc = func(c *ChrootCmd) error {
	uArgs, err := chrootArgs(c)
	if err != nil {
		return err
	}
	return Run(&Cmd{
		Name:        "unshare",
		Args:        uArgs,
		Env:         chrootEnv(c.Env),
		Stdin:       c.Stdin,
		Stdout:      c.Stdout,
		Stderr:      c.Stderr,
		SysProcAttr: c.SysProcAttr,
	})
}

// ChrootOutput is the default ChrootOutputFunc implementation.
var ChrootOutput ChrootOutputFunc = func(c *ChrootCmd) ([]byte, error) {
	uArgs, err := chrootArgs(c)
	if err != nil {
		return nil, err
	}
	return Output(&Cmd{
		Name:        "unshare",
		Args:        uArgs,
		Env:         chrootEnv(c.Env),
		Stdin:       c.Stdin,
		SysProcAttr: c.SysProcAttr,
	})
}
