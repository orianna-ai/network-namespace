# network-namespace

Give commands a private `localhost`, without root. Commands in different namespaces can listen on
the same port, and routes decide what reaches them and what they reach. With no routes, nothing gets
in or out.

## Getting started

```sh
go install github.com/orianna-ai/network-namespace@latest
```

```sh
network-namespace configure web --inbound 32001:3000 --outbound internet
network-namespace exec web -- npm run dev &
network-namespace exec web -- npm test                      # exits with the command's status
network-namespace configure web --outbound host:15432:5432  # adds a route
network-namespace get web                                   # the namespace as JSON
network-namespace list
network-namespace delete web                                # ends everything in it
```

Two dev servers on port 3000 at once:

```sh
network-namespace configure a --inbound 32001:3000 --outbound internet
network-namespace configure b --inbound 32002:3000 --outbound internet
network-namespace exec a -- npm run dev &
network-namespace exec b -- npm run dev &
```

`network-namespace <command> --help` describes each command in full.

## Commands

| Command | Does |
|---|---|
| `configure NAME [flags]` | Creates the namespace, or adds routes to it if it's running, and prints it as JSON |
| `exec NAME [--] COMMAND...` | Runs a command in it, on exec's stdio, directory and environment |
| `get NAME` | Prints it as JSON |
| `list` | Lists the running namespaces |
| `delete NAME...` | Ends every command in each namespace, and the namespace |

A `NAME` can be any string that isn't empty and has no control characters, such as `my app` or
`pr:123`. Put `--` before one that starts with `-`, as in `network-namespace get -- -x`.

A namespace runs in the background until it's deleted, and doesn't survive a reboot. `exec` exits
with its command's status, or 128+N if signal N ended it, and passes SIGINT, SIGTERM, SIGHUP and
SIGQUIT on to it. If the command doesn't start, `exec` says why and exits 127 if it wasn't found
and 126 if it couldn't be run. If `exec` itself fails, as when the namespace isn't running, it exits
125. The other commands exit 0, or 125 on an error.

## Routes

| Route | Flag | Lets |
|---|---|---|
| `from_host` | `--inbound [[EXTERNAL_IP:]EXTERNAL_PORT:]INTERNAL_PORT` | connections to `EXTERNAL_PORT` on the host reach `INTERNAL_PORT` inside |
| `to_internet` | `--outbound internet[:EXTERNAL_PORT]` | commands inside reach public addresses, and the host's DNS resolvers |
| `to_host` | `--outbound host[:[EXTERNAL_PORT:]INTERNAL_PORT]` | commands inside reach the host's `localhost` |
| `to_docker` | `--outbound docker:EXTERNAL_IP` | commands inside use the host's Docker daemon |

`INTERNAL_PORT` is a port inside the namespace. `EXTERNAL_PORT` and `EXTERNAL_IP` are on the host.

- **`from_host`** listens on every address unless `EXTERNAL_IP` names one, so the network can reach
  it unless `EXTERNAL_IP` is `127.0.0.1`. An IPv6 `EXTERNAL_IP` goes in brackets, as
  `[::1]:8080:3000`. A lone port is the same port on both sides. `EXTERNAL_PORT` 0 takes a free
  port, which `status.routes` shows.
- **`to_internet`** allows every port, or only `EXTERNAL_PORT`. Names resolve either way, also when
  the host's resolver is on a loopback address, as systemd-resolved's is. The host's own addresses
  aren't on the internet: only `to_host` reaches the host.
- **`to_host`** allows every port, or only `INTERNAL_PORT`, which reaches the host's
  `EXTERNAL_PORT` (the same port by default). Inside, TCP to `127.0.0.1:PORT` reaches the host
  unless a command inside listens on `PORT`, and TCP and UDP to the gateway address always do. That
  includes other namespaces' `from_host` ports and ports Docker publishes on the host's localhost.
