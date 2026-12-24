package config

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Size is an amount of memory: a whole number with the unit MiB or GiB, or
// "none" for no limit, which is 0.
type Size int64

// Units of a Size.
const (
	MiB Size = 1 << 20
	GiB Size = 1 << 30
)

// MinMemoryLimit is the least node.memory_limit: a node needs about as much
// before it holds a single verdict.
const MinMemoryLimit = 210 * MiB

// noSize is how a Size of 0 is written.
const noSize = "none"

// UnmarshalText implements encoding.TextUnmarshaler.
func (s *Size) UnmarshalText(text []byte) error {
	if string(text) == noSize {
		*s = 0
		return nil
	}
	for _, u := range []struct {
		suffix string
		unit   Size
	}{{"MiB", MiB}, {"GiB", GiB}} {
		number, ok := strings.CutSuffix(string(text), u.suffix)
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(number), 10, 64)
		if err != nil || n < 1 || n > math.MaxInt64/int64(u.unit) {
			break
		}
		*s = Size(n) * u.unit
		return nil
	}
	return fmt.Errorf("invalid size %q: want a value like 290MiB or 2GiB, or none", text)
}

// String writes s as the configuration file does.
func (s Size) String() string {
	switch {
	case s == 0:
		return noSize
	case s%GiB == 0:
		return strconv.FormatInt(int64(s/GiB), 10) + "GiB"
	default:
		return strconv.FormatInt(int64(s/MiB), 10) + "MiB"
	}
}
