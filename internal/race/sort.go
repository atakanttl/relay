package race

import "sort"

// SortEntries orders entries best-first, in place (stable):
//  1. check passed < check failed < no check
//  2. status done < timeout < error < other
//  3. smaller diff (insertions+deletions, then files); missing diff last
//  4. faster duration; non-positive durations last
func SortEntries(entries []EntryRecord) {
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := &entries[i], &entries[j]
		if ra, rb := checkRank(a), checkRank(b); ra != rb {
			return ra < rb
		}
		if ra, rb := statusRank(a.Status), statusRank(b.Status); ra != rb {
			return ra < rb
		}
		if a.Diff != nil && b.Diff != nil {
			if ca, cb := a.Diff.Insertions+a.Diff.Deletions, b.Diff.Insertions+b.Diff.Deletions; ca != cb {
				return ca < cb
			}
			if a.Diff.Files != b.Diff.Files {
				return a.Diff.Files < b.Diff.Files
			}
		} else if a.Diff != nil || b.Diff != nil {
			return a.Diff != nil // nil diff ranks after non-nil
		}
		da, db := a.DurationMs, b.DurationMs
		switch {
		case da > 0 && db > 0:
			return da < db
		case da > 0 || db > 0:
			return da > 0 // non-positive duration ranks after positive
		}
		return false
	})
}

func checkRank(e *EntryRecord) int {
	switch {
	case e.Check == nil:
		return 2
	case e.Check.ExitCode == 0 && !e.Check.TimedOut:
		return 0
	default:
		return 1
	}
}

func statusRank(s string) int {
	switch s {
	case StatusDone:
		return 0
	case StatusTimeout:
		return 1
	case StatusError:
		return 2
	default:
		return 3
	}
}
