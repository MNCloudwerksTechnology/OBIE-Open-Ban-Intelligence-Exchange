package decision

import (
	"encoding/hex"
	"slices"
	"strings"
	"unique"
)

// Contributor is a verdict that counts in a block: its publisher, its
// event ID, and the trust weight and confidence it counted with
// (ADR 0032).
type Contributor struct {
	PeerID, EventID    string
	Weight, Confidence float64
	// Group is the publisher's group, if any (ADR 0043).
	Group string
}

// GroupsOf returns how the groups of contributors count, by label; nil if
// none has a group.
func GroupsOf(contributors []Contributor) []GroupTally {
	var out []GroupTally
	for _, c := range contributors {
		if c.Group != "" {
			out = addToGroup(out, c.Group, c.Weight*c.Confidence)
		}
	}
	return out
}

// addToGroup adds a publisher's score to its group in tallies, which are
// ordered by label.
func addToGroup(tallies []GroupTally, group string, score float64) []GroupTally {
	i, found := slices.BinarySearchFunc(tallies, group, func(t GroupTally, g string) int { return strings.Compare(t.Group, g) })
	if !found {
		return slices.Insert(tallies, i, GroupTally{Group: group, Publishers: 1, Score: score})
	}
	tallies[i].Publishers++
	tallies[i].Score = max(tallies[i].Score, score)
	return tallies
}

// keptContributor is a Contributor of a kept block, kept compactly so that
// the block change stream can name it when the block ends: the publisher
// and its group interned (the zero handle for no group) and the event ID as the 16 bytes of its UUID.
type keptContributor struct {
	publisher          unique.Handle[string]
	eventID            [16]byte
	weight, confidence float64
	group              unique.Handle[string]
}

// keptContributorsOf returns the contributions that count, compactly, in
// their order; nil if none does.
func keptContributorsOf(contributions []Contribution) []keptContributor {
	n := 0
	for i := range contributions {
		if contributions[i].Contributes {
			n++
		}
	}
	if n == 0 {
		return nil
	}
	out := make([]keptContributor, 0, n)
	for i := range contributions {
		c := &contributions[i]
		if c.Contributes {
			k := keptContributor{publisher: unique.Make(c.PeerID), eventID: uuidBytes(c.EventID), weight: c.Weight,
				confidence: c.Confidence}
			if c.Group != "" {
				k.group = unique.Make(c.Group)
			}
			out = append(out, k)
		}
	}
	return out
}

// contributorsOf returns the kept contributors in their order; an empty,
// non-nil list if there are none.
func contributorsOf(kept []keptContributor) []Contributor {
	out := make([]Contributor, len(kept))
	for i, k := range kept {
		out[i] = Contributor{PeerID: k.publisher.Value(), EventID: uuidString(k.eventID), Weight: k.weight,
			Confidence: k.confidence}
		if k.group != (unique.Handle[string]{}) {
			out[i].Group = k.group.Value()
		}
	}
	return out
}

// uuidBytes returns the 16 bytes of a UUID in canonical form, as every
// event ID is ([ENV-2]); the zero UUID if id is not one.
func uuidBytes(id string) [16]byte {
	var b [16]byte
	if len(id) != 36 || id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' {
		return [16]byte{}
	}
	hexDigits := id[0:8] + id[9:13] + id[14:18] + id[19:23] + id[24:36]
	if _, err := hex.Decode(b[:], []byte(hexDigits)); err != nil {
		return [16]byte{}
	}
	return b
}

// uuidString formats the 16 bytes of a UUID in canonical lower-case form;
// empty for the zero UUID, which no event ID is.
func uuidString(b [16]byte) string {
	if b == ([16]byte{}) {
		return ""
	}
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}
