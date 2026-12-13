package team

import (
	"reflect"
	"testing"
)

func TestExpandBraces(t *testing.T) {
	tests := []struct {
		pattern string
		want    []string
		wantErr bool
	}{
		{"internal/team/types.go", []string{"internal/team/types.go"}, false},
		{"a/{b,c}/**", []string{"a/b/**", "a/c/**"}, false},
		{"{a,b}/{c,d}.go", []string{"a/c.go", "a/d.go", "b/c.go", "b/d.go"}, false},
		{"internal/{a,b/{c,d}}/**", []string{"internal/a/**", "internal/b/c/**", "internal/b/d/**"}, false},
		{"", nil, true},
		{"a/{b,c", nil, true},
		{"a/b,c}", nil, true},
		{"a/{}/b", nil, true},
		{"a/{b,}/c", nil, true},
	}

	for _, tc := range tests {
		got, err := ExpandBraces(tc.pattern)
		if (err != nil) != tc.wantErr {
			t.Errorf("ExpandBraces(%q) err = %v, wantErr = %v", tc.pattern, err, tc.wantErr)
			continue
		}
		if !tc.wantErr && !reflect.DeepEqual(got, tc.want) {
			t.Errorf("ExpandBraces(%q) = %v, want %v", tc.pattern, got, tc.want)
		}
	}
}

func TestValidateGlob(t *testing.T) {
	valid := []string{
		"go.mod",
		"internal/team/**",
		"internal/*.go",
		"internal/provider/{agy,opencodego}/**",
		"internal/provider/*/stub.go",
	}
	for _, g := range valid {
		if err := ValidateGlob(g); err != nil {
			t.Errorf("ValidateGlob(%q) unexpected error: %v", g, err)
		}
	}

	invalid := []string{
		"",
		"   ",
		"/abs/path.go",
		"../escape.go",
		"a/../b.go",
		"./rel.go",
		"a//b.go",
		"a/dir/",
		`a\b.go`,
		"a/{b,c",
		"C:/win/path.go",
	}
	for _, g := range invalid {
		if err := ValidateGlob(g); err == nil {
			t.Errorf("ValidateGlob(%q) expected error, got nil", g)
		}
	}
}

func TestMatchGlob(t *testing.T) {
	tests := []struct {
		pattern string
		path    string
		want    bool
	}{
		{"go.mod", "go.mod", true},
		{"go.mod", "sub/go.mod", false},
		{"internal/team/**", "internal/team/spec.go", true},
		{"internal/team/**", "internal/team/sub/x.go", true},
		{"internal/team/**", "internal/team", false},
		{"internal/*.go", "internal/foo.go", true},
		{"internal/*.go", "internal/sub/foo.go", false},
		{"internal/provider/*/stub.go", "internal/provider/claude/stub.go", true},
		{"internal/provider/*/stub.go", "internal/provider/a/b/stub.go", false},
		{"a/{b,c}/**", "a/c/x.go", true},
		{"a/{b,c}/**", "a/d/x.go", false},
		{"a/**/stub.go", "a/stub.go", true},
		{"a/**/stub.go", "a/x/y/stub.go", true},
		{"internal/**", "./internal/foo.go", true},
		{"internal/**", "../internal/foo.go", false},
	}

	for _, tc := range tests {
		got := MatchGlob(tc.pattern, tc.path)
		if got != tc.want {
			t.Errorf("MatchGlob(%q, %q) = %v, want %v", tc.pattern, tc.path, got, tc.want)
		}
	}
}

func TestGlobsIntersect(t *testing.T) {
	overlapping := [][2]string{
		{"a/**", "a/b.go"},
		{"a/b.go", "a/**"},
		{"internal/provider/*/stub.go", "internal/provider/claude/**"},
		{"a/{b,c}/**", "a/c/x.go"},
		{"internal/*.go", "internal/foo.go"},
		{"internal/*.go", "internal/foo*"},
		{"internal/{a,b}/*.go", "internal/b/file.go"},
		{"a/**/stub.go", "a/stub.go"},
		{"a/**", "a/b/**"},
	}
	for _, pair := range overlapping {
		if !GlobsIntersect(pair[0], pair[1]) {
			t.Errorf("GlobsIntersect(%q, %q) = false, want true", pair[0], pair[1])
		}
	}

	disjoint := [][2]string{
		{"internal/a/**", "internal/b/**"},
		{"a/*.go", "a/sub/x.go"},
		{"internal/*.go", "internal/*.ts"},
		{"internal/provider/claude/**", "internal/provider/codex/**"},
		{"a/{b,c}/**", "a/d/**"},
		{"a/**", "a"},
		{"a/**/b.go", "a/x/c.go"},
	}
	for _, pair := range disjoint {
		if GlobsIntersect(pair[0], pair[1]) {
			t.Errorf("GlobsIntersect(%q, %q) = true, want false", pair[0], pair[1])
		}
	}
}

func TestGlobCoversAndGlobsCoverPattern(t *testing.T) {
	if !GlobCovers("internal/provider/claude/**", "internal/provider/claude/stub.go") {
		t.Error("expected claude/** to cover claude/stub.go")
	}
	if !GlobCovers("internal/**", "internal/provider/**") {
		t.Error("expected internal/** to cover internal/provider/**")
	}
	if !GlobCovers("internal/*.go", "internal/foo*.go") {
		t.Error("expected internal/*.go to cover internal/foo*.go")
	}
	if GlobCovers("internal/*.go", "internal/*") {
		t.Error("internal/*.go should not cover internal/*")
	}
	if GlobCovers("internal/provider/claude/**", "internal/provider/*/stub.go") {
		t.Error("claude/** should not cover */stub.go")
	}

	owners := []string{
		"internal/provider/claude/**",
		"internal/provider/codex/**",
	}
	if !GlobsCoverPattern(owners, "internal/provider/claude/stub.go", nil) {
		t.Error("expected owners to cover concrete claude stub")
	}
	if GlobsCoverPattern(owners, "internal/provider/agy/stub.go", nil) {
		t.Error("expected owners NOT to cover unowned agy stub")
	}
	if !GlobsCoverPattern(owners, "internal/provider/{claude,codex}/stub.go", nil) {
		t.Error("expected owners to cover brace-expanded stubs")
	}
	if GlobsCoverPattern(owners, "internal/provider/{claude,agy}/stub.go", nil) {
		t.Error("expected owners NOT to cover brace-expanded stub with unowned agy")
	}
	if !GlobsCoverPattern(owners, "internal/provider/*/stub.go", []string{"internal/provider/claude/stub.go", "internal/provider/codex/stub.go"}) {
		t.Error("expected owners to cover wildcard stub when all existing files are owned")
	}
	if GlobsCoverPattern(owners, "internal/provider/*/stub.go", []string{"internal/provider/claude/stub.go", "internal/provider/agy/stub.go"}) {
		t.Error("expected owners NOT to cover wildcard stub when an existing file is unowned")
	}
}
