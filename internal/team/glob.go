package team

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

const maxBraceExpansions = 1024

// ExpandBraces expands {a,b} brace expressions (including nested and multiple
// braces) into concrete glob patterns.
func ExpandBraces(pattern string) ([]string, error) {
	if pattern == "" {
		return nil, errors.New("empty glob pattern")
	}
	res, err := expandBracesRec(pattern)
	if err != nil {
		return nil, err
	}
	if len(res) > maxBraceExpansions {
		return nil, fmt.Errorf("glob pattern %q exceeds max brace expansions (%d)", pattern, maxBraceExpansions)
	}
	return res, nil
}

func expandBracesRec(pattern string) ([]string, error) {
	openIdx := -1
	depth := 0
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '{':
			if depth == 0 {
				openIdx = i
			}
			depth++
		case '}':
			if depth == 0 {
				return nil, fmt.Errorf("unmatched '}' in glob %q", pattern)
			}
			depth--
			if depth == 0 && openIdx >= 0 {
				prefix := pattern[:openIdx]
				interior := pattern[openIdx+1 : i]
				suffix := pattern[i+1:]

				if interior == "" {
					return nil, fmt.Errorf("empty '{}' in glob %q", pattern)
				}

				alts := splitTopLevelCommas(interior)
				suffixExp, err := expandBracesRec(suffix)
				if err != nil {
					return nil, err
				}

				var out []string
				for _, alt := range alts {
					if alt == "" {
						return nil, fmt.Errorf("empty branch in braces in glob %q", pattern)
					}
					altExp, err := expandBracesRec(alt)
					if err != nil {
						return nil, err
					}
					for _, a := range altExp {
						for _, s := range suffixExp {
							out = append(out, prefix+a+s)
							if len(out) > maxBraceExpansions {
								return nil, fmt.Errorf("glob pattern %q exceeds max brace expansions (%d)", pattern, maxBraceExpansions)
							}
						}
					}
				}
				return out, nil
			}
		}
	}
	if depth > 0 {
		return nil, fmt.Errorf("unclosed '{' in glob %q", pattern)
	}
	return []string{pattern}, nil
}

func splitTopLevelCommas(s string) []string {
	var parts []string
	depth := 0
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, s[start:])
	return parts
}

// ValidateGlob checks that pattern is a valid repo-relative glob in our subset
// (exact paths, dir/**, single-segment *, and {a,b} brace expansion).
func ValidateGlob(pattern string) error {
	if strings.TrimSpace(pattern) == "" {
		return errors.New("glob pattern cannot be empty")
	}
	if strings.ContainsRune(pattern, '\\') {
		return fmt.Errorf("glob %q must use forward slashes", pattern)
	}
	if strings.HasPrefix(pattern, "/") || filepath.IsAbs(pattern) {
		return fmt.Errorf("glob %q must be repo-relative, not absolute", pattern)
	}
	// Check Windows-style drive prefix like C:/foo
	if len(pattern) >= 2 && pattern[1] == ':' && ((pattern[0] >= 'a' && pattern[0] <= 'z') || (pattern[0] >= 'A' && pattern[0] <= 'Z')) {
		return fmt.Errorf("glob %q must be repo-relative, not absolute", pattern)
	}

	expanded, err := ExpandBraces(pattern)
	if err != nil {
		return err
	}
	for _, p := range expanded {
		if strings.HasSuffix(p, "/") {
			return fmt.Errorf("glob %q must not end with '/'", pattern)
		}
		segs := strings.Split(p, "/")
		for _, seg := range segs {
			if seg == "" {
				return fmt.Errorf("glob %q contains empty path segment", pattern)
			}
			if seg == "." || seg == ".." {
				return fmt.Errorf("glob %q must not contain '.' or '..' traversal", pattern)
			}
		}
	}
	return nil
}

