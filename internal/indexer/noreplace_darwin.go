//go:build darwin

package indexer

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// renameNoReplace renames from to to only if nothing is at to, at once
// (renamex_np with RENAME_EXCL): errNoRenameExcl where the disk's filesystem
// has no such rename.
func renameNoReplace(from, to string) error {
	err := unix.RenamexNp(from, to, unix.RENAME_EXCL)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, unix.EINVAL), errors.Is(err, unix.ENOTSUP):
		return errNoRenameExcl
	}
	return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
}
