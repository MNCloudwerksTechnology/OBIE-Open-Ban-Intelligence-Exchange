// Package capacity measures how many servers a hub carries (ADR 0055): two
// real obied processes as hubs, each in a network namespace of its own, and
// up to thousands of clients, each a real libp2p host with the mesh and the
// gossip of obied and an IP address of its own. It counts which verdict and
// revocation reached which client, and what the hubs needed for it, in
// steady operation and while a hub is lost and comes back. Its test carries
// the build tag capacity, so `make test` never runs it; `make capacity`
// does, and the results are recorded in
// documentation/operations/performance.md.
package capacity
