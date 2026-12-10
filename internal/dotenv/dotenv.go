// Package dotenv loads a small .env file for local runs. It intentionally
// supports only the subset used by ClashRev: KEY=VALUE lines, optional export,
// whole-line comments and single/double quoted values.
package dotenv

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strconv"
	"strings"
)

var keyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Load reads path and sets variables that are not already present in the
// process environment. When prefix is non-empty only matching keys are
// applied, so a local .env cannot accidentally override unrelated variables.
// A missing file is not an error; malformed lines are reported with line
// numbers.
func Load(path, prefix string) (int, error) {
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("打开 %s: %w", path, err)
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 1<<20)
	loaded := 0
	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		}
		key, rawValue, ok := strings.Cut(line, "=")
		if !ok {
			return loaded, fmt.Errorf("%s:%d: 缺少 =", path, lineNumber)
		}
		key = strings.TrimSpace(key)
		if !keyPattern.MatchString(key) {
			return loaded, fmt.Errorf("%s:%d: 变量名无效 %q", path, lineNumber, key)
		}
		if prefix != "" && !strings.HasPrefix(key, prefix) {
			continue
		}
		if _, exists := os.LookupEnv(key); exists {
			// Real environment variables win, matching docker compose and
			// most dotenv loaders.
			continue
		}
		if err := os.Setenv(key, parseValue(strings.TrimSpace(rawValue))); err != nil {
			return loaded, fmt.Errorf("%s:%d: 设置 %s 失败: %w", path, lineNumber, key, err)
		}
		loaded++
	}
	if err := scanner.Err(); err != nil {
		return loaded, fmt.Errorf("读取 %s: %w", path, err)
	}
	return loaded, nil
}

func parseValue(raw string) string {
	if len(raw) < 2 {
		return raw
	}
	if raw[0] == '"' && raw[len(raw)-1] == '"' {
		if unquoted, err := strconv.Unquote(raw); err == nil {
			return unquoted
		}
	}
	if raw[0] == '\'' && raw[len(raw)-1] == '\'' {
		return raw[1 : len(raw)-1]
	}
	return raw
}
