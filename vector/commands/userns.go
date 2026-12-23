package commands

import (
	"fmt"

	"matrixos/vector/lib/runner"
	"matrixos/vector/lib/validation"
)

// releaserEnvVerifier abstracts releaser environment checks used by
// ReleaseCommand and ReleasesCommand. *validation.QA satisfies this interface.
type releaserEnvVerifier interface {
	VerifyReleaserEnvironmentSetup(imageDir string) error
	VerifyRootlessSetup() error
}

var _ releaserEnvVerifier = (*validation.QA)(nil)

// imagerEnvVerifier abstracts imager environment checks used by ImageCommand
// and ImagesCommand. *validation.QA satisfies this interface.
type imagerEnvVerifier interface {
	VerifyImagerEnvironmentSetup(imageDir string) error
	VerifyImageFileEnvironmentSetup(imageDir string) error
	VerifyRootlessSetup() error
}

var _ imagerEnvVerifier = (*validation.QA)(nil)

var (
	needsUserNS    = runner.NeedsUserNS
	inUserNS       = runner.InUserNS
	reexecInUserNS = runner.ReexecInUserNS
)

// ensureInUserNS verifies rootless host prerequisites and re-execs the current
// process into a multi-UID user namespace when running as a non-root user.
// Call this before arming SignalGuard, acquiring locks, creating directories,
// or spawning GPG daemons.
func ensureInUserNS(verifyRootless func() error) error {
	if !needsUserNS() {
		return nil
	}
	if inUserNS() {
		return fmt.Errorf(
			"%s=1 is set while euid is non-zero; refusing to loop user namespace re-exec",
			runner.InUserNSEnvVar,
		)
	}
	if verifyRootless != nil {
		if err := verifyRootless(); err != nil {
			return err
		}
	}
	return reexecInUserNS()
}
