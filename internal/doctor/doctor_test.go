package doctor

import (
	"bytes"
	"encoding/json"
	"testing"

	"clashrev/internal/config"
)

func TestRunJSONAndStrictExit(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{DataDir: dir}
	var stdout, stderr bytes.Buffer
	code := Run([]string{"-json", "-data-dir", dir}, cfg, "test", &stdout, &stderr)
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr.String())
	}
	var report map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("json: %v output=%s", err, stdout.String())
	}
	if report["grade"] == "" {
		t.Fatalf("report=%#v", report)
	}

	stdout.Reset()
	stderr.Reset()
	code = Run([]string{"-strict", "-no-color", "-data-dir", dir}, cfg, "test", &stdout, &stderr)
	if code != 1 {
		t.Fatalf("strict empty report code=%d stderr=%s", code, stderr.String())
	}
	if !bytes.Contains(stdout.Bytes(), []byte("体检报告")) {
		t.Fatalf("missing report title: %s", stdout.String())
	}
}
