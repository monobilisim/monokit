//go:build linux

package mysqlHealth

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestExpandDefaultMyCnfPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	paths := expandDefaultMyCnfPaths()
	wantUserCnf := filepath.Join(home, ".my.cnf")
	if !slices.Contains(paths, wantUserCnf) {
		t.Fatalf("expected %q in fallback paths %v", wantUserCnf, paths)
	}
	if !slices.Contains(paths, "/etc/mysql/my.cnf") {
		t.Fatalf("expected /etc/mysql/my.cnf in fallback paths %v", paths)
	}
}

func TestExpandDefaultMyCnfPaths_EmptyHomeOmitsInvalidRootCnf(t *testing.T) {
	t.Setenv("HOME", "")

	paths := expandDefaultMyCnfPaths()
	if slices.Contains(paths, "/.my.cnf") {
		t.Fatalf("unexpected /.my.cnf in fallback paths %v", paths)
	}
	if !slices.Contains(paths, "/etc/mysql/my.cnf") {
		t.Fatalf("expected /etc/mysql/my.cnf in fallback paths %v", paths)
	}
}
