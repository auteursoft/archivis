//go:build windows

package xmp

import (
	"errors"

	"golang.org/x/sys/windows"
)

// nameTooLong reports whether a lookup failed because the name (or the
// path) is longer than a file's can be: there is no such file. Windows
// calls such a name invalid.
func nameTooLong(err error) bool {
	return errors.Is(err, windows.ERROR_INVALID_NAME) || errors.Is(err, windows.ERROR_FILENAME_EXCED_RANGE)
}
