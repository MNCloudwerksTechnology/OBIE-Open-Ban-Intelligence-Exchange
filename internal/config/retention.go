package config

import (
	"fmt"
	"time"
)

// Retention is the most time the node keeps an address: a duration, or
// "none" for no limit, which is 0.
type Retention time.Duration

// Bounds of node.retention.
const (
	MinRetention = Retention(time.Hour)
	MaxRetention = Retention(3650 * day)
)

// noRetention is how a Retention of 0 is written.
const noRetention = "none"

// UnmarshalText implements encoding.TextUnmarshaler.
func (r *Retention) UnmarshalText(text []byte) error {
	if string(text) == noRetention {
		*r = 0
		return nil
	}
	d, err := ParseDuration(string(text))
	if err != nil {
		return fmt.Errorf("%w, or none", err)
	}
	if d == 0 {
		return fmt.Errorf("invalid duration %q: want at least %s, or none", text, MinRetention)
	}
	*r = Retention(d)
	return nil
}

// Std returns r as a time.Duration; 0 for no limit.
func (r Retention) Std() time.Duration { return time.Duration(r) }

// Limit returns d, or r if that is a shorter limit.
func (r Retention) Limit(d time.Duration) time.Duration {
	if r > 0 {
		return min(d, r.Std())
	}
	return d
}

// String writes r as the configuration file does.
func (r Retention) String() string {
	if r == 0 {
		return noRetention
	}
	return Duration(r).String()
}
