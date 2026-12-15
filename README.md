# network-namespace

Run a command in a network namespace of its own, without root, and control its ingress and egress.

The command and everything it starts get a private `localhost`, so several commands can listen on
the same port side by side. Ingress rules carry host ports in to the command. Egress decides what the
command reaches: the internet, the host, or nothing.

## Getting started

```sh
go install github.com/orianna-ai/network-namespace@latest
```

Run two dev servers on port 3000 at once, reached from different host ports, with internet access:

```sh
network-namespace run --name a --ingress 32001:3000 --egress internet -- npm run dev &
network-namespace run --name b --ingress 32002:3000 --egress internet -- npm run dev &
```

Manage a running namespace's ingress:

```sh
network-namespace ingress add --name a 0:8081    # carry a free host port to 8081, and print it
network-namespace ingress list --name a
network-namespace ingress remove --name a 32001
network-namespace status --name a                # process, egress, ingress and listening ports
```

## Ingress

`--ingress [[host_address:]host_port:]port` listens on a host port, on every address unless one is
given, and carries each connection to `localhost:<port>` inside. A host port of 0 picks a free one,
and a lone port is carried from the same host port. Nothing else reaches the command.

## Egress

Egress is nothing unless `--egress` allows it:

| `--egress` | The command reaches |
|---|---|
| `internet` | public addresses, and the host's DNS resolvers |
| `host` | the host's `localhost`: at the gateway address (`192.168.127.1` by default), and at `127.0.0.1` on any port nothing inside listens on |

Private and link-local addresses, such as the pod network and the cloud's metadata server, are never
reachable. A refused connection fails at once, and `run` logs it once a minute for each destination.

With `--egress host`, `localhost:<port>` inside tries the namespace first and then the host: a port
the command listens on stays its own, and any other reaches the host's.

## How it works

`run` starts a helper in new user, network, pid, IPC and UTS namespaces. The user namespace maps
only the caller's own uid, so it needs no privileges, setuid helpers or subordinate ids. The helper
keeps `CAP_NET_ADMIN` inside its namespaces to bring up loopback and a TAP device routed through a
gateway, and starts the command without it. When the command exits, the helper exits with its code,
and every process left in the namespace ends with it.

`run` itself stays in the caller's namespaces and serves the namespace:

- **Egress.** gVisor's TCP/IP stack serves the TAP device. It terminates each TCP connection and UDP
  flow the command opens, checks it against `--egress`, and carries it on over an ordinary socket.
- **Localhost.** With `--egress host`, an nftables rule inside sends TCP connections to `127.0.0.1`
  on ports nothing inside listens on out through the TAP device. The helper keeps the set of ports
  listening inside, and `run` checks again as each connection arrives, so a port the command has
  just started listening on still reaches the command.
- **Ingress** listens on a host port and carries each connection to `localhost:<port>` inside.
- **Docker** (`--docker`) serves `DOCKER_HOST` inside. Ports the command's containers publish on
  the host's wildcard or loopback addresses are published on `--docker-address`, the namespace's
  own address on the host, instead, and carried in to the same ports on `localhost` inside. Two
  namespaces can both run a container on port 5432. The containers themselves run in the host's
  Docker daemon, so `--egress` doesn't limit them.

A multithreaded Go process can't enter a user namespace, so the helper opens sockets inside the
namespace on `run`'s behalf and passes them back over a Unix socket.

While it runs, a namespace serves its API on `$XDG_RUNTIME_DIR/network-namespace/<name>.sock`,
which the `ingress` and `status` commands call.

## Requirements

Linux, with unprivileged user namespaces allowed (on Ubuntu,
`kernel.apparmor_restrict_unprivileged_userns=0`) and `/dev/net/tun` readable and writable by the
caller.
