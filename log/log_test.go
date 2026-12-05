package log

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

func TestErrorDoesNotPrintRawFormatVerbToStdout(t *testing.T) {
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout = w
	t.Cleanup(func() { os.Stdout = orig })

	got := Error("depositledger: crypto deposit sync: %v", errors.New("rpc timeout"))

	_ = w.Close()
	os.Stdout = orig
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()

	if got == nil || !strings.Contains(got.Error(), "rpc timeout") {
		t.Fatalf("returned error = %v, want formatted error containing 'rpc timeout'", got)
	}
	if strings.Contains(buf.String(), "%v") {
		t.Fatalf("log.Error leaked unformatted format verb to stdout: %q", buf.String())
	}
}
