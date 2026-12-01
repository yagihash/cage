package state

import (
	"math/rand"
	"sort"
	"testing"
)

// ADR-039: between two ranks there is always another, whichever way the
// ranks were made; and a rank made at the ends stays short.
func TestRankBetweenAlwaysFits(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	ranks := []string{}
	insert := func(i int) {
		lo, hi := "", ""
		if i > 0 {
			lo = ranks[i-1]
		}
		if i < len(ranks) {
			hi = ranks[i]
		}
		r, err := rankBetween(lo, hi)
		if err != nil {
			t.Fatalf("between %q and %q: %v", lo, hi, err)
		}
		if !validRank(r) || r <= lo || (hi != "" && r >= hi) {
			t.Fatalf("between %q and %q gave %q", lo, hi, r)
		}
		ranks = append(ranks[:i], append([]string{r}, ranks[i:]...)...)
	}
	for range 3000 {
		insert(rng.Intn(len(ranks) + 1))
	}
	if !sort.StringsAreSorted(ranks) {
		t.Fatal("ranks are not in order")
	}
	// Always at the same place: the worst case for the length.
	ranks = nil
	for range 200 {
		insert(0)
	}
	for range 200 {
		insert(len(ranks))
	}
	insert(100)
	for range 200 {
		insert(101)
	}
	if !sort.StringsAreSorted(ranks) {
		t.Fatal("ranks are not in order")
	}
}

func TestRankEnds(t *testing.T) {
	r := ""
	for range 100 {
		next, _ := rankBetween(r, "")
		if next <= r {
			t.Fatalf("%q is not above %q", next, r)
		}
		r = next
	}
	if len(r) > 6 {
		t.Errorf("100 tasks added at the bottom made a rank of %d characters", len(r))
	}
	if _, err := rankBetween("b", "a"); err == nil {
		t.Error("a rank above its upper bound was taken")
	}
	if _, err := rankBetween("", "10"); err == nil {
		t.Error("a rank that ends in 0 was taken")
	}
}
