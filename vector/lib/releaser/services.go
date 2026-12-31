package releaser

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/ostree"
	"matrixos/vector/lib/runner"
)

// validServiceName matches systemd unit names and targets.
// Allowed: alphanumeric, dash, underscore, dot, at-sign, backslash.
var validServiceName = regexp.MustCompile(
	`^[a-zA-Z0-9@._\\\-]+$`,
)

func (r *Releaser) SetupHostname() error {
	if err := checkImageDir(r.imageDir); err != nil {
		return err
	}
	var hostname string
	var err error
	if r.variant != nil && r.variant.Hostname != "" {
		hostname = r.variant.Hostname
	} else {
		hostname, err = r.Hostname()
		if err != nil {
			return err
		}
	}

	etcDir := filepath.Join(r.imageDir, "etc")
	if !filesystems.DirectoryExists(etcDir) {
		return fmt.Errorf("etc directory not found: %s", etcDir)
	}
	r.Print("Setting hostname to: %s\n", hostname)
	return filesystems.WriteConfinedFile(r.imageDir, "etc/hostname", []byte(hostname+"\n"), 0644)
}

func (r *Releaser) cleanAndStripRef() (string, error) {
	if r.ref == "" {
		return "", errors.New("missing ref, set Ref in Releaser")
	}
	return ostree.CleanAndStripRef(r.ostree)
}

// serviceAction represents a parsed line from a services configuration file.
type serviceAction struct {
	action   string
	services []string
}

// parseServicesFile reads a services configuration file and returns parsed actions.
func parseServicesFile(path string) ([]serviceAction, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var actions []serviceAction
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}

		actions = append(actions, serviceAction{
			action:   fields[0],
			services: fields[1:],
		})
	}
	return actions, scanner.Err()
}

func validateServiceActions(actions []serviceAction, path string) error {
	for _, a := range actions {
		switch a.action {
		case "enable", "disable", "mask", "unmask",
			"preset-enable", "preset-disable", "preset-mask", "set-default":
			for _, name := range a.services {
				if !validServiceName.MatchString(name) {
					return fmt.Errorf("invalid service/target name %q in %s", name, path)
				}
			}
		default:
			return fmt.Errorf("unrecognized action %q in %s", a.action, path)
		}
	}
	return nil
}

func (r *Releaser) applyServicesFile(servicesFile string) error {
	r.Print("Using services setup file: %s\n", servicesFile)
	actions, err := parseServicesFile(servicesFile)
	if err != nil {
		return fmt.Errorf("failed to parse services file: %w", err)
	}

	// Group services by action type.
	var (
		unmask        []string
		enable        []string
		disable       []string
		mask          []string
		presetEnable  []string
		presetDisable []string
		presetMask    []string
		defaultTarget string
	)

	for _, a := range actions {
		switch a.action {
		case "unmask":
			unmask = append(unmask, a.services...)
		case "enable":
			enable = append(enable, a.services...)
		case "disable":
			disable = append(disable, a.services...)
		case "mask":
			mask = append(mask, a.services...)
		case "preset-enable":
			presetEnable = append(presetEnable, a.services...)
		case "preset-disable":
			presetDisable = append(presetDisable, a.services...)
		case "preset-mask":
			presetMask = append(presetMask, a.services...)
		case "set-default":
			if len(a.services) > 0 {
				defaultTarget = a.services[len(a.services)-1]
			}
		default:
			r.PrintWarning(
				"Unrecognized action in %s: %s\n",
				servicesFile, a.action,
			)
		}
	}

	cmds, err := buildSystemctlCommands(r.imageDir, buildSystemctlCommandsOptions{
		unmask:        unmask,
		enable:        enable,
		disable:       disable,
		mask:          mask,
		presetEnable:  presetEnable,
		presetDisable: presetDisable,
		presetMask:    presetMask,
		defaultTarget: defaultTarget,
	})
	if err != nil {
		return err
	}
	if len(cmds) == 0 {
		r.Print("No service actions to perform.\n")
		return nil
	}

	r.Print("Setting up services offline via host systemctl --root=%s ...\n", r.imageDir)
	for _, args := range cmds {
		if err := runner.RunSystemctlRoot(r.runner, args, r.Stdout(), r.Stderr()); err != nil {
			return err
		}
	}
	return nil
}

func (r *Releaser) SetupServices() error {
	if err := checkImageDir(r.imageDir); err != nil {
		return err
	}

	ref, err := r.baseRef()
	if err != nil {
		return err
	}

	hooksDir, err := r.HooksDir()
	if err != nil {
		return err
	}

	servicesFile := filepath.Join(hooksDir, ref+".conf")
	if !filesystems.FileExists(servicesFile) {
		r.PrintWarning(
			"Services setup file %s does not exist. Trying to look harder ...\n",
			servicesFile,
		)

		// Fallback: check in the services dir relative to the same parent.
		parent := filepath.Dir(hooksDir)
		altPath := filepath.Join(parent, "services", ref+".conf")
		if !filesystems.FileExists(altPath) {
			r.PrintError(
				"Services setup file %s does not exist. Create an empty file at least ...\n",
				servicesFile,
			)
			return fmt.Errorf("services setup file does not exist: %s", servicesFile)
		}
		servicesFile = altPath
	}

	if err := r.applyServicesFile(servicesFile); err != nil {
		return err
	}
	if r.variant != nil && r.variant.HasServices {
		if err := r.applyServicesFile(filepath.Join(r.variant.Dir, "services.conf")); err != nil {
			return err
		}
	}
	return nil
}

