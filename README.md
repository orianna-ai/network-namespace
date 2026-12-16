# network-namespace

Give commands a private network with its own `localhost`, without root. Commands in different
namespaces can listen on the same port, and routes decide what reaches them and what they reach;
with no routes, nothing gets in or out. It's built for running several dev servers, test suites and
Docker Compose projects side by side on one machine.

## Install

```sh
go install github.com/orianna-ai/network-namespace@latest
```

It needs Linux with unprivileged user namespaces (on Ubuntu,
`kernel.apparmor_restrict_unprivileged_userns=0`) and read-write access to `/dev/net/tun`.
macOS works too, as an experiment with real limits: see [macOS](#macos-experimental).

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

network-namespace delete a b
```

## Commands

| Command | Does |
|---|---|
| `create NAME` | Starts a namespace in the background |
| `route NAME KIND [--name ROUTE] [flags]` | Adds a route, or replaces the route of that name |
| `route NAME --remove ROUTE...` | Removes routes by name |
| `exec NAME -- COMMAND...` | Runs a command inside |
| `get NAME`, `list` | Print namespaces as JSON |
| `delete NAME...` | Ends a namespace and everything running in it |

`network-namespace COMMAND --help` covers each command in full.

## Routes

| Kind | Lets |
|---|---|
| `from-host` | the host reach a port inside |
| `to-internet` | commands inside reach the internet |
| `to-host` | commands inside reach the host's `localhost` |
| `to-docker` | commands inside use a Docker daemon |

Every route has a name. Without `--name`, it's named after its kind and port, such as
`from-host-3000` or `to-internet`. Adding a route with a name that's taken replaces that route.

```sh
network-namespace route web to-host --internal-port 5432              # the host's Postgres
network-namespace route web to-internet --blocked-domain example.com  # all but example.com
network-namespace route web --remove to-host-5432
```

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

## macOS (experimental)

macOS has no network namespaces. There, a namespace is a loopback address of its own, 127.0.0.N,
and `exec` loads a library into each command with `DYLD_INSERT_LIBRARIES` that moves its sockets:
a bind to `127.0.0.1`, `0.0.0.0`, `::1` or `::` binds 127.0.0.N, so two namespaces can each listen
on port 3000, and `localhost` reaches the namespace's own listener, or the host's with `to-host`.
Commands see the addresses they asked for.

It needs, once:

- The Xcode Command Line Tools (`xcode-select --install`), as the library is built on first use.
- A loopback alias for each namespace that runs at once, which takes root, and again after each
  restart unless `--install` adds them at boot:

  ```sh
  sudo scripts/macos-loopback-aliases.sh --install
  ```

Its limits:

- **Nothing below the library enforces routes.** A program that doesn't load it isn't held to
  them, and anything on the host can reach a namespace's ports at 127.0.0.N. Routes keep
  namespaces' ports apart; they don't contain what runs inside.
- **`to-internet` isn't enforced**, for the same reason, though the library refuses what its
  `blocked_cidrs` block. `blocked_domains` isn't supported, and a route with it is refused: names
  resolve through macOS's own resolver, not the namespace.
- **System Integrity Protection strips `DYLD_` variables** from programs under `/bin` and
  `/usr/bin`. The library puts itself back into shells' children (`sh -c`, so npm scripts) and
  `#!/usr/bin/env` scripts, but other programs there, such as `/usr/bin/curl` and
  `/usr/bin/python3`, and programs signed to refuse `DYLD_` variables, run without it, so their
  `localhost` is the host's. CI's Macs run with System Integrity Protection off, so its behavior
  with it on is unverified: `scripts/macos-check.sh` checks it on your own Mac, and its first
  lines say how.
- `exec` becomes its command, so a command a signal ends is reported as signalled, not as an
  exit of 128+N.
- `to-docker` serves the Docker API on the namespace's own address, and containers publish their
  ports there, so `localhost` inside reaches them. `--external-ip` can only be that address.
  Containers, volumes and networks get the namespace's own names, as on Linux.
  Docker Desktop answers at `unix:///var/run/docker.sock` when its default socket is allowed;
  otherwise give `--docker-host unix://$HOME/.docker/run/docker.sock`.
