package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// result is the outcome of one check; problem is empty if it passed.
type result struct {
	rule, what, problem string
}

// limits are how long the checks wait.
type limits struct {
	// connect is for the program to start, connect and subscribe; relay for
	// an event to pass; quiet is how long nothing may arrive.
	connect, relay, quiet time.Duration
	// settle is for the peers to join each other's GossipSub mesh; longer
	// than a heartbeat (1 s). An event sent before is not passed on.
	settle time.Duration
}

var defaultLimits = limits{connect: 2 * time.Minute, relay: 10 * time.Second, quiet: 4 * time.Second, settle: 3 * time.Second}

// checker runs the checks with two probes. What lies between them, one
// program or two in a row, has to behave like one node.
type checker struct {
	a, b    *probe
	limits  limits
	results []result
	// issued are the test verdicts by the probe that signed them, for the
	// withdrawal at the end.
	issued map[*probe][]string
	stop   func() error
}

func (c *checker) report(rule, what, problem string) bool {
	c.results = append(c.results, result{rule, what, problem})
	return problem == ""
}

// verdict returns a new verdict signed by p.
func (c *checker) verdict(p *probe) (id, event string) {
	id, event = verdict(p.key, time.Now(), nil)
	c.issued[p] = append(c.issued[p], id)
	return id, event
}

// run runs every check. It ends early if there is nothing to talk to.
func (c *checker) run(ctx context.Context) []result {
	c.issued = map[*probe][]string{}
	defer c.withdraw(ctx)
	if !c.topic(ctx) {
		return c.results
	}
	first, ok := c.relay(ctx)
	if !ok {
		return c.results
	}
	c.messageID(ctx, first)
	c.withdrawal(ctx, first)
	c.drops(ctx, first)
	return c.results
}

// topic: the program connects over TCP with Noise and yamux, which is all the
// probes speak, and subscribes to the topic.
func (c *checker) topic(ctx context.Context) bool {
	const what = "subscribes to " + topicName
	deadline := time.Now().Add(c.limits.connect)
	for _, p := range []*probe{c.a, c.b} {
		for !p.await(ctx, 500*time.Millisecond, p.onTopic) {
			if c.stop != nil && c.stop() != nil {
				return c.report("TRN-1", what, "the program ended: "+c.stop().Error())
			}
			if ctx.Err() != nil || time.Now().After(deadline) {
				p.mu.Lock()
				defer p.mu.Unlock()
				problem := "nothing connected to probe " + p.name
				if p.out != nil {
					problem = fmt.Sprintf("the peer of probe %s subscribed to %q only", p.name, p.topics)
				}
				return c.report("TRN-1", what, problem)
			}
		}
	}
	for _, p := range []*probe{c.a, c.b} {
		if err := p.join(); err != nil {
			return c.report("TRN-1", what, "probe "+p.name+" cannot join its mesh: "+err.Error())
		}
	}
	c.b.await(ctx, c.limits.settle, func() bool { return false })
	return c.report("TRN-1", what, "")
}

// relay: a verdict that enters at one side leaves at the other, byte by byte
// the same and without an author.
func (c *checker) relay(ctx context.Context) (id string, ok bool) {
	id, event := c.verdict(c.a)
	if err := c.a.publish(event); err != nil {
		return id, c.report("RCV-1", "relays a verdict", err.Error())
	}
	if !c.b.await(ctx, c.limits.relay, func() bool { return c.b.count(id) > 0 }) {
		return id, c.report("RCV-1", "relays a verdict", "it did not arrive on the other side")
	}
	c.report("RCV-1", "relays a verdict", "")
	m, _ := c.b.received(id)
	problem := ""
	if m.data != event {
		problem = "it arrived as " + m.data
	}
	c.report("TRN-2", "passes the event on byte by byte", problem)
	problem = ""
	if len(m.envelope) > 0 {
		problem = "it carries " + strings.Join(m.envelope, ", ")
	}
	c.report("ID-3", "adds no author, sequence number or signature to the message", problem)
	problem = ""
	if m.topic != topicName {
		problem = "it came on " + m.topic
	}
	c.report("TRN-1", "sends it on the topic", problem)
	return id, true
}

