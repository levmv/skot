//go:build darwin

package tools

import (
	"errors"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// _PC_CASE_SENSITIVE from Darwin <sys/unistd.h> (XNU bsd/sys/unistd.h).
// pathconf returns 1 on case-sensitive volumes and 0 on case-insensitive ones.
const darwinPCCaseSensitive = 11

func protectedDirCaseInsensitive(dir string) bool {
	current := filepath.Clean(dir)
	for {
		value, err := unix.Pathconf(current, darwinPCCaseSensitive)
		if err == nil && value >= 0 {
			return value == 0
		}
		if !errors.Is(err, unix.ENOENT) && !errors.Is(err, unix.ENOTDIR) {
			// Unknown or unsupported filesystem property: fail closed for deny-list matching.
			return true
		}
		parent := filepath.Dir(current)
		if parent == current {
			return true
		}
		current = parent
	}
}