- **`to_docker`** serves the Docker API inside, at `DOCKER_HOST`. See [Docker](#docker).

Private, link-local and other special-purpose addresses, such as the cloud's metadata server, are
never reachable. Refused connections fail at once, and are logged to the
namespace's `log` (see [How it works](#how-it-works)), once a minute for each destination.

### Changing routes

`configure` on a running namespace adds the routes given, and commands in it keep running.

- A route it already has stays as it is, so configuring it twice the same way changes nothing.
- An inbound route on a host port it already listens on replaces that route, and a route to Docker
  replaces the one it has. Other routes are added.
- `--overwrite` replaces all its routes with the ones given. This is how routes are removed.
- The subnet and MTU can't change: delete the namespace first.
- Configures of one name at once are safe: one creates the namespace, and the others add their
  routes to it.

A route given twice counts once. Routes given that listen on the same host port, or two routes to
Docker, are an error.

Inbound routes that stay keep their host ports and their connections. Outbound changes apply to new
connections: open ones keep working after their route is removed, UDP flows for up to 10 minutes.

```sh
network-namespace configure web --overwrite --inbound 32001:3000  # only this route
network-namespace get web | jq 'del(.spec.routes[] | select(.to_internet))' |
  network-namespace configure web --overwrite -f -
```

## The namespace as JSON

`get` and `configure` print a namespace, and `configure -f` takes the same JSON, ignoring `status`:

```json
{
  "name": "web",
  "spec": {
    "routes": [
      {"from_host": {"external_port": 32001, "internal_port": 3000}},
      {"to_internet": {}},
      {"to_host": {"internal_port": 5432, "external_port": 15432}},
      {"to_docker": {"external_ip": "127.0.0.2"}}
    ],
    "subnet": "192.168.127.0/24",
    "mtu": 65520
  },
  "status": {
    "pid": 4123,
    "address": "192.168.127.2",
    "gateway": "192.168.127.1",
    "routes": [
      {"from_host": {"external_ip": "0.0.0.0", "external_port": 32001, "internal_port": 3000}},
      …
    ],
    "listening_ports": [3000]
  }
}
```

Each route sets exactly one kind. `status.routes` are the routes as they run, with the host ports
inbound routes listen on, and `status.listening_ports` the ports commands inside listen on.

`subnet` is a private IPv4 subnet, from /8 to /29, inside `10.0.0.0/8`, `172.16.0.0/12`,
`192.168.0.0/16` or `100.64.0.0/10`. `mtu` is from 68 to 65520.

## Docker

```json
{"to_docker": {"internal_port": 2375, "external_address": "127.0.0.1:2375", "external_ip": "127.0.0.2"}}
```

`to_docker` serves the Docker API on `localhost:INTERNAL_PORT` inside (2375 by default) and sets
`DOCKER_HOST` to it for commands `exec` starts. Requests pass through to the host's daemon at
`external_address`, except that:

- Containers created inside are labelled `network-namespace.name=NAME`.
- TCP ports they publish on a wildcard or loopback address, or with `-P`, are published on
  `external_ip` instead, and reach `localhost` inside. So two namespaces with different
  `external_ip`s can each run a container on port 5432. UDP ports are published on `external_ip`
  but don't reach `localhost` inside.
- Publishing on any other address, `--network host`, the network of a container created elsewhere,
  and swarm services are refused.

`external_ip` is a loopback address other than `127.0.0.1`, such as `127.0.0.2`, and each namespace
needs its own: a namespace locks it while it uses it, with a file in `~/.network-namespace`. The
ports of the namespace's running containers stay forwarded however the containers start, across
changes to the route to Docker, and across restarts of the daemon. A port that can't be forwarded,
because something inside already listens on it, is logged as a warning to the namespace's `log`
(see [How it works](#how-it-works)).

A namespace has at most one route to Docker. The containers run in the host's daemon, so the
namespace's routes don't limit them.

**`to_docker` gives commands inside full control of the host's Docker daemon, which is equivalent
to root on the host.** A container can mount the host's files or run privileged. The namespace keeps
containers' ports apart, but it isn't a security boundary between namespaces with routes to Docker.

## How it works

`configure` starts a daemon in the background, which runs until `delete`. The daemon starts a helper
as pid 1 of new user, network, pid, IPC and UTS namespaces. The user namespace maps only the
caller's uid, so this needs no privileges, setuid helpers or subordinate ids. The helper brings up
loopback and a TAP device, and starts commands without any capabilities. When the daemon ends, the
helper and every process in the namespace end with it.

- **Outbound.** gVisor's TCP/IP stack serves the TAP device in the daemon. It terminates each TCP
  connection and UDP flow a command opens, checks it against the routes, and carries it on over an
  ordinary socket.
- **Localhost.** With `to_host`, an nftables rule inside sends connections to `127.0.0.1` out
  through the TAP device when nothing inside listens on their port.
- **DNS.** When the host's resolver is on a loopback address, which inside is the namespace's own,
  an nftables rule inside sends DNS queries to it out through the TAP device, and the daemon carries
  them on to the host's resolver.
- **Inbound.** `from_host` routes listen on host ports and carry each connection to
  `localhost:INTERNAL_PORT` inside.
- **Exec** passes the caller's stdin, stdout and stderr to the helper, which starts the command on
  them and passes back its exit status.

Only the network is private. Commands inside see the host's filesystem as the same user, so Unix
sockets and other filesystem IPC aren't isolated. They reach the host's Docker socket if the user is
in the docker group, the systemd user bus, ssh-agent, and this tool's own API sockets, so they can
run `network-namespace` too.

A multithreaded Go process can't enter a user namespace, so the helper opens sockets inside on the
daemon's behalf and passes them back over a Unix socket.

Each namespace has a directory in `~/.network-namespace`, named for the first 32 hex digits of the
SHA-256 of its name, so any name fits and its sockets' paths depend only on `$HOME`. It holds the
name in `name`, serves the API on `api.sock` and exec on `exec.sock`, and logs to `log`, which each
start of the namespace appends to. `configure` locks `lock` while it checks whether the namespace
runs and starts it, so concurrent configures start it once. Sockets left behind by a namespace that
stopped are removed the next time `list` finds them. The API times out after 30 seconds, and
`list` shows a namespace that doesn't answer as `?`.

## Requirements

Linux, with unprivileged user namespaces allowed (on Ubuntu,
`kernel.apparmor_restrict_unprivileged_userns=0`), and `/dev/net/tun` readable and writable by the
caller.
