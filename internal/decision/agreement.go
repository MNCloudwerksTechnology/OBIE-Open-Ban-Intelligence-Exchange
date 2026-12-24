package decision

import (
	"math"

	"github.com/MNCloudwerksTechnology/obie/internal/store"
)

// Agree is the store.Agreement of p: whether the votes on an indicator make
// it a block, as Evaluate decides, and which of them it does without. Of a
// block of this node's own (LocalAutoblock) all others are spare.
func (p Policy) Agree(votes []store.Vote) bool {
	// best are the two highest scores of a group, which counts as one.
	type best struct{ first, second float64 }
	var groups map[string]best
	total, count := 0.0, 0
	auto := false
	score := func(v *store.Vote) (float64, bool) {
		w := p.Weight(v.Publisher)
		return w * v.Confidence, w > 0
	}
	for i := range votes {
		s, counts := score(&votes[i])
		if !counts {
			continue
		}
		auto = auto || (p.LocalAutoblock && votes[i].Publisher == p.Self)
		group := p.Groups[votes[i].Publisher]
		if group == "" {
			total, count = total+s, count+1
			continue
		}
		if groups == nil {
			groups = map[string]best{}
		}
		b, seen := groups[group]
		switch {
		case !seen:
			b = best{s, math.Inf(-1)}
		case s > b.first:
			b = best{s, b.first}
		default:
			b.second = max(b.second, s)
		}
		groups[group] = b
	}
	for _, b := range groups {
		total, count = total+b.first, count+1
	}
	enough := func(score float64, publishers int) bool {
		return score >= p.Threshold-scoreTolerance && publishers >= p.Quorum
	}
	consensus := enough(total, count)
	if !consensus && !auto {
		return false
	}
	for i := range votes {
		v := &votes[i]
		s, counts := score(v)
		without, left := total-s, count-1
		if b, grouped := groups[p.Groups[v.Publisher]]; grouped && !math.IsInf(b.second, -1) {
			without, left = total, count
			if s == b.first {
				without += b.second - b.first
			}
		}
		v.Spare = !counts || auto || enough(without, left)
	}
	return true
}
