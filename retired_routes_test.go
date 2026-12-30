package commerce

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Each purpose has one way (docs/one-way.md). These addresses were second ways
// and are not to be registered again.
func TestRetiredRoutesStayGone(t *testing.T) {
	app := bootTestCommerce(t)
	retired := []*regexp.Regexp{
		// commerce's own accounts, passwords and tokens: Hanzo IAM only
		regexp.MustCompile(`^/v1(/commerce)?/(account|auth|access|dashv2)(/|$)`),
		// charging outside the native checkout
		regexp.MustCompile(`^/v1(/commerce)?/(checkout/)?(authorize|capture|charge)(/|$)`),
		regexp.MustCompile(`^/v1(/commerce)?/(store|order)/:[a-z]+/(checkout/)?(authorize|capture|charge)(/|$)`),
		regexp.MustCompile(`/(bitcoin|mercury)/webhook$`),
		// PayPal, wire credit and crypto lookup of the old checkout
		regexp.MustCompile(`/(paypal|wire|ethereum)/(pay|confirm|cancel|credit|ipn|lookup)(/|$)`),
		regexp.MustCompile(`^/v1(/commerce)?/(checkout/)?(confirm|cancel|paypal)(/|$)`),
		regexp.MustCompile(`/(password/reset|publicwithdrawableaccounts/password)$`),
		// one tree: nothing of commerce but billing answers outside /v1/commerce
		regexp.MustCompile(`^/v1/(store|order|checkout|product|cart|user)(/|$)`),
	}
	for _, r := range app.Router.Routes() {
		for _, re := range retired {
			if re.MatchString(r.Pattern) {
				t.Errorf("%s %s is registered again", r.Method, r.Pattern)
			}
		}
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
