package dotenv

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	content := `# comment
CLASHREV_DOTENV_TEST_PLAIN=hello
export CLASHREV_DOTENV_TEST_QUOTED="a b\nc"
CLASHREV_DOTENV_TEST_SINGLE='x=y z'
OTHER_TEST_VALUE=ignored
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	keys := []string{
		"CLASHREV_DOTENV_TEST_PLAIN",
		"CLASHREV_DOTENV_TEST_QUOTED",
		"CLASHREV_DOTENV_TEST_SINGLE",
		"OTHER_TEST_VALUE",
	}
	for _, key := range keys {
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Unsetenv(key) })
	}
	t.Setenv("CLASHREV_DOTENV_TEST_PLAIN", "from-env")

	loaded, err := Load(path, "CLASHREV_")
	if err != nil {
		t.Fatal(err)
	}
	if loaded != 2 {
		t.Fatalf("loaded=%d", loaded)
	}
	if got := os.Getenv("CLASHREV_DOTENV_TEST_PLAIN"); got != "from-env" {
		t.Fatalf("existing env overridden: %q", got)
	}
	if got := os.Getenv("CLASHREV_DOTENV_TEST_QUOTED"); got != "a b\nc" {
		t.Fatalf("quoted value=%q", got)
	}
	if got := os.Getenv("CLASHREV_DOTENV_TEST_SINGLE"); got != "x=y z" {
		t.Fatalf("single quoted value=%q", got)
	}
	if _, exists := os.LookupEnv("OTHER_TEST_VALUE"); exists {
		t.Fatal("non-prefixed key should be ignored")
	}
}

func TestLoadMissingAndMalformed(t *testing.T) {
	loaded, err := Load(filepath.Join(t.TempDir(), "missing.env"), "CLASHREV_")
	if err != nil || loaded != 0 {
		t.Fatalf("missing file loaded=%d err=%v", loaded, err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte("CLASHREV_BROKEN\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, "CLASHREV_"); err == nil {
		t.Fatal("malformed line should fail")
	}
	if err := os.WriteFile(path, []byte("not a key=value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, "CLASHREV_"); err == nil {
		t.Fatal("invalid key should fail")
	}
}
