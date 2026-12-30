package commerce

import (
	"os"
	"strings"
	"testing"
)

// The runner is a host runner on a production server: code from a pull request
// runs there with no secret, and no job is handed every secret.
func TestPipelineGivesPullRequestsNoSecrets(t *testing.T) {
	raw, err := os.ReadFile(".hanzo/workflows/cicd.yml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(text, "secrets: inherit") {
		t.Fatal("a job inherits every secret")
	}
	_, jobs, _ := strings.Cut(text, "\njobs:\n")
	checked := false
	for _, job := range strings.Split(jobs, "\n  cicd") {
		if strings.Contains(job, "github.event_name == 'pull_request'") {
			checked = true
			if strings.Contains(job, "secrets") && strings.Contains(job, "${{ secrets.") {
				t.Fatal("the pull request job is handed a secret")
			}
			if strings.Contains(job, "write") {
				t.Fatal("the pull request job may write")
			}
		} else if strings.Contains(job, "${{ secrets.") && !strings.Contains(job, "github.event_name != 'pull_request'") {
			t.Fatal("a job with secrets runs for pull requests")
		}
	}
	if !checked {
		t.Fatal("no job for pull requests")
	}
}
