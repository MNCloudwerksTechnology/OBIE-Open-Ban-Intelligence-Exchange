# obie/0.1 test cases

Each `*.json` file is a sequence of messages and says what a receiver does
with them: which it accepts, and which verdicts are in effect after each. They
need no Go, no network and no code of OBIE. The rules are those of
[obie-0.1.md](../obie-0.1.md); for signing alone, see the
[test vectors](../test-vectors/README.md).

| Cases | What they cover |
|-------|-----------------|
| `01` to `05` | Replacement: later verdicts, arrival out of order, the same second, a shorter successor, independent verdicts |
| `06` to `09` | Withdrawal: the usual one, that of a replaced verdict, one that arrives first, one by somebody else |
| `10`, `12` | Expiry: the last second, and events that have expired on arrival |
| `11` | Clocks that differ by up to 300 seconds, and by more |
| `13`, `14` | Dropping: 24 events that break one rule each, and duplicates |
| `15` | Names of services and reasons that the receiver does not know |

## File format

| Field | Meaning |
|-------|---------|
| `name`, `description` | File name without `.json`; what the case shows. |
| `level` | `must`, or `should` if the case tests a recommendation. |
| `requirements` | The tags or sections of [obie-0.1.md](../obie-0.1.md) it tests. |
| `steps` | What happens, in this order. |
| `steps[].note` | What the step is about. |
| `steps[].at` | The receiver's clock. |
| `steps[].message` | The data of one GossipSub message, as text. Take it byte by byte: do not parse and write it again. Without it, the step only asks what is in effect. |
| `steps[].accept` | `true`: the receiver takes the event and forwards it. `false`: it drops it. |
| `steps[].gossipsub` | For a dropped message, the validation results that the specification allows or recommends: `ignore`, `reject` or either. |
| `steps[].in_effect` | The `id` of every verdict in effect after the step, of all publishers and indicators. |

## How to run them

Start each case with an empty store, a receiver that takes part in no mesh,
and a clock you can set. Admit both publishers. For each step set the clock to
`at`, hand over `message` as if a peer had forwarded it, and compare.

- "In effect" is what the protocol says about a verdict. What you do with it,
  your trust in its publisher and your allow-list play no part.
- The dates lie in the year 2126, so that a store that also drops old
  entries by the computer's clock keeps them.
- Rate limits (section 11) are a matter of each receiver. The cases stay below
  50 events, and no case tests a limit.
- The keys are the RFC 8032 test keys 1 and 2. They are public: never trust
  them on a real node.

`go generate ./pkg/obieproto` writes the files, and `TestPublishedCases` in
`internal/gossip` runs them against the node. Whether two programs also agree
on the network is what the [network check](../../../test/interop/README.md)
tests.
