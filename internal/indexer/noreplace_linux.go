//go:build linux

package indexer

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// renameNoReplace renames from to to only if nothing is at to, at once
// (renameat2 with RENAME_NOREPLACE): errNoRenameExcl where the disk's
// filesystem, or the kernel, has no such rename.
func renameNoReplace(from, to string) error {
	err := unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, unix.EINVAL), errors.Is(err, unix.ENOSYS), errors.Is(err, unix.ENOTSUP):
		return errNoRenameExcl
	}
	return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
}
