package filesystems

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func withDirFD(dirPath string, op string, fn func(fd int) error) error {
	fd, err := unix.Open(dirPath, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("failed to open directory %s for %s: %w", dirPath, op, err)
	}
	syncErr := fn(fd)
	closeErr := unix.Close(fd)
	if syncErr != nil {
		return fmt.Errorf("%s failed on %s: %w", op, dirPath, syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("failed to close directory %s after %s: %w", dirPath, op, closeErr)
	}
	return nil
}

// SyncFS flushes all dirty data and metadata for the filesystem containing dirPath.
func SyncFS(dirPath string) error {
	return withDirFD(dirPath, "syncfs", unix.Syncfs)
}

// SyncDir flushes directory metadata for dirPath so created or renamed entries are durable.
func SyncDir(dirPath string) error {
	return withDirFD(dirPath, "fsync", unix.Fsync)
}
