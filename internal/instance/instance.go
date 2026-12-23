// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package instance takes an exclusive lock on a directory, which keeps two processes from migrating the same account's databases at once.
package instance

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const lockFileName = "instance.lock"

// ErrAlreadyRunning reports that another Crychic process holds the exclusive
// lock for the same data directory.
var ErrAlreadyRunning = errors.New("another Crychic instance is already running for this data directory")

// Lock represents an exclusive OS-level file lock on a Crychic data directory.
type Lock struct {
	file *os.File
}

// CanonicalDir normalizes a data directory path so equivalent relative paths,
// symlinks, and (on Windows) case differences map to the same instance key.
func CanonicalDir(dir string) string {
	if dir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	dir = filepath.Clean(dir)
	if runtime.GOOS == "windows" {
		dir = strings.ToLower(dir)
	}
	return dir
}

// Acquire takes a non-blocking exclusive lock on instance.lock inside dir.
// It returns ErrAlreadyRunning if another process currently holds the lock.
func Acquire(dir string) (*Lock, error) {
	if dir == "" {
		return nil, errors.New("instance lock directory is empty")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(CanonicalDir(dir), lockFileName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := acquireFileLock(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &Lock{file: f}, nil
}

// Close releases the lock and closes its underlying file descriptor.
// The lock file itself is kept on disk to avoid Unix flock unlink races.
func (l *Lock) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	f := l.file
	l.file = nil
	unlockErr := releaseFileLock(f)
	closeErr := f.Close()
	if closeErr != nil {
		return closeErr
	}
	return unlockErr
}
