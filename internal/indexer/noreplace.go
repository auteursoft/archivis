package indexer

import "errors"

// errNoRenameExcl: this system, or the disk, has no rename that never
// replaces a file (renameNoReplace, in the file for each system).
var errNoRenameExcl = errors.New("no rename that never replaces a file here")
