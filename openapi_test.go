package commerce

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The served routes, one "METHOD /path" each, parameter names left out.
func servedRoutes(app *App) map[string]bool {
	param := regexp.MustCompile(`[:*+][A-Za-z_]*`)
	served := map[string]bool{}
	for _, r := range app.Router.Routes() {
		served[r.Method+" "+strings.TrimSuffix(param.ReplaceAllString(r.Pattern, ":"), "/")] = true
	}
	return served
}

// openapi.yaml is written by hand (zip projects typed operations only, and
// these routes are not typed), so it is held to the router.
func TestDocumentedOperationsAreServed(t *testing.T) {
	text, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	served := servedRoutes(bootTestCommerce(t))
	path, operation := regexp.MustCompile(`^  (/\S*):$`), regexp.MustCompile(`^    (get|post|put|patch|delete):$`)
	param := regexp.MustCompile(`\{[^}]*\}`)
	at := ""
	for _, line := range strings.Split(string(text), "\n") {
		if m := path.FindStringSubmatch(line); m != nil {
			at = "/v1/commerce" + param.ReplaceAllString(m[1], ":")
		} else if m := operation.FindStringSubmatch(line); m != nil && at != "" {
			if op := strings.ToUpper(m[1]) + " " + at; !served[op] {
				t.Errorf("%s is documented and not served", op)
			}
		} else if line != "" && line[0] != ' ' {
			at = ""
		}
	}
}
