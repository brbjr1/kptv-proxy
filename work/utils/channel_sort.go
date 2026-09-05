package utils

import (
	"regexp"
	"strconv"
	"strings"
)

var channelNumberPattern = regexp.MustCompile(`^\s*(\d+)(?:\.(\d+))?`)

// ChannelSortLess compares two channels by channel number when available,
// falling back to case-insensitive display name ordering.
func ChannelSortLess(aNumber, aName, bNumber, bName string) bool {
	aMajor, aMinor, aHas := parseChannelNumber(firstNonEmpty(aNumber, aName))
	bMajor, bMinor, bHas := parseChannelNumber(firstNonEmpty(bNumber, bName))

	if aHas && bHas {
		if aMajor != bMajor {
			return aMajor < bMajor
		}
		if aMinor != bMinor {
			return aMinor < bMinor
		}
	}
	if aHas != bHas {
		return aHas
	}
	return strings.ToLower(strings.TrimSpace(aName)) < strings.ToLower(strings.TrimSpace(bName))
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func parseChannelNumber(raw string) (major int, minor int, ok bool) {
	match := channelNumberPattern.FindString(strings.TrimSpace(raw))
	if match == "" {
		return 0, 0, false
	}
	groups := channelNumberPattern.FindStringSubmatch(strings.TrimSpace(raw))
	if len(groups) < 2 {
		return 0, 0, false
	}
	maj, err := strconv.Atoi(groups[1])
	if err != nil {
		return 0, 0, false
	}
	min := 0
	if len(groups) > 2 && groups[2] != "" {
		min, err = strconv.Atoi(groups[2])
		if err != nil {
			return 0, 0, false
		}
	}
	return maj, min, true
}
