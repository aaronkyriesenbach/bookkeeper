package config

import (
	"slices"

	"github.com/bmatcuk/doublestar/v4"
)

func (n Notices) Empty() bool {
	return len(n.Durations) == 0 && !n.Final
}

func (n Notices) Period() Duration {
	if len(n.Durations) == 0 {
		return 0
	}
	return slices.Max(n.Durations)
}

func (n Notices) Floor() Duration {
	if len(n.Durations) == 0 {
		return 0
	}
	return slices.Min(n.Durations)
}

func MatchGlob(pattern, name string) bool {
	matched, err := doublestar.Match(pattern, name)
	return err == nil && matched
}
