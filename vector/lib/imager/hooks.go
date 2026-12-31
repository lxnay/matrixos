package imager

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/pms"
	"matrixos/vector/lib/releaser"
)

// testImageMu serialises TestImage calls across all Imager
// instances to prevent QEMU resource exhaustion during
// parallel image builds.
var testImageMu sync.Mutex

func (im *Imager) GetKernelPath() (string, error) {
	if im.rootfs == "" {
		return "", errors.New("rootfs not set, call SetRootfs first")
	}

	modulesDir := filepath.Join(im.rootfs, "usr", "lib", "modules")
	entries, err := os.ReadDir(modulesDir)
	if err != nil {
		return "", fmt.Errorf("failed to read modules directory %s: %w", modulesDir, err)
	}

	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	if len(dirs) == 0 {
		return "", fmt.Errorf("no kernel directory found in %s", modulesDir)
	}
	sort.Strings(dirs)
	return dirs[0], nil
}

func (im *Imager) SetupPasswords() error {
	if im.rootfs == "" {
		return errors.New("rootfs not set, call SetRootfs first")
	}

	shadowFile := filepath.Join(im.rootfs, "etc", "shadow")

	cmd := exec.Command("openssl", "passwd", "-6", "matrix")
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("openssl passwd failed: %w", err)
	}
	passHash := strings.TrimSpace(string(out))
	lastChange := fmt.Sprintf("%d", time.Now().Unix()/86400)

	data, err := os.ReadFile(shadowFile)
	if err != nil {
		return fmt.Errorf("failed to read shadow file: %w", err)
	}

	var lines []string
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := scanner.Text()
		// Remove existing matrix: and root: lines.
		if strings.HasPrefix(line, "matrix:") || strings.HasPrefix(line, "root:") {
			continue
		}
		lines = append(lines, line)
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("failed to scan shadow file: %w", err)
	}

	shadowEntry := func(user string) string {
		return fmt.Sprintf("%s:%s:%s:0:99999:7:::", user, passHash, lastChange)
	}

	im.Print("Setting the default password of matrix to matrix ...\n")
	lines = append(lines, shadowEntry("matrix"))
	im.Print("Setting the default password of root to matrix ...\n")
	lines = append(lines, shadowEntry("root"))

	return os.WriteFile(shadowFile, []byte(strings.Join(lines, "\n")+"\n"), 0640)
}

func (im *Imager) ExtractPackageList() ([]string, error) {
	if im.rootfs == "" {
		return nil, errors.New("rootfs not set, call SetRootfs first")
	}

	roVdb, err := im.ReadOnlyVdb()
	if err != nil {
		return nil, err
	}

	vdb := filepath.Join(im.rootfs, roVdb)
	if !filesystems.DirectoryExists(vdb) {
		im.PrintError("%s does not exist. cannot generate pkglist\n", vdb)
		return nil, nil
	}

	return pms.PackageList(vdb)
}

// resolveVariantFallbackRef returns ref if exists(ref) is true. Otherwise it
// checks whether ref maps to a release variant whose base flavor ref satisfies
// exists(baseRef), enabling zero-boilerplate image/ config reuse for variants.
func (im *Imager) resolveVariantFallbackRef(ref string, exists func(string) bool) (string, error) {
	if exists(ref) {
		return ref, nil
	}
	baseRef, ok, err := releaser.ResolveVariantBaseRef(im.cfg, ref)
	if err != nil {
		return "", err
	}
	if ok && exists(baseRef) {
		im.Print("Using base flavor %s fallback for variant %s\n", baseRef, ref)
		return baseRef, nil
	}
	return ref, nil
}