func normalizeRelPath(relPath string) (string, bool) {
	if relPath == "" {
		return "", false
	}
	p := filepath.ToSlash(relPath)
	p = strings.TrimPrefix(p, "./")
	if p == "" || strings.HasPrefix(p, "/") {
		return "", false
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	return cleaned, true
}

// MatchGlob reports whether relPath matches pattern.
func MatchGlob(pattern, relPath string) bool {
	norm, ok := normalizeRelPath(relPath)
	if !ok {
		return false
	}
	expanded, err := ExpandBraces(pattern)
	if err != nil {
		return false
	}
	pathSegs := strings.Split(norm, "/")
	for _, p := range expanded {
		pSegs := strings.Split(p, "/")
		if matchSegs(pSegs, pathSegs) {
			return true
		}
	}
	return false
}

func matchSegs(pSegs, pathSegs []string) bool {
	type key struct{ i, j int }
	memo := make(map[key]bool)
	var dp func(i, j int) bool
	dp = func(i, j int) bool {
		if v, ok := memo[key{i, j}]; ok {
			return v
		}
		var res bool
		switch {
		case i == len(pSegs) && j == len(pathSegs):
			res = true
		case i < len(pSegs) && pSegs[i] == "**":
			if i == len(pSegs)-1 {
				// Trailing ** requires at least 1 segment (dir/** does not match dir itself).
				res = j < len(pathSegs)
			} else {
				res = dp(i+1, j) || (j < len(pathSegs) && dp(i, j+1))
			}
		case i == len(pSegs) || j == len(pathSegs):
			res = false
		default:
			res = matchSegment(pSegs[i], pathSegs[j]) && dp(i+1, j+1)
		}
		memo[key{i, j}] = res
		return res
	}
	return dp(0, 0)
}

// matchSegment matches a single path segment against a pattern with '*' wildcards.
func matchSegment(pat, seg string) bool {
	px, sx := 0, 0
	starIdx, matchIdx := -1, 0
	for sx < len(seg) {
		if px < len(pat) && pat[px] == '*' {
			starIdx = px
			matchIdx = sx
			px++
		} else if px < len(pat) && pat[px] == seg[sx] {
			px++
			sx++
		} else if starIdx != -1 {
			px = starIdx + 1
			matchIdx++
			sx = matchIdx
		} else {
			return false
		}
	}
	for px < len(pat) && pat[px] == '*' {
		px++
	}
	return px == len(pat)
}

// GlobsIntersect reports whether there exists at least one repo-relative path
// that could match both glob patterns a and b.
func GlobsIntersect(a, b string) bool {
	aExp, err := ExpandBraces(a)
	if err != nil {
		return false
	}
	bExp, err := ExpandBraces(b)
	if err != nil {
		return false
	}
	for _, pa := range aExp {
		pSegs := strings.Split(pa, "/")
		for _, pb := range bExp {
			qSegs := strings.Split(pb, "/")
			if segsIntersect(pSegs, qSegs) {
				return true
			}
		}
	}
	return false
}

func segsIntersect(p, q []string) bool {
	type key struct{ i, j int }
	memo := make(map[key]bool)
	var dp func(i, j int) bool
	dp = func(i, j int) bool {
		if v, ok := memo[key{i, j}]; ok {
			return v
		}
		var res bool
		switch {
		case i == len(p) && j == len(q):
			res = true
		case i < len(p) && p[i] == "**":
			if i == len(p)-1 {
				// Trailing ** must consume at least one segment.
				if j < len(q) {
					if dp(i+1, j+1) || dp(i, j+1) {
						res = true
					} else if q[j] == "**" && j < len(q)-1 {
						// q[j] can match 0 segments, let p[i] match q[j+1..]
						res = dp(i, j+1)
					}
				}
			} else {
				// Middle ** can match 0 or more segments.
				res = dp(i+1, j) || (j < len(q) && dp(i, j+1))
			}
		case j < len(q) && q[j] == "**":
			if j == len(q)-1 {
				if i < len(p) {
					res = dp(i+1, j+1) || dp(i+1, j)
				}
			} else {
				res = dp(i, j+1) || (i < len(p) && dp(i+1, j))
			}
		case i == len(p) || j == len(q):
			res = false
		default:
			res = segmentPatternsIntersect(p[i], q[j]) && dp(i+1, j+1)
		}
		memo[key{i, j}] = res
		return res
	}
	return dp(0, 0)
}

func segmentPatternsIntersect(a, b string) bool {
	type key struct{ x, y int }
	memo := make(map[key]bool)
	var dp func(x, y int) bool
	dp = func(x, y int) bool {
		if v, ok := memo[key{x, y}]; ok {
			return v
		}
		var res bool
		switch {
		case x == len(a) && y == len(b):
			res = true
		case x < len(a) && a[x] == '*':
			res = dp(x+1, y) || (y < len(b) && dp(x, y+1))
		case y < len(b) && b[y] == '*':
			res = dp(x, y+1) || (x < len(a) && dp(x+1, y))
		case x == len(a) || y == len(b):
			res = false
		default:
			res = a[x] == b[y] && dp(x+1, y+1)
		}
		memo[key{x, y}] = res
		return res
	}
	return dp(0, 0)
}

// GlobCovers reports whether every path matching subset also matches container.
func GlobCovers(container, subset string) bool {
	contExp, err := ExpandBraces(container)
	if err != nil {
		return false
	}
	subExp, err := ExpandBraces(subset)
	if err != nil {
		return false
	}
	for _, s := range subExp {
		sSegs := strings.Split(s, "/")
		covered := false
		for _, c := range contExp {
			cSegs := strings.Split(c, "/")
			if segsCover(cSegs, sSegs) {
				covered = true
				break
			}
		}
		if !covered {
			return false
		}
	}
	return true
}

func segsCover(c, s []string) bool {
	type key struct{ i, j int }
	memo := make(map[key]bool)
	var dp func(i, j int) bool
	dp = func(i, j int) bool {
		if v, ok := memo[key{i, j}]; ok {
			return v
		}
		var res bool
		switch {
		case i == len(c) && j == len(s):
			res = true
		case i < len(c) && c[i] == "**":
			if i == len(c)-1 {
				// Trailing ** covers any remaining 1+ segments in s.
				res = hasAtLeastOneSegment(s[j:])
			} else {
				// Middle ** covers 0 or more segments.
				res = dp(i+1, j) || (j < len(s) && dp(i, j+1))
			}
		case j < len(s) && s[j] == "**":
			// Non-** segment in c cannot cover arbitrary ** in s.
			res = false
		case i == len(c) || j == len(s):
			res = false
		default:
			res = segCovers(c[i], s[j]) && dp(i+1, j+1)
		}
		memo[key{i, j}] = res
		return res
	}
	return dp(0, 0)
}

func hasAtLeastOneSegment(segs []string) bool {
	if len(segs) == 0 {
		return false
	}
	for _, seg := range segs {
		if seg != "**" {
			return true
		}
	}
	// If all remaining segments are **, trailing ** guarantees >= 1 segment.
	return segs[len(segs)-1] == "**"
}

func segCovers(cSeg, sSeg string) bool {
	type key struct{ x, y int }
	memo := make(map[key]bool)
	var dp func(x, y int) bool
	dp = func(x, y int) bool {
		if v, ok := memo[key{x, y}]; ok {
			return v
		}
		var res bool
		switch {
		case x == len(cSeg) && y == len(sSeg):
			res = true
		case x < len(cSeg) && cSeg[x] == '*':
			res = dp(x+1, y) || (y < len(sSeg) && dp(x, y+1))
		case y < len(sSeg) && sSeg[y] == '*':
			res = false
		case x == len(cSeg) || y == len(sSeg):
			res = false
		default:
			res = cSeg[x] == sSeg[y] && dp(x+1, y+1)
		}
		memo[key{x, y}] = res
		return res
	}
	return dp(0, 0)
}

// GlobsCoverPattern reports whether the union of owners covers the scaffold pattern.
// For concrete scaffold paths (or brace-expanded concrete branches), at least one
// owner must cover the branch. For wildcard scaffolds (e.g. internal/provider/*/stub.go),
// at least one owner must intersect it and every matching file in existingFiles must
// be owned by some owner.
func GlobsCoverPattern(owners []string, scaffold string, existingFiles []string) bool {
	scExp, err := ExpandBraces(scaffold)
	if err != nil {
		return false
	}
	for _, sc := range scExp {
		coveredDirectly := false
		for _, o := range owners {
			if GlobCovers(o, sc) {
				coveredDirectly = true
				break
			}
		}
		if coveredDirectly {
			continue
		}

		// If sc has no wildcards, it's a concrete path that wasn't covered.
		if !strings.ContainsRune(sc, '*') {
			return false
		}

		// Wildcard scaffold: at least one owner must intersect it.
		intersectsAny := false
		for _, o := range owners {
			if GlobsIntersect(o, sc) {
				intersectsAny = true
				break
			}
		}
		if !intersectsAny {
			return false
		}

		// And no existing matching file may be unowned.
		for _, f := range existingFiles {
			if !MatchGlob(sc, f) {
				continue
			}
			owned := false
			for _, o := range owners {
				if MatchGlob(o, f) {
					owned = true
					break
				}
			}
			if !owned {
				return false
			}
		}
	}
	return true
}