// messageID: the program knows an event by its id, when it is asked for one,
// told of one, and told of one it has.
func (c *checker) messageID(ctx context.Context, known string) {
	const answers = "hands an event over when asked for its id (IWANT)"
	before := c.b.count(known)
	problem := ""
	if err := c.b.request(known); err != nil {
		problem = err.Error()
	} else if !c.b.await(ctx, c.limits.relay, func() bool { return c.b.count(known) > before }) {
		problem = "no answer"
	}
	c.report("TRN-3", answers, problem)

	// The other way round, from b to a.
	const asks = "asks for an event it is told of by its id (IHAVE), and relays it"
	id, event := c.verdict(c.b)
	c.b.offer(id, event)
	problem = ""
	if err := c.b.announce(id, known); err != nil {
		problem = err.Error()
	} else if !c.a.await(ctx, c.limits.relay, func() bool { return c.a.count(id) > 0 }) {
		problem = "it did not ask"
		if c.b.wasAsked(id) {
			problem = "it asked, but the event did not arrive on the other side"
		}
	}
	if c.report("TRN-3", asks, problem) {
		problem = ""
		if c.b.wasAsked(known) {
			problem = "it asked for it again"
		}
		c.report("TRN-3", "does not ask for an event it has", problem)
	}
}

func (c *checker) withdrawal(ctx context.Context, revokes string) {
	id, event := revocation(c.a.key, revokes)
	problem := ""
	if err := c.a.publish(event); err != nil {
		problem = err.Error()
	} else if !c.b.await(ctx, c.limits.relay, func() bool { return c.b.count(id) > 0 }) {
		problem = "it did not arrive on the other side"
	} else if m, _ := c.b.received(id); m.data != event {
		problem = "it arrived as " + m.data
	}
	c.report("RCV-1", "relays a withdrawal", problem)
}

// drops: what must not be forwarded is not, and not announced either. All of
// it goes out in one RPC with a good verdict at the end: when that arrives,
// the program has read the rest, and it cannot have shut the probe out before.
func (c *checker) drops(ctx context.Context, known string) {
	type bad struct{ rule, what, id, event string }
	now := time.Now()
	var all []bad
	add := func(rule, what string, issued time.Time, change func(map[string]any)) {
		id, event := verdict(c.a.key, issued, change)
		all = append(all, bad{rule, what, id, event})
	}
	add("SIG-3", "a verdict changed after it was signed", now, nil)
	all[0].event = strings.Replace(all[0].event, `"events":1`, `"events":2`, 1)
	id, event := verdict(c.b.key, now, func(doc map[string]any) { doc["publisher"].(map[string]any)["peer_id"] = peerIDOf(c.a.key) })
	all = append(all, bad{"ID-2", "a verdict signed by another key than it names", id, event})
	add("RCV-2", "a verdict that has expired", now.Add(-time.Hour), nil)
	add("ENV-4", "a verdict dated ten minutes ahead", now.Add(10*time.Minute), nil)
	add("VER-1", "an event of another protocol version", now, func(doc map[string]any) { doc["spec"] = "obie/0.0" })
	add("ENC-2", "an event with an unknown member", now, func(doc map[string]any) { doc["interop"] = "x" })
	add("IND-5", "a verdict on a private address", now, func(doc map[string]any) {
		doc["indicator"] = map[string]any{"kind": "ipv4", "value": "10.0.0.1", "scope": "/32"}
	})

	rpc := []string{}
	for _, b := range all {
		rpc = append(rpc, b.event)
	}
	before := c.b.count(known)
	first, _ := c.b.received(known)
	control, good := c.verdict(c.a)
	const what = "still relays a good verdict sent after bad ones"
	if err := c.a.publish(append(rpc, first.data, good)...); err != nil {
		c.report("RCV-1", what, err.Error())
		return
	}
	if !c.b.await(ctx, c.limits.relay, func() bool { return c.b.count(control) > 0 }) {
		c.report("RCV-1", what, "it did not arrive, so the checks of what must not be relayed say nothing")
		return
	}
	c.report("RCV-1", what, "")
	c.b.await(ctx, c.limits.quiet, func() bool { return false })
	for _, b := range all {
		problem := ""
		if c.b.learned(b.id) {
			problem = "it was sent or announced"
		}
		c.report(b.rule, "does not relay "+b.what, problem)
	}
	problem := ""
	if c.b.count(known) > before {
		problem = "it was sent again"
	}
	c.report("section 10", "does not relay an event twice", problem)
}

// withdraw takes back every test verdict that is still in effect, so that a
// check against a running node leaves nothing behind. The verdicts of a went
// through b's side and the other way round, so each probe withdraws its own
// at both.
func (c *checker) withdraw(ctx context.Context) {
	for p, ids := range c.issued {
		for _, id := range ids {
			_, event := revocation(p.key, id)
			for _, by := range []*probe{c.a, c.b} {
				_ = by.publish(event)
			}
		}
	}
	c.b.await(ctx, 500*time.Millisecond, func() bool { return false })
}

func failed(results []result) bool {
	return slices.ContainsFunc(results, func(r result) bool { return r.problem != "" })
}
