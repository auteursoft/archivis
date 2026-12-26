//go:build !windows

package xmp

import (
	"errors"
	"syscall"
)

// nameTooLong reports whether a lookup failed because the name (or the
// path) is longer than a file's can be: there is no such file.
func nameTooLong(err error) bool {
	return errors.Is(err, syscall.ENAMETOOLONG)
}
