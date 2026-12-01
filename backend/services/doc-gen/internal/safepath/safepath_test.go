package safepath

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveUnderRootAcceptsPathsInside(t *testing.T) {
	root := t.TempDir()
	got, err := ResolveUnderRoot(root, filepath.Join(root, "sub", "file.txt"))
	if err != nil {
		t.Fatalf("ResolveUnderRoot: %v", err)
	}
	if !strings.HasPrefix(got, root) {
		t.Errorf("got %q, want it under %q", got, root)
	}
}

func TestResolveUnderRootRejectsEscape(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{
		filepath.Join(root, "..", "escape.txt"),
		filepath.Join(root, "sub", "..", "..", "escape.txt"),
		"/etc/passwd",
		"/tmp/../etc/passwd",
	} {
		if _, err := ResolveUnderRoot(root, p); err == nil {
			t.Errorf("path %q was accepted but is outside %q", p, root)
		}
	}
}

// A naive strings.HasPrefix check would accept "/tmpfoo" for the root
// "/tmp" — the sibling-directory trick.
func TestResolveUnderRootRejectsSiblingWithSharedPrefix(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "data")
	sibling := filepath.Join(base, "data-other")
	if err := EnsureDir(root); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDir(sibling); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveUnderRoot(root, filepath.Join(sibling, "f.txt")); err == nil {
		t.Error("sibling directory with a shared name prefix was accepted")
	}
}

func TestResolveUnderRootRejectsEmptyInputs(t *testing.T) {
	if _, err := ResolveUnderRoot("", "/tmp/x"); err == nil {
		t.Error("empty root was accepted")
	}
	if _, err := ResolveUnderRoot("/tmp", "  "); err == nil {
		t.Error("empty path was accepted")
	}
}

func TestResolveUnderAnyRoot(t *testing.T) {
	a := t.TempDir()
	b := t.TempDir()

	if _, err := ResolveUnderAnyRoot([]string{a, b}, filepath.Join(b, "x")); err != nil {
		t.Errorf("second root was not tried: %v", err)
	}
	if _, err := ResolveUnderAnyRoot([]string{a, b}, "/etc/passwd"); err == nil {
		t.Error("path outside every root was accepted")
	}
	if _, err := ResolveUnderAnyRoot(nil, "/tmp/x"); err == nil {
		t.Error("empty root list accepted a path")
	}
}
