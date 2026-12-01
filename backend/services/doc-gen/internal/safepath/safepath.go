// Package safepath keeps file paths that arrive from outside the process
// inside a configured root directory.
//
// docgen-svc takes material_dir / rfp_path / out_path straight from the
// request body. Without a root check, an authenticated caller could make
// the service read any directory on the host, and write a .docx anywhere
// the process can write.
package safepath

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ResolveUnderRoot resolves p (relative paths are resolved against the
// process working directory) and returns its absolute path, but only if
// the result stays inside root.
//
// The containment check uses filepath.Rel rather than a string prefix, so
// both "/tmp/../etc" and "/tmpfoo" are rejected — a naive HasPrefix check
// would accept the first and the second would sneak past a "/tmp" prefix.
func ResolveUnderRoot(root, p string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", fmt.Errorf("no allowed root configured")
	}
	if strings.TrimSpace(p) == "" {
		return "", fmt.Errorf("empty path")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve root %q: %w", root, err)
	}
	absPath, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("resolve path %q: %w", p, err)
	}
	rel, err := filepath.Rel(absRoot, absPath)
	if err != nil {
		return "", fmt.Errorf("path %q is outside the allowed root %q", p, root)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q is outside the allowed root %q", p, root)
	}
	return absPath, nil
}

// ResolveUnderAnyRoot tries every root in order and returns the first
// path that is allowed. It fails when none of the roots accepts the path.
func ResolveUnderAnyRoot(roots []string, p string) (string, error) {
	var lastErr error
	for _, root := range roots {
		resolved, err := ResolveUnderRoot(root, p)
		if err == nil {
			return resolved, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no allowed root configured")
	}
	return "", lastErr
}

// EnsureDir creates dir (and its parents) if it does not exist yet.
func EnsureDir(dir string) error {
	return os.MkdirAll(dir, 0o755)
}
