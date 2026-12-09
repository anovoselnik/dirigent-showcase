package githubapi

import (
	"regexp"
	"strconv"
	"strings"
)

var (
	markdownHeading   = regexp.MustCompile(`^#{1,6}\s`)
	blockedByHeading  = regexp.MustCompile(`(?i)^#{1,6}\s+blocked\s+by\b`)
	markdownListItem  = regexp.MustCompile(`^(?:[-*+]|[0-9]+[.)])\s+`)
	blockedByLine     = regexp.MustCompile(`(?i)^[*_]*blocked\s+by\b`)
	sameRepoReference = regexp.MustCompile(`(?:^|[^\w/#])#([1-9][0-9]*)\b`)
)

// BlockedByReferences returns same-repository issue numbers that a markdown
// "Blocked by" heading, its list items, or a "Blocked by #N" line mention.
// The worker does not honour these as prerequisites; see
// docs/project-development.md for the supported forms.
func BlockedByReferences(body string) []int64 {
	var numbers []int64
	seen := map[int64]bool{}
	inSection, inFence := false, false
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if markdownHeading.MatchString(line) {
			inSection = blockedByHeading.MatchString(line)
			continue
		}
		item := markdownListItem.ReplaceAllString(line, "")
		if !(inSection && item != line) && !blockedByLine.MatchString(item) {
			continue
		}
		for _, match := range sameRepoReference.FindAllStringSubmatch(item, -1) {
			number, err := strconv.ParseInt(match[1], 10, 64)
			if err != nil || seen[number] {
				continue
			}
			seen[number] = true
			numbers = append(numbers, number)
		}
	}
	return numbers
}
