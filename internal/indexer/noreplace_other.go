//go:build !linux && !darwin && !windows

package indexer

// renameNoReplace renames from to to only if nothing is at to. Here there
// is no such rename.
func renameNoReplace(from, to string) error { return errNoRenameExcl }
