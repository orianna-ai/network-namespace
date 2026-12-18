# network-namespace

Give commands a private network with its own `localhost`, without root. Commands in different
namespaces can listen on the same port, and routes decide what reaches them and what they reach;
with no routes, nothing gets in or out. It's built for running several dev servers, test suites and
Docker Compose projects side by side on one machine.

## Install

Download a release for `amd64` or `arm64`:

```sh
curl -fsSL https://github.com/orianna-ai/network-namespace/releases/latest/download/network-namespace-linux-amd64.tar.gz \
  | sudo tar -xz -C /usr/local/bin network-namespace
```

Or build it with Go:

```sh
go install github.com/orianna-ai/network-namespace@latest
```

In a dev container, use the feature `ghcr.io/orianna-ai/devcontainer-features/network-namespace:1`,
which also gives the container what namespaces need.

It needs Linux with unprivileged user namespaces (on Ubuntu,
`kernel.apparmor_restrict_unprivileged_userns=0`) and read-write access to `/dev/net/tun`.

## Example

Two dev servers on port 3000 at once, reached from the host on 32001 and 32002:

```sh
network-namespace create a
network-namespace route a from-host --internal-port 3000 --external-port 32001
network-namespace route a to-internet
network-namespace exec a -- npm run dev &

network-namespace create b
network-namespace route b from-host --internal-port 3000 --external-port 32002
network-namespace route b to-internet
network-namespace exec b -- npm run dev &

network-namespace wait a --listening-tcp-port 3000
network-namespace wait b --listening-tcp-port 3000

network-namespace delete a b
```

## Commands

| Command | Does |
|---|---|
| `create NAME [--replace]` | Starts a namespace in the background; `--replace` starts it afresh |
| `route NAME KIND [--name ROUTE] [flags]` | Adds a route, or replaces the route of that name |
| `route NAME --remove ROUTE...` | Removes routes by name |
| `exec NAME -- COMMAND...` | Runs a command inside |
| `wait NAME CONDITION... [--timeout DURATION]` | Waits until every condition holds, such as `--listening-tcp-port 3000`; exits 1 on timeout |
| `port NAME [KIND PORT] [--timeout DURATION] [--json]` | Prints the address that reaches a port through a route, as `docker port` does |
| `get NAME`, `list` | Print namespaces as JSON |
| `delete NAME... [--ignore-not-found]` | Ends a namespace and everything running in it |

`get` and `list` print JSON on stdout. `create`, `route`, `wait` and `delete` print nothing on
success: `port` prints the host ports a route picked. Errors go to stderr, and every command but
`exec` exits 125 on one; `wait` and `port --timeout` exit 1 when their timeout passes, so a script
can tell "not ready in time" from "something's wrong". `network-namespace COMMAND --help` covers
each command in full.

`wait` takes one or more condition flags and waits until all of them hold; more kinds of condition
may come later. `--listening-tcp-port PORT` holds once `PORT` shows in `get`'s
`status.listening_ports`, the TCP ports listening inside. It lists TCP ports only: a server
listening on UDP alone never shows there.

`exec` runs its command in a process group of its own and passes signals on to the whole group,
as a terminal does. If `exec` ends first, even killed with `SIGKILL`, the group is killed too.

## Routes

| Kind | Lets |
|---|---|
| `from-host` | the host reach a port inside |
| `to-internet` | commands inside reach the internet |
| `to-host` | commands inside reach the host's `localhost`, but never ports other namespaces forward with `from-host` |
| `to-docker` | commands inside use a Docker daemon |

Every route has a name. Without `--name`, it's named after its kind and port, such as
`from-host-3000`, or `from-host` and `to-internet` for every port. Adding a route with a name
that's taken replaces that route.

```sh
network-namespace route web to-host --internal-port 5432              # the host's Postgres
network-namespace route web to-internet --blocked-domain example.com  # all but example.com
network-namespace route web --remove to-host-5432
```

A `from-host` route without `--internal-port` forwards every TCP port listening inside, each from
a free host port, as Docker's `-P` does. It's for ports nobody knows in advance, such as Chromium's
`--remote-debugging-port=0`.

```sh
network-namespace route web from-host        # named from-host
network-namespace exec web -- chromium --headless --remote-debugging-port=0 &
network-namespace port web from-host "$PORT" --timeout 60s   # 127.0.0.1:41733
```

`$PORT` is the port inside, however you learn it; `port` waits until it listens, then prints the
host address that reaches it. `port web to-host 5432` prints the address commands inside dial to
reach the host's port 5432, and `port web` lists every mapping. A host port opens when a port
starts listening inside and closes when it stops; a port that listens again may get another host
port. A `from-host` route for a port comes before the route for every port.

`get` shows two sets of routes. `routes` are exactly what was asked for. `status.routes` lists,
under each route's name, what it runs, with everything the namespace picked filled in: host
ports, addresses, and every range a `to-internet` route blocks. A `from-host` route for every
port lists one route for each port it forwards. `port` reads its addresses from there.

A few things worth knowing:

- `to-internet` blocks private, link-local and other non-public ranges by default, such as a
  cloud's metadata server. `--blocked-cidr` blocks more, and `--allowed-cidr` reaches a range
  anyway, such as `--allowed-cidr 10.0.0.0/8` for a cluster's services. Namespaces reach the
  internet over IPv4.
- With `to-docker`, containers' published ports appear on `localhost` inside, so two namespaces can
  each run Postgres on 5432. Container, network and volume names are the namespace's own, so both
  can run a container called `db`, and each lists and removes only its own. Docker stores them as
  `db.NAMESPACE`. `delete` removes the containers, volumes and networks the namespace created.

## How it works

`create` starts a daemon that runs a helper inside new user and network namespaces. The daemon
runs gVisor's userspace TCP/IP stack on the namespace's TAP device and checks each connection out
against the routes. It proxies host ports in, and serves a Docker API proxy for `to-docker`. The
CLI talks to the daemon over a Unix socket in `~/.network-namespace`.

## Limits

- Only the network is private: commands inside see the host's files and processes, so a namespace
  isn't a security boundary.
- `to-docker` gives commands full control of the host's Docker daemon, which amounts to root.
- Containers' own outbound traffic leaves through Docker's networks on the host, so `to-internet`'s
  rules don't apply to it.
- BuildKit builds aren't checked, so `docker build --network host` runs on the host's network. Set
  `"builder": {"entitlements": {"network-host": false}}` in Docker's `daemon.json` to refuse it.
- A network the host made, such as Compose's `external: true`, is shared: containers from two
  namespaces on it both answer to their service names there, as two Compose projects would.
- `--blocked-domain` works in DNS only. A command that uses an IP address or its own resolver gets
  past it.

## Benchmarks

`go test -run '^$' -bench . ./...` measures the routes' throughput and connection time, and the
proxies on their own. To check a change, run them before and after with `-count 10` and compare
the two with [`benchstat`](https://pkg.go.dev/golang.org/x/perf/cmd/benchstat). CI runs each
benchmark once, to check it still works, without timing it.
