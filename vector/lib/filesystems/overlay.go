package filesystems

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// EnsureRealDir verifies path is a real directory (not a symlink or file) or
// creates it with mode if it does not exist.
func EnsureRealDir(path string, mode fs.FileMode) error {
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return fmt.Errorf("refusing symlink or non-directory at %s", path)
		}
		return nil
	} else if errors.Is(err, os.ErrNotExist) {
		return os.Mkdir(path, mode)
	} else {
		return err
	}
}

// EnsureRealDirsWithMode verifies each relative directory under rootBoundary
// is a real directory (not a symlink or file), creates missing ones, and sets
// their mode to mode so staged hierarchies stay readable regardless of umask.
func EnsureRealDirsWithMode(rootBoundary string, relDirs []string, mode fs.FileMode) error {
	realRoot, err := CanonicalPathStrict(rootBoundary)
	if err != nil {
		return err
	}
	for _, rel := range relDirs {
		target := filepath.Join(realRoot, filepath.FromSlash(rel))
		if err := EnsureRealDir(target, mode); err != nil {
			return err
		}
		if err := os.Chmod(target, mode); err != nil {
			return err
		}
	}
	return nil
}

// WriteConfinedFile writes data to relPath strictly inside rootBoundary,
// rejecting symlink/non-directory parent components and atomically replacing
// any existing non-directory target (including symlinks or 0444 files) without
// following it.
func WriteConfinedFile(rootBoundary, relPath string, data []byte, mode fs.FileMode) error {
	realRoot, err := CanonicalPathStrict(rootBoundary)
	if err != nil {
		return err
	}
	cleanRel := filepath.Clean(relPath)
	if filepath.IsAbs(cleanRel) || cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("invalid confined relative path %q", relPath)
	}
	cur := realRoot
	parentRel := filepath.Dir(cleanRel)
	if parentRel != "." {
		for _, seg := range strings.Split(filepath.ToSlash(parentRel), "/") {
			if seg == "" || seg == "." {
				continue
			}
			cur = filepath.Join(cur, seg)
			if err := EnsureRealDir(cur, 0755); err != nil {
				return err
			}
		}
	}
	dstPath := filepath.Join(cur, filepath.Base(cleanRel))
	if fi, err := os.Lstat(dstPath); err == nil {
		if fi.IsDir() {
			return fmt.Errorf("cannot overwrite directory %s", dstPath)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	tmp, err := os.CreateTemp(cur, ".matrixos-tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// EnsureDirInRoot verifies dir resolves inside realRoot (an already canonicalized path).
func EnsureDirInRoot(dir, realRoot string) error {
	resolved, err := CanonicalPathStrict(dir)
	if err != nil {
		return err
	}
	if !IsSubpathOrEqual(realRoot, resolved) {
		return fmt.Errorf("refusing to write to %s escaping rootfs %s", dir, realRoot)
	}
	return nil
}

// MergeDirIntoRoot copies files, directories, and symlinks from srcDir into
// dstDir without modifying dstDir's permissions, replacing existing files or
// symlinks safely while refusing to traverse symlinks outside rootBoundary.
func MergeDirIntoRoot(srcDir, dstDir, rootBoundary string) error {
	realRoot, err := CanonicalPathStrict(rootBoundary)
	if err != nil {
		return err
	}
	if err := EnsureDirInRoot(dstDir, realRoot); err != nil {
		return err
	}
	if err := os.MkdirAll(dstDir, 0755); err != nil {
		return err
	}

	type newDirMode struct {
		path string
		mode fs.FileMode
	}
	var newDirs []newDirMode

	err = filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		dstPath := filepath.Join(dstDir, rel)
		if err := ensureParentsInRoot(dstDir, realRoot, filepath.Dir(rel)); err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		created, err := mergeDirEntry(path, dstPath, info)
		if err != nil {
			return err
		}
		if created {
			newDirs = append(newDirs, newDirMode{path: dstPath, mode: info.Mode()})
		}
		return nil
	})
	if err != nil {
		return err
	}
	for i := len(newDirs) - 1; i >= 0; i-- {
		if err := os.Chmod(newDirs[i].path, newDirs[i].mode); err != nil {
			return fmt.Errorf("failed to restore mode on %s: %w", newDirs[i].path, err)
		}
	}
	return nil
}

func ensureParentsInRoot(dstDir, realRoot, relParent string) error {
	if relParent == "." || relParent == "" {
		return nil
	}
	cur := dstDir
	for _, seg := range strings.Split(filepath.ToSlash(relParent), "/") {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		fi, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			resolved, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return fmt.Errorf("refusing to traverse dangling symlink %s: %w", cur, err)
			}
			if !IsSubpathOrEqual(realRoot, resolved) {
				return fmt.Errorf("refusing to traverse symlink %s escaping rootfs %s", cur, realRoot)
			}
		}
	}
	return nil
}

func mergeDirEntry(srcPath, dstPath string, info fs.FileInfo) (bool, error) {
	if info.IsDir() {
		if fi, err := os.Lstat(dstPath); err == nil {
			if fi.IsDir() {
				return false, nil
			}
			return false, fmt.Errorf("cannot overlay directory %s onto non-directory %s", srcPath, dstPath)
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		// Keep owner rwx while populating children; caller restores exact mode bottom-up.
		if err := os.MkdirAll(dstPath, info.Mode().Perm()|0700); err != nil {
			return false, err
		}
		return true, nil
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(srcPath)
		if err != nil {
			return false, err
		}
		if fi, err := os.Lstat(dstPath); err == nil {
			if fi.IsDir() {
				return false, fmt.Errorf("cannot replace directory %s with symlink %s", dstPath, srcPath)
			}
			if err := os.Remove(dstPath); err != nil {
				return false, err
			}
		}
		return false, os.Symlink(target, dstPath)
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("unsupported special file %s in overlay (mode %s)", srcPath, info.Mode())
	}
	if fi, err := os.Lstat(dstPath); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 || (fi.Mode().IsRegular() && fi.Mode().Perm()&0200 == 0) {
			if err := os.Remove(dstPath); err != nil {
				return false, err
			}
		}
	}
	return false, CopyFilePreserveXattrs(srcPath, dstPath)
}
