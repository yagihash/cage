package state

import "fmt"

// A rank is a string that orders the tasks (ADR-039). Ranks compare as bytes,
// which is how SQLite compares text, and between any two ranks there is
// another, so that moving a task writes only its own rank.
//
// A rank is a fraction in base 36, written without the leading "0.": its
// digits are 0-9 then a-z, and it does not end in 0 (that would be the same
// fraction as the one without the 0, and a rank below it could not be made).
const rankDigits = "0123456789abcdefghijklmnopqrstuvwxyz"

const rankBase = len(rankDigits)

func rankDigit(c byte) int {
	for i := range len(rankDigits) {
		if rankDigits[i] == c {
			return i
		}
	}
	return -1
}

func validRank(r string) bool {
	if r == "" || r[len(r)-1] == '0' {
		return false
	}
	for i := range len(r) {
		if rankDigit(r[i]) < 0 {
			return false
		}
	}
	return true
}

// rankBetween returns a rank above a and below b. "" for a means no rank
// below, "" for b no rank above. It is the first rank above a when b is
// open and the first below b when a is open, so that adding at the bottom
// (or the top) many times makes ranks that grow slowly.
func rankBetween(a, b string) (string, error) {
	if (a != "" && !validRank(a)) || (b != "" && !validRank(b)) {
		return "", fmt.Errorf("bad rank %q or %q", a, b)
	}
	if b != "" && a >= b {
		return "", fmt.Errorf("rank %q is not below %q", a, b)
	}
	return between(a, b), nil
}

// between is rankBetween for valid ranks with a below b.
func between(a, b string) string {
	if b != "" {
		// Take the digits the two share, a being read as followed by 0s.
		n := 0
		for n < len(b) && digitAt(a, n) == b[n] {
			n++
		}
		if n > 0 {
			rest := ""
			if n < len(a) {
				rest = a[n:]
			}
			return b[:n] + between(rest, b[n:])
		}
	}
	da, db := 0, rankBase
	if a != "" {
		da = rankDigit(a[0])
	}
	if b != "" {
		db = rankDigit(b[0])
	}
	if db-da > 1 {
		switch {
		case a == "" && b == "":
			return string(rankDigits[rankBase/2])
		case b == "":
			return string(rankDigits[da+1])
		case a == "":
			return string(rankDigits[db-1])
		}
		return string(rankDigits[(da+db)/2])
	}
	// The first digits are next to each other.
	if len(b) > 1 {
		return b[:1]
	}
	rest := ""
	if len(a) > 1 {
		rest = a[1:]
	}
	return string(rankDigits[da]) + between(rest, "")
}

func digitAt(a string, i int) byte {
	if i < len(a) {
		return a[i]
	}
	return '0'
}
