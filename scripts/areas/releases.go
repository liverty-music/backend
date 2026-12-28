package main

import (
	"bufio"
	"errors"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// cldrNumberedTag matches the tag of a CLDR release: `release-49`, or
// `release-49-1` for the point release 49.1. The repository also has tags such
// as `release-49-beta4` and `production/2026-10-27-1748z`.
var cldrNumberedTag = regexp.MustCompile(`^release-\d+(-\d+)*$`)

// newestCLDR reads release tags, one per line, and returns the newest of them
// and pin. It is an error when the pin or none of the tags is a numbered
// release: the check would then report "current" without having compared
// anything.
func newestCLDR(pin string, tags io.Reader) (string, error) {
	if !cldrNumberedTag.MatchString(pin) {
		return "", errors.New("the CLDR pin is not a numbered release: " + pin)
	}
	newest, found := pin, false
	lines := bufio.NewScanner(tags)
	for lines.Scan() {
		tag := strings.TrimSpace(lines.Text())
		if !cldrNumberedTag.MatchString(tag) {
			continue
		}
		found = true
		if slices.Compare(cldrVersion(tag), cldrVersion(newest)) > 0 {
			newest = tag
		}
	}
	if err := lines.Err(); err != nil {
		return "", err
	}
	if !found {
		return "", errors.New("no numbered CLDR release among the tags")
	}
	return newest, nil
}

// cldrVersion returns the numbers of a tag cldrNumberedTag matches: 49 and 1
// for `release-49-1`.
func cldrVersion(tag string) []int {
	var version []int
	for part := range strings.SplitSeq(strings.TrimPrefix(tag, "release-"), "-") {
		n, _ := strconv.Atoi(part)
		version = append(version, n)
	}
	return version
}