type buildSystemctlCommandsOptions struct {
	unmask, enable, disable, mask,
	presetEnable, presetDisable, presetMask []string
	defaultTarget string
}

// buildSystemctlCommands constructs host-side `systemctl --root=<imageDir>`
// invocations so target rootfs services are configured without executing
// binaries from inside the chroot. Every service name is validated against
// validServiceName and separated from options with "--".
func buildSystemctlCommands(imageDir string, opts buildSystemctlCommandsOptions) ([][]string, error) {
	allNames := make([]string, 0,
		len(opts.unmask)+len(opts.enable)+len(opts.disable)+len(opts.mask)+
			len(opts.presetEnable)+len(opts.presetDisable)+
			len(opts.presetMask))
	allNames = append(allNames, opts.unmask...)
	allNames = append(allNames, opts.enable...)
	allNames = append(allNames, opts.disable...)
	allNames = append(allNames, opts.mask...)
	allNames = append(allNames, opts.presetEnable...)
	allNames = append(allNames, opts.presetDisable...)
	allNames = append(allNames, opts.presetMask...)
	if opts.defaultTarget != "" {
		allNames = append(allNames, opts.defaultTarget)
	}

	for _, n := range allNames {
		if !validServiceName.MatchString(n) {
			return nil, fmt.Errorf("invalid service/target name %q", n)
		}
	}

	if len(allNames) == 0 {
		return nil, nil
	}

	var cmds [][]string
	addCmd := func(verb string, global bool, svcs []string) {
		if len(svcs) == 0 {
			return
		}
		args := []string{"--root=" + imageDir}
		if global {
			args = append(args, "--global")
		}
		args = append(args, verb, "--")
		args = append(args, svcs...)
		cmds = append(cmds, args)
	}

	addCmd("unmask", false, opts.unmask)
	addCmd("enable", false, opts.enable)
	addCmd("disable", false, opts.disable)
	addCmd("mask", false, opts.mask)
	addCmd("enable", true, opts.presetEnable)
	addCmd("disable", true, opts.presetDisable)
	addCmd("mask", true, opts.presetMask)

	if opts.defaultTarget != "" {
		cmds = append(cmds, []string{"--root=" + imageDir, "set-default", "--", opts.defaultTarget})
	}

	return cmds, nil
}

func (r *Releaser) ReleaseHook() error {
	if err := checkImageDir(r.imageDir); err != nil {
		return err
	}

	ref, err := r.cleanAndStripRef()
	if err != nil {
		return err
	}
	baseRef, err := r.baseRef()
	if err != nil {
		return err
	}

	hooksDir, err := r.HooksDir()
	if err != nil {
		return err
	}

	hookPath := filepath.Join(hooksDir, baseRef+".sh")
	if !filesystems.FileExists(hookPath) {
		r.PrintWarning(
			"Release hook %s does not exist. Create an empty executable file at least ...\n",
			hookPath,
		)
		return fmt.Errorf("release hook does not exist: %s", hookPath)
	}

	variantName := ""
	if r.variant != nil {
		variantName = r.variant.Name
	}
	if err := r.runHookScript(hookPath, ref, baseRef, variantName); err != nil {
		return err
	}
	if r.variant != nil && r.variant.HasHook {
		return r.runHookScript(filepath.Join(r.variant.Dir, "hook.sh"), ref, baseRef, variantName)
	}
	return nil
}

func (r *Releaser) runHookScript(hookPath, ref, baseRef, variantName string) error {
	devDir, err := r.DevDir()
	if err != nil {
		return err
	}
	defaultPrivPath, err := r.DefaultPrivateGitRepoPath()
	if err != nil {
		return err
	}
	defaultUsername, err := r.configItem("matrixOS.DefaultUsername")
	if err != nil {
		return err
	}
	osName, err := r.configItem("matrixOS.OsName")
	if err != nil {
		return err
	}

	r.Print("Running release hook %s ...\n", hookPath)

	env := os.Environ()
	for _, key := range []string{"MATRIXOS_DEV_DIR", "REF", "DEFAULT_PRIVATE_GIT_REPO_PATH", "BASE_REF", "VARIANT_NAME"} {
		env = config.FilterEnvKey(env, key)
	}
	env = append(
		env,
		"REF="+ref,
		"CHROOT_DIR="+r.imageDir,
		"MATRIXOS_DEV_DIR="+devDir,
		"DEFAULT_PRIVATE_GIT_REPO_PATH="+defaultPrivPath,
		"RELEASER_DEFAULT_USERNAME="+defaultUsername,
		"RELEASER_OSNAME="+osName,
	)
	if variantName != "" {
		env = append(env, "BASE_REF="+baseRef, "VARIANT_NAME="+variantName)
	}
	run := r.runner
	if run == nil {
		run = runner.Run
	}
	return run(&runner.Cmd{
		Name:   hookPath,
		Env:    env,
		Stdout: r.Stdout(),
		Stderr: r.Stderr(),
	})
}
