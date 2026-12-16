# network-namespace

Give commands a private network with its own `localhost`, without root. Commands in different
namespaces can listen on the same port, and routes decide what reaches them and what they reach.
With no routes, nothing gets in or out. It's built for running several dev servers, test suites
and Docker Compose projects side by side on one machine.

## Requirements

Linux, with unprivileged user namespaces allowed (on Ubuntu,
`kernel.apparmor_restrict_unprivileged_userns=0`), and `/dev/net/tun` readable and writable by the
caller.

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
| `route NAME KIND [--name ROUTE] [--FIELD VALUE]...` | Adds a route, or replaces the route of its name |
| `route NAME --remove ROUTE...` | Removes routes by name |
| `route NAME -f FILE` | Adds a file's routes, each in place of the route of its name |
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

Each route has a name, unique in its namespace. `--name` gives it one; without it, a route is
named after its kind and the port it's for: `from-host-3000` and `to-host-5432` for the port
inside, `to-internet-443` for the port outside, and `to-internet`, `to-host` and `to-docker` for a
route without one. Adding a route of a name the namespace has replaces that route whole, adding
one on a host port a route of another name listens on is an error that names that route, and
`--remove ROUTE` removes one. In JSON, `routes` is an object of routes by name:

```json
{
  "routes": {
    "app": {"from_host": {"external_port": 8080, "internal_port": 3000}},
    "to-internet": {"to_internet": {}}
  }
}
```

Internal ports are inside the namespace, external ports on the host. A new `to-internet` route
blocks the ranges that aren't on the internet: private (RFC 1918), link-local, such as the
cloud's metadata server, and the other special-purpose ranges, which `get` lists in its
`blocked_cidrs`. `--blocked-cidr` blocks more, such as a GKE cluster's service range, where the
Kubernetes API answers. In a file, `blocked_cidrs` is the whole list: `[]` blocks none, and a list
without a default range reaches it. Blocks apply to commands `exec` runs; Docker containers'
traffic doesn't pass through the namespace.

Namespaces reach the internet over IPv4 only. IPv6 loopback (`::1`) works inside.

```sh
network-namespace route web to-internet --blocked-cidr 34.118.224.0/20   # the defaults and one more
network-namespace route web to-internet --blocked-domain example.com     # NXDOMAIN
network-namespace route web to-internet --external-port 443              # to-internet-443
network-namespace route web --remove to-internet-443                     # remove it
network-namespace get web | jq '.routes["to-internet"].to_internet.blocked_cidrs -= ["10.0.0.0/8"]' |
  network-namespace route web -f -                                       # reach 10.x
```

`--blocked-domain` blocks a name and every name under it, in DNS only: a command that uses an IP,
its own resolver, or DNS over TCP or HTTPS gets past it, so pair it with `--blocked-cidr`.

`route` changes a running namespace's routes without stopping the commands in it, as
`route --help` describes.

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
