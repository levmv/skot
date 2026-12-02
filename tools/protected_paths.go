package tools

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/levmv/skot/internal/canonicalpath"
)

// ProtectedPathPolicy is the immutable shared filesystem deny-list for
// model-owned operations.
type ProtectedPathPolicy struct {
	paths []string
}

// NewProtectedPathPolicy resolves literal protected paths. Absolute paths are
// used as-is, ~/ is relative to the user's real home, and other paths are
// relative to the workspace root. Missing suffixes are allowed so a path stays
// protected if it is created later.
func NewProtectedPathPolicy(root string, values []string) (*ProtectedPathPolicy, error) {
	root, err := ResolveWorkspaceRoot(root)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(values))
	for index, value := range values {
		resolved, err := ResolvePolicyPath(root, value)
		if err != nil {
			return nil, fmt.Errorf("protected path %d: %w", index+1, err)
		}
		paths = append(paths, resolved)
	}
	paths = compactPolicyPaths(paths)
	return &ProtectedPathPolicy{paths: paths}, nil
}

// Paths returns the canonical effective list.
func (policy *ProtectedPathPolicy) Paths() []string {
	if policy == nil {
		return nil
	}
	return append([]string(nil), policy.paths...)
}

// Protects reports whether path itself is inside a protected tree. An ancestor
// of a protected path is not protected; directory operations may inspect that
// ancestor while filtering the protected child.
func (policy *ProtectedPathPolicy) Protects(path string) bool {
	if policy == nil {
		return false
	}
	return protectedBy(policy.paths, path)
}

func protectedBy(protected []string, path string) bool {
	path = canonicalpath.Resolve(path)
	for _, denied := range protected {
		if protectedPathContains(denied, path) {
			return true
		}
	}
	return false
}

func protectedPathContains(denied, path string) bool {
	return protectedPathContainsWithPolicy(denied, path, protectedDirCaseInsensitive)
}

// protectedPathContainsWithPolicy checks whether path is denied itself or below
// it. When caseInsensitiveDir is set (macOS), components that differ only in
// case are checked against the enclosing directory's volume case sensitivity,
// so case-insensitive APFS denies case aliases while case-sensitive volumes
// keep sibling names distinct. Allow-lists remain case-sensitive.
func protectedPathContainsWithPolicy(denied, path string, caseInsensitiveDir func(string) bool) bool {
	if caseInsensitiveDir == nil {
		return canonicalpath.Contains(denied, path)
	}
	return pathContainsWithCasePolicy(canonicalpath.Resolve(denied), canonicalpath.Resolve(path), caseInsensitiveDir)
}

func pathContainsWithCasePolicy(denied, path string, caseInsensitiveDir func(string) bool) bool {
	denied, path = filepath.Clean(denied), filepath.Clean(path)
	if !filepath.IsAbs(denied) || !filepath.IsAbs(path) {
		return canonicalpath.Contains(denied, path)
	}
	deniedVolume, pathVolume := filepath.VolumeName(denied), filepath.VolumeName(path)
	separator := string(filepath.Separator)
	if deniedVolume != pathVolume {
		if !strings.EqualFold(deniedVolume, pathVolume) || !caseInsensitiveDir(deniedVolume+separator) {
			return false
		}
	}
	prefix := deniedVolume + separator
	deniedRest := strings.TrimPrefix(denied[len(deniedVolume):], separator)
	pathRest := strings.TrimPrefix(path[len(pathVolume):], separator)
	if deniedRest == "" {
		return true
	}
	for {
		deniedPart, nextDenied, deniedMore := strings.Cut(deniedRest, separator)
		pathPart, nextPath, pathMore := strings.Cut(pathRest, separator)
		if deniedPart != pathPart {
			if !strings.EqualFold(deniedPart, pathPart) || !caseInsensitiveDir(prefix) {
				return false
			}
		}
		if !deniedMore {
			return true
		}
		if !pathMore {
			return false
		}
		prefix = filepath.Join(prefix, deniedPart)
		deniedRest, pathRest = nextDenied, nextPath
	}
}

func (policy *ProtectedPathPolicy) contains(path string) bool {
	if policy == nil {
		return false
	}
	return protectedBy(policy.paths, path)
}