func (im *Imager) SetupHooks() error {
	if im.rootfs == "" {
		return errors.New("rootfs not set, call SetRootfs first")
	}

	ref, err := im.cleanAndStripRef()
	if err != nil {
		return fmt.Errorf("failed to clean ref: %w", err)
	}

	devDir, err := im.DevDir()
	if err != nil {
		return err
	}

	hooksSrcDir, err := im.HooksDir()
	if err != nil {
		return err
	}

	if !filesystems.DirectoryExists(hooksSrcDir) {
		im.PrintError(
			"hooks source dir %s does not exist. Create an empty directory at least.\n",
			hooksSrcDir,
		)
		return fmt.Errorf("hooks source directory does not exist: %s", hooksSrcDir)
	}

	effectiveRef, err := im.resolveVariantFallbackRef(ref, func(r string) bool {
		return filesystems.FileExists(filepath.Join(hooksSrcDir, r+".sh"))
	})
	if err != nil {
		return err
	}
	hookExec := filepath.Join(hooksSrcDir, effectiveRef+".sh")
	if !filesystems.FileExists(hookExec) {
		im.PrintError(
			"hook script %s does not exist. Create an empty executable file at least.\n",
			hookExec,
		)
		return fmt.Errorf("hook script does not exist: %s", hookExec)
	}

	info, err := os.Stat(hookExec)
	if err != nil {
		return fmt.Errorf("failed to stat hook script: %w", err)
	}
	if info.Mode()&0111 == 0 {
		return fmt.Errorf("hook script %s is not executable", hookExec)
	}

	cmd := exec.Command(hookExec)
	cmd.Stdout = im.Stdout()
	cmd.Stderr = im.Stderr()

	env := os.Environ()
	env = config.FilterEnvKey(env, "MATRIXOS_DEV_DIR")
	env = config.FilterEnvKey(env, "ROOTFS")
	env = config.FilterEnvKey(env, "REF")
	cmd.Env = append(env,
		"MATRIXOS_DEV_DIR="+devDir,
		"ROOTFS="+im.rootfs,
		"REF="+ref,
	)
	return cmd.Run()
}

func (im *Imager) TestImage() error {
	testImageMu.Lock()
	defer testImageMu.Unlock()

	if err := im.validateImageModeForCreation(); err != nil {
		return err
	}

	ref, err := im.cleanAndStripRef()
	if err != nil {
		return fmt.Errorf("failed to clean ref: %w", err)
	}

	devDir, err := im.DevDir()
	if err != nil {
		return err
	}

	testsSrcDir, err := im.TestsDir()
	if err != nil {
		return err
	}
	if !filesystems.DirectoryExists(testsSrcDir) {
		im.PrintError(
			"tests source dir %s does not exist. Create an empty directory at least.\n",
			testsSrcDir,
		)
		return fmt.Errorf("tests source directory does not exist: %s", testsSrcDir)
	}

	effectiveRef, err := im.resolveVariantFallbackRef(ref, func(r string) bool {
		return filesystems.DirectoryExists(filepath.Join(testsSrcDir, r))
	})
	if err != nil {
		return err
	}
	testDir := filepath.Join(testsSrcDir, effectiveRef)
	if !filesystems.DirectoryExists(testDir) {
		im.PrintError("test dir %s does not exist, skipping test\n", testDir)
		return nil
	}

	if !filesystems.FileExists(im.imagePath) {
		return fmt.Errorf("image file does not exist: %s", im.imagePath)
	}

	logsDir, err := im.cfg.GetItem("matrixOS.LogsDir")
	if err != nil {
		return err
	}
	if !filesystems.DirectoryExists(logsDir) {
		if err := os.MkdirAll(logsDir, 0755); err != nil {
			return fmt.Errorf("failed to create logs dir: %w", err)
		}
	}

	entries, err := os.ReadDir(testDir)
	if err != nil {
		return fmt.Errorf("failed to read test dir: %w", err)
	}
	for _, entry := range entries {
		ts := filepath.Join(testDir, entry.Name())
		info, err := os.Stat(ts)
		if err != nil {
			continue
		}
		if !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
			im.PrintError("Skipping non-executable test script %s\n", ts)
			continue
		}

		im.Print("Running test script %s ...\n", ts)
		cmd := exec.Command(ts)
		cmd.Stdout = im.Stdout()
		cmd.Stderr = im.Stderr()

		env := os.Environ()
		env = config.FilterEnvKey(env, "MATRIXOS_DEV_DIR")
		env = config.FilterEnvKey(env, "MATRIXOS_LOGS_DIR")
		env = config.FilterEnvKey(env, "IMAGE_PATH")
		env = config.FilterEnvKey(env, "REF")

		cmd.Env = append(env,
			"MATRIXOS_DEV_DIR="+devDir,
			"MATRIXOS_LOGS_DIR="+logsDir,
			"IMAGE_PATH="+im.imagePath,
			"REF="+ref,
		)
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("test script %s failed: %w", ts, err)
		}
	}
	return nil
}
