# Network check of an obie/0.1 program

`test/interop` checks from outside whether a program speaks
[obie/0.1](../../documentation/spec/obie-0.1.md) on the network. It connects two
probes to the program, sends events to one and looks at what the other gets.
The probes write and read the messages of GossipSub themselves and share no
code with OBIE's own mesh.

It checks that the program

- connects over TCP with Noise and yamux, and subscribes to `obie/0.1/verdicts`;
- relays a verdict and a withdrawal byte by byte, without author, sequence
  number or signature on the message;
- knows an event by its `id`: it hands it over when asked (`IWANT`), asks for
  one it is told of (`IHAVE`), and does not ask for one it has;
- does not send or announce events that are changed, signed by another key,
  expired, dated ahead, of another version, with unknown members or on private
  addresses, nor an event twice.

Which verdicts count, and until when, is what the
[test cases](../../documentation/spec/test-cases/README.md) are for.

## Check OBIE

```sh
make interop-check
```

builds `obied` and checks it, in about ten seconds. It needs only Go.

## Check another program

Give the command that starts it:

```sh
make interop-check TARGET='/path/to/start-other.sh'
```

This checks OBIE, then the other program, then both in a row: probe, OBIE,
the other program, probe. The command is run with `sh -c` and finds in its
environment:

| Variable | Meaning |
|----------|---------|
| `INTEROP_DIR` | An empty directory for its files, deleted at the end |
| `INTEROP_LISTEN` | The address to listen on, such as `/ip4/127.0.0.1/tcp/41234` |
| `INTEROP_DIAL` | The addresses to connect to, separated by blanks, each with its peer ID: `/ip4/.../tcp/.../p2p/12D3KooW...` |
| `INTEROP_PUBLISHERS` | The peer IDs that sign the test events, separated by blanks. A program that takes events of listed publishers only has to list them. No trust is needed |

It stays in the foreground and ends on `SIGTERM`. [`obied.sh`](obied.sh) is an
example. If the program cannot admit a peer it does not know, let it dial: all
it needs is in `INTEROP_DIAL`.

Or give the address of a node that runs already:

```sh
go run ./test/interop -node /ip4/192.0.2.10/tcp/4001/p2p/12D3KooW...
```

A [closed mesh](../../documentation/operations/federation.md#run-a-closed-mesh)
has to list the probes. Keep their keys in a file, so that they stay the same:

```sh
go run ./test/interop -keys probes.keys -show-peer-ids
go run ./test/interop -keys probes.keys -node /ip4/192.0.2.10/tcp/4001/p2p/12D3KooW...
```

A node passes the test events on to its peers. They ask for `watch` with a
confidence of 0.01, name an address that belongs to nobody (`2000:b1e::1`) and
are withdrawn at the end. Still, use a node for tests, not one others rely on.

## Result

Each line names the rule of the specification. The exit status is 0 if all
passed, 1 if one failed, and 2 if the arguments are wrong. A program that ends
early is reported with the last lines it printed.

[Before a release](../../CONTRIBUTING.md#releasing), `make interop-release` runs
the same with a named version of another implementation, and fails without one.
