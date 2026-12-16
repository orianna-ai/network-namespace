# network-namespace

Give commands a private network with its own `localhost`, without root. Commands in different
namespaces can listen on the same port, and routes decide what reaches them and what they reach.
With no routes, nothing gets in or out. It's built for running several dev servers, test suites
and Docker Compose projects side by side on one machine.

## Requirements

Linux, with unprivileged user namespaces allowed (on Ubuntu,
`kernel.apparmor_restrict_unprivileged_userns=0`), and `/dev/net/tun` readable and writable by the
caller. macOS, as a prototype: see [macOS](#macos).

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
| `route NAME -f FILE [--overwrite]` | Adds a file's routes, or replaces the routes with them |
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
| `to-internet [--external-port PORT]` | commands inside reach public addresses, and DNS |
| `to-host [--internal-port PORT [--external-port PORT]]` | commands inside reach the host's `localhost` |
| `to-docker [--docker-host DOCKER_HOST] [--external-ip IP]` | commands inside use a Docker daemon |

Internal ports are inside the namespace, external ports on the host. Private and link-local
addresses, such as the cloud's metadata server, are never reachable. `route` changes a running
namespace's routes without stopping the commands in it.

With `to-docker`, `DOCKER_HOST` inside reaches a proxy of a Docker daemon: `--docker-host`, written
as `DOCKER_HOST` is, by default the `DOCKER_HOST` of whoever runs `route`, or
`unix:///var/run/docker.sock`. Ports containers publish land on a loopback address of the
namespace's own, `--external-ip` or a free one it picks, and reach `localhost` inside, so two
namespaces can each run a container on port 5432. `exec` sets `COMPOSE_PROJECT_NAME` to the
namespace's name unless it's set, so two namespaces running Compose in same-named directories, or
with the same `name:`, get containers of their own. `delete` removes the containers, volumes and
networks the namespace created.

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

## macOS

A prototype. macOS has no network namespaces, so a namespace there is a loopback address of its
own, 127.0.0.N, and a library that `exec` loads into each command with `DYLD_INSERT_LIBRARIES`. It
needs one lo0 alias for each namespace that runs at once, which takes root once per boot, and a C
compiler (the Xcode Command Line Tools):

```sh
for i in 2 3 4 5; do sudo ifconfig lo0 alias 127.0.0.$i up; done
```

- A bind to `127.0.0.1`, `0.0.0.0`, `::1` or `::` binds 127.0.0.N, so two namespaces each listen
  on port 3000, and commands see the address they asked for. `localhost` reaches the namespace's
  own listener, or, with `to-host`, the host's.
- Routes keep ports apart, but don't limit what commands reach: the library checks connections,
  and nothing below it does. `to-internet` can't stop names resolving, and anything on the host
  reaches a namespace's ports at 127.0.0.N.
- The library keeps itself in children, through `sh -c`, shell scripts and `#!/usr/bin/env`
  scripts. Other programs System Integrity Protection covers, such as `/usr/bin/curl` and
  `/usr/bin/python3`, and hardened-runtime programs that refuse `DYLD_` variables, run without it,
  with the host's `localhost`.
- `exec` becomes its command, so a command a signal ends is reported as signalled, not as 128+N.
- `to-docker` isn't supported yet.
