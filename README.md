# network-namespace

Give commands a private network with its own `localhost`, without root. Commands in different
namespaces can listen on the same port, and routes decide what reaches them and what they reach.
With no routes, nothing gets in or out. It's built for running several dev servers, test suites
and Docker Compose projects side by side on one machine.

## Requirements

Linux, with unprivileged user namespaces allowed (on Ubuntu,
`kernel.apparmor_restrict_unprivileged_userns=0`), and `/dev/net/tun` readable and writable by the
caller. macOS works too, as an experiment with real limits: see [macOS](#macos-experimental).

## Install

```sh
go install github.com/orianna-ai/network-namespace@latest
```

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

network-namespace get a        # the namespace as JSON
network-namespace delete a b   # ends everything in them
```

## Commands

| Command | Does |
|---|---|
| `create NAME [-f FILE]` | Starts the namespace, unless it's running, and prints it as JSON |
| `route NAME KIND [--FIELD VALUE]... [--remove]` | Adds a route, or removes routes |
| `route NAME -f FILE` | Adds a file's routes |
| `replace NAME -f FILE` | Makes the namespace what a file says, creating it if it isn't running |
| `exec NAME [--] COMMAND...` | Runs a command inside, on exec's stdio, directory and environment |
| `get NAME` | Prints the namespace as JSON |
| `list` | Prints the running namespaces as a JSON array |
| `delete NAME...` | Ends every command in each namespace, and the namespace |

A namespace runs in the background until it's deleted. `network-namespace COMMAND --help`
describes each command in full, including the JSON, the exit codes and the files it keeps in
`~/.network-namespace`.

## Routes

| Kind | Lets |
|---|---|
| `from-host --internal-port PORT [--external-port PORT]` | the host reach a port inside, on its `127.0.0.1` |
| `to-internet [--external-port PORT] [--blocked-cidr CIDR]... [--blocked-domain NAME]...` | commands inside reach public addresses, and DNS |
| `to-host [--internal-port PORT [--external-port PORT]]` | commands inside reach the host's `localhost` |
| `to-docker [--docker-host DOCKER_HOST] [--external-ip IP] [--internal-port PORT]` | commands inside use a Docker daemon |

Internal ports are inside the namespace, external ports on the host. A new `to-internet` route
blocks the ranges that aren't on the internet: private (RFC 1918), link-local, such as the
cloud's metadata server, and the other special-purpose ranges, which `get` lists in its
`blocked_cidrs`. `--blocked-cidr` blocks more, such as a GKE cluster's service range, where the
Kubernetes API answers, and `--remove` unblocks one. In a file, `blocked_cidrs` is the whole
list: `[]` blocks none. Blocks apply to commands `exec` runs; Docker
containers' traffic doesn't pass through the namespace.

Namespaces reach the internet over IPv4 only. IPv6 loopback (`::1`) works inside.

```sh
network-namespace route web to-internet --blocked-cidr 34.118.224.0/20           # add a block
network-namespace route web to-internet --blocked-cidr 34.118.224.0/20 --remove  # remove it
network-namespace route web to-internet --blocked-cidr 10.0.0.0/8 --remove       # reach 10.x
network-namespace route web to-internet --blocked-domain example.com             # NXDOMAIN
```

`--blocked-domain` blocks a name and every name under it, in DNS only: a command that uses an IP,
its own resolver, or DNS over TCP or HTTPS gets past it, so pair it with `--blocked-cidr`.

`route` changes a running namespace's routes without stopping the commands in it. Adding a route
the namespace has updates its settings, as `route --help` describes.

With `to-docker`, `DOCKER_HOST` inside reaches a proxy of a Docker daemon: `--docker-host`, written
as `DOCKER_HOST` is, by default the `DOCKER_HOST` of whoever runs `route`, or
`unix:///var/run/docker.sock`. Ports containers publish land on a loopback address of the
namespace's own, `--external-ip` or a free one it picks, and reach `localhost` inside, so two
namespaces can each run a container on port 5432. `exec` sets `COMPOSE_PROJECT_NAME` to the
namespace's name, lower-cased with dots as dashes, unless it's set, so two namespaces running Compose in same-named directories, or
with the same `name:`, get containers of their own. `delete` removes the containers, volumes and
networks the namespace created, as does removing its `to-docker` route or moving it to another
`--docker-host`.

## How it works

The CLI (`cmd`) asks `client` to talk to a namespace's daemon over a Unix socket. `create` starts
that daemon in the background; it serves an HTTP API (`server`) and starts a helper inside new
user, network, IPC and UTS namespaces, which brings up loopback and a TAP device and runs
commands. A userspace TCP/IP stack in the daemon (`netstack`) serves the TAP device: `firewall`
decides where each connection a command opens may go, and the daemon carries it out over an
ordinary socket. `tcpproxy` carries host ports in to ports inside, and `dockerproxy` serves the
Docker API inside for `to-docker`.

| Package | Does |
|---|---|
| `api` | The namespace and its routes as JSON, and their validation |
| `client` | Starts a namespace's daemon, and calls its API |
| `daemon` | Runs one namespace: its helper, network stack, routes and proxies |
| `server` | Serves the daemon's HTTP API and exec socket |
| `netns` | Starts the helper inside the namespaces, and asks it for sockets and commands |
| `netstack` | gVisor's TCP/IP stack on the TAP device, for connections out |
| `firewall` | Where a connection out may go, by the routes |
| `dnsfilter` | Answers DNS queries for blocked names with NXDOMAIN |
| `tcpproxy` | Host ports to ports inside, and ports inside to containers on the host |
| `dockerproxy` | The Docker API proxy: labels, publish addresses and port forwards |
| `paths` | Where each namespace keeps its sockets, lock and log |
| `seqpacket`, `unixsocket` | JSON messages with file descriptors, and Unix sockets with long paths |
| `sockdiag` | The sockets listening inside, from the kernel's socket diagnostics |

## Limits

- Only the network is private. Commands inside see the host's files and processes as the same
  user, and can reach this tool's own sockets, so a namespace isn't a security boundary.
- `to-docker` gives commands inside full control of the host's Docker daemon, which is equivalent
  to root on the host.
- Container names that `docker compose -p`, `container_name:` or `docker run --name` give are the
  daemon's, shared by every namespace: a name one namespace uses fails in another.
- BuildKit builds (`docker build` with buildx) pass through the proxy unchecked, so
  `docker build --network host` runs on the host's network. To refuse it, set
  `"builder": {"entitlements": {"network-host": false}}` in the daemon's `daemon.json`.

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
  Docker Desktop answers at `unix:///var/run/docker.sock` when its default socket is allowed;
  otherwise give `--docker-host unix://$HOME/.docker/run/docker.sock`.
