package mixin

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// AddToken builds stored rows for tests; no program code may call it.
func TestNoProgramIssuesAToken(t *testing.T) {
	root := "../.."
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(strings.TrimPrefix(path, root+"/"))
		if d.IsDir() {
			if rel == "util/test" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(src), ".AddToken(") {
			t.Errorf("%s issues a token", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
