package releaser

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/worker"
)

const (
	imagerPortageSecureBootPem = "etc/portage/secureboot.pem"
	imagerPortageSecureBootKek = "etc/portage/secureboot-kek.pem"
)

func (r *Releaser) CleanRootfs() error {
	if err := checkImageDir(r.imageDir); err != nil {
		return err
	}
	if err := filesystems.CheckDirIsRoot(r.imageDir); err != nil {
		return err
	}

	// Copy SecureBoot certs from private repo.
	certSrc, err := r.SecureBootCertPath()
	if err != nil {
		return err
	}
	certDst := filepath.Join(r.imageDir, imagerPortageSecureBootPem)
	if err := filesystems.CopyFile(certSrc, certDst); err != nil {
		return fmt.Errorf("failed to copy secureboot cert: %w", err)
	}

	kekSrc, err := r.SecureBootKekPath()
	if err != nil {
		return err
	}
	kekDst := filepath.Join(r.imageDir, imagerPortageSecureBootKek)
	if err := filesystems.CopyFile(kekSrc, kekDst); err != nil {
		return fmt.Errorf("failed to copy secureboot KEK cert: %w", err)
	}

	defaultPrivPath, err := r.DefaultPrivateGitRepoPath()
	if err != nil {
		return err
	}

	removeDirs := []string{
		"/root/.bash_history",
		"/root/.ssh",
		"/root/.gnupg",
		"/root/.cache",
		"/root/.local",
		"/var/lib/gdm/.cache",
		"/var/lib/gdm/.local",
		"/var/lib/gdm/.config",
		defaultPrivPath,
		"/var/lib/sbctl/keys",
		"/var/tmp/ostree-gpg-private",
	}

	// Remove .git from the chroot dev toolkit copy (default /matrixos/.git)
	// before releasing so git history does not bloat every OSTree image while
	// keeping the rest of /matrixos intact.
	defaultRoot := "/matrixos"
	if v, err := r.cfg.GetItem("matrixOS.DefaultRoot"); err == nil && strings.TrimSpace(v) != "" {
		defaultRoot = strings.TrimSpace(v)
	}
	if filepath.Clean("/"+defaultRoot) != "/" {
		devGitRel := filepath.Join(defaultRoot, ".git")
		canonRoot := filesystems.CanonicalPath(r.imageDir)
		canonDevGit := filesystems.CanonicalPath(filepath.Join(r.imageDir, devGitRel))
		if canonRoot != "" && filesystems.IsSubpathOrEqual(canonRoot, canonDevGit) && canonDevGit != canonRoot {
			removeDirs = append(removeDirs, devGitRel)
		}
	}

	emptyDirs := []string{
		"/tmp",
		"/dev",
		"/boot",
		"/root",
		"/var/lib/systemd/coredump",
		"/var/tmp/portage",
	}

	removeFiles := []string{
		"/etc/resolv.conf",
		"/etc/ssl/apache2/server.key",
		"/etc/ssl/apache2/server.pem",
		"/etc/portage/secureboot.x509",
		"/root/.lesshst",
		"/root/.bashrc",
		"/root/.xauth*",
	}

	rdOpts := filesystems.RemoveDirOptions{
		Stdout: r.Stdout(),
		Stderr: r.Stderr(),
	}
	for _, d := range removeDirs {
		_ = filesystems.RemoveDir(filepath.Join(r.imageDir, d), rdOpts)
	}

	edOpts := filesystems.EmptyDirOptions{
		Stdout: r.Stdout(),
		Stderr: r.Stderr(),
	}
	for _, d := range emptyDirs {
		_ = filesystems.EmptyDir(filepath.Join(r.imageDir, d), edOpts)
	}

	rfgOpts := filesystems.RemoveFileWithGlobOptions{
		Stdout: r.Stdout(),
		Stderr: r.Stderr(),
	}
	for _, p := range removeFiles {
		_ = filesystems.RemoveFileWithGlob(
			filepath.Join(r.imageDir, p),
			rfgOpts,
		)
	}

	// Prepare Portage directory.
	os.MkdirAll(filepath.Join(r.imageDir, "var/db/repos/gentoo"), 0755)

	return nil
}

// chroot executes a command inside the image directory via chroot and unshare.
func (r *Releaser) chroot(env []string, name string, args []string) error {
	devDir, err := r.DevDir()
	if err != nil {
		return fmt.Errorf("failed to get dev dir: %w", err)
	}
	return worker.RunInitChroot(worker.InitChrootOptions{
		DevDir:     devDir,
		ChrootDir:  r.imageDir,
		RunnerType: "releaser",
		Name:       name,
		Args:       args,
		Env:        env,
		Stdout:     r.Stdout(),
		Stderr:     r.Stderr(),
		ChrootRun:  r.chrootRunner,
	})
}

func (r *Releaser) PostCleanShrink() error {
	if err := checkImageDir(r.imageDir); err != nil {
		return err
	}
	if err := filesystems.CheckDirIsRoot(r.imageDir); err != nil {
		return err
	}

	r.Print("Shrinking the rootfs to save space ...\n")

	err := r.chroot(
		nil,
		"/bin/bash",
		// bash -c 'cmd "$@"' -- <args...> passes args as positional params.
		// The exit $? ensures we return the correct exit code from emerge and
		// prevent bash from optimizing the command, making emerge run as PID 1.
		[]string{
			"-c",
			`test -e /etc/profile && source /etc/profile; FEATURES="${FEATURES:+${FEATURES} }-merge-sync" emerge "$@"; exit $?`,
			"--",
			"--depclean",
			"--with-bdeps=n",
			"--complete-graph",
		},
	)
	if err != nil {
		return err
	}

	removeDirs := []string{
		"/usr/include",
		"/usr/share/doc",
		"/usr/share/gtk-doc",
		"/usr/share/info",
		"/usr/share/gir-1.0",
	}
	emptyDirs := []string{
		"/usr/lib/pkgconfig",
		"/usr/lib64/pkgconfig",
		"/usr/share/pkgconfig",
		"/var/db/repos",
		"/usr/src",
	}

	for _, d := range removeDirs {
		opts := filesystems.RemoveDirOptions{
			Stdout: r.Stdout(),
			Stderr: r.Stderr(),
		}
		_ = filesystems.RemoveDir(filepath.Join(r.imageDir, d), opts)
	}
	for _, d := range emptyDirs {
		opts := filesystems.EmptyDirOptions{
			Stdout: r.Stdout(),
			Stderr: r.Stderr(),
		}
		_ = filesystems.EmptyDir(filepath.Join(r.imageDir, d), opts)
	}

	r.Print("Removing all {.a,.la} files\n")

	walker := func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() {
			ext := filepath.Ext(path)
			if ext == ".a" || ext == ".la" {
				os.Remove(path)
			}
		}
		return nil
	}

	_ = filepath.WalkDir(filepath.Join(r.imageDir, "usr"), walker)

	r.Print("Shrink completed.\n")
	return nil
}
