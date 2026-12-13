//go:build !unix

package indexer

// deviceID is the disk path is on, if the system says. Here it does not: a
// drive is a letter, and one that is not connected has no folder that files
// could be moved into by mistake.
func deviceID(path string) (uint64, bool) { return 0, false }
