package commerce

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Each purpose has one way (docs/one-way.md). Every address that was removed or
// moved is listed in docs/retired-routes.txt and is not to be registered again.
func TestRetiredRoutesStayGone(t *testing.T) {
	text, err := os.ReadFile("docs/retired-routes.txt")
	if err != nil {
		t.Fatal(err)
	}
	served := servedRoutes(bootTestCommerce(t))
	param := regexp.MustCompile(`[:*+][A-Za-z_]*`)
	listed := 0
	for _, line := range strings.Split(string(text), "\n") {
		if line == "" || line[0] == '#' {
			continue
		}
		listed++
		if served[strings.TrimSuffix(param.ReplaceAllString(line, ":"), "/")] {
			t.Errorf("%s is registered again", line)
		}
	}
	if listed == 0 {
		t.Fatal("the list is empty")
	}
}

// Identity is served at hanzo.ai; the former host is not to come back into the
// server or its deployment.
func TestNoFormerIdentityHost(t *testing.T) {
	former := strings.Join([]string{"hanzo", "id"}, ".")
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "app" || d.Name() == "node_modules" || d.Name() == ".git" {
				return fs.SkipDir // the storefront has its own test
			}
			return nil
		}
		if ext := filepath.Ext(path); (ext != ".go" && ext != ".yaml" && ext != ".yml") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(text), former) {
			t.Errorf("%s names the former identity host", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
