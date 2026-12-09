package taskprocess

import (
	"strconv"
	"strings"
)

func itoa(v int) string            { return strconv.Itoa(v) }
func atoi(s string) (int, error)   { return strconv.Atoi(strings.TrimSpace(s)) }
func splitLines(s string) []string { return strings.Fields(s) }
