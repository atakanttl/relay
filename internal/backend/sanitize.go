package backend

import (
	"regexp"
	"strings"
)

// ansiCtrlRe matches CSI, OSC, and other ANSI escape sequences so untrusted agent output
// cannot clear or corrupt the user's terminal when printed in normal (non-raw) mode.
var ansiCtrlRe = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])`)

// SanitizeDisplayText strips terminal escape sequences and unsafe C0 control bytes
// while preserving printable characters, tabs, and newlines.
func SanitizeDisplayText(s string) string {
	cleaned := ansiCtrlRe.ReplaceAllString(s, "")
	var b strings.Builder
	b.Grow(len(cleaned))
	for _, r := range cleaned {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r == '\r':
			// drop raw CR to prevent line overwrites
		case r < 0x20 || r == 0x7f:
			// drop other control bytes
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

var gitOverrideEnvKeys = map[string]bool{
	"GIT_DIR":                          true,
	"GIT_WORK_TREE":                    true,
	"GIT_INDEX_FILE":                   true,
	"GIT_OBJECT_DIRECTORY":             true,
	"GIT_ALTERNATE_OBJECT_DIRECTORIES": true,
	"GIT_COMMON_DIR":                   true,
	"GIT_PREFIX":                       true,
	"GIT_SUPER_PREFIX":                 true,
}

// CleanGitEnv returns a copy of env without Git repository overrides.
func CleanGitEnv(env []string) []string {
	return cleanGitEnv(env)
}

// cleanGitEnv strips inherited repository-selection Git variables so independent
// git operations and child agents always respect their own working directory.
func cleanGitEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		key := kv
		if idx := strings.IndexByte(kv, '='); idx >= 0 {
			key = kv[:idx]
		}
		if gitOverrideEnvKeys[key] {
			continue
		}
		out = append(out, kv)
	}
	return out
}
