# network-namespace

Create network namespaces without root, run commands in them, and control what reaches them and
what they reach.

Each namespace has a private `localhost`, so several commands can listen on the same port side by
side. Routes decide what gets in and out: an inbound route carries a host port to a port inside,
and an outbound route lets commands inside reach the internet, the host or Docker. Without a route,
nothing does.

## Getting started

```sh
go install github.com/orianna-ai/network-namespace@latest
```

Create a namespace, run commands in it, change it, and delete it:

```sh
network-namespace configure web --inbound 32001:3000 --outbound internet
network-namespace exec web -- npm run dev &
network-namespace exec web -- npm test                  # exits with the command's status
network-namespace configure web --outbound host:15432:5432  # adds a route
network-namespace get web                               # the namespace as JSON
network-namespace list
network-namespace delete web                            # ends everything in it
```

Two dev servers on port 3000 at once, each in a namespace of its own:

```sh
network-namespace configure a --inbound 32001:3000 --outbound internet
network-namespace configure b --inbound 32002:3000 --outbound internet
network-namespace exec a -- npm run dev &
network-namespace exec b -- npm run dev &
```

## The namespace

`get` prints a namespace, and `configure -f` takes the same JSON, ignoring `status`:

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

`configure` creates a namespace, or adds routes to one that's running, while commands keep running.
A route the namespace already has is left as it is, so running it again changes nothing, and a route
replaces the one it would clash with: an inbound route on the same host port, or the route to
Docker. So `configure web --inbound 32001:4000` points host port 32001 at port 4000 inside, without
dropping its connections. With `--overwrite`, the routes given replace all of the namespace's routes
instead, which is how routes are removed. `subnet` and `mtu` are fixed when the namespace is
created.

```sh
network-namespace configure web --overwrite --inbound 32001:3000  # only this route
network-namespace get web | jq 'del(.spec.routes[] | select(.to_internet))' |
  network-namespace configure web --overwrite -f -
```

### Routes

Each route is one kind, with only the options that mean something for it: `internal_port` is a
port inside the namespace, and `external_port` and `external_ip` are outside it, on the host.
Routes only allow: a
connection goes through when any route matches it, and nothing does without one.

| Route | Flag | Lets |
|---|---|---|
| `from_host` | `--inbound [[external_ip:]external_port:]internal_port` | connections to `external_port` on the host reach `internal_port` inside |
| `to_internet` | `--outbound internet[:external_port]` | commands inside reach public addresses, and the host's DNS resolvers |
| `to_host` | `--outbound host[:[external_port:]internal_port]` | commands inside reach the host's `localhost` |
| `to_docker` | `--outbound docker:EXTERNAL_IP` | commands inside use the host's Docker daemon: see [Docker](#docker) |

Kinds such as domains or address ranges can come later, each as its own type.

### From the host

`from_host` listens on `external_port`, on every address unless `external_ip` names one, and carries
each connection to `internal_port` inside. An `external_port` of 0 takes a free one, which
`status.routes` shows and configuring it again keeps; a lone port on the command line listens on the
same port on the host. A route that stays when the namespace is configured again keeps listening,
with its connections.

### Out of the namespace

`to_internet` allows every port, or only `external_port`, and `to_host` every port, or only
`internal_port`. `to_host` reaches the host's `localhost` at the gateway address, and at
`127.0.0.1` on any port nothing inside listens on: a port a command inside listens on stays its
own, and any other reaches the host's. With `external_port` it maps a port to another one:
`{"internal_port": 5432, "external_port": 15432}`, or `host:15432:5432`, takes `localhost:5432`
inside to the host's `15432`. A route to the internet with a port still lets names
resolve.

Private and link-local addresses, such as the pod network and the cloud's metadata server, are never
reachable. A refused connection fails at once and is logged, once a minute for each destination, to
the namespace's log. Changes apply to new connections.

### Docker

`to_docker` serves the Docker API inside, on `localhost:2375` unless it names another
`internal_port`, and sets `DOCKER_HOST` to it for commands `exec` starts:

```json
{"to_docker": {"internal_port": 2375, "external_address": "127.0.0.1:2375", "external_ip": "127.0.0.2"}}
```

The API passes through to `external_address`, the host's Docker daemon, except that ports a
container publishes on the host's wildcard or loopback addresses are published on `external_ip`,
the namespace's own address on the host, instead, and reach `localhost` inside. Two namespaces with
their own addresses can both run a container on port 5432.

A namespace has at most one route to Docker. Configuring it starts, moves or stops the API. The
containers run in the host's Docker daemon, so routes don't limit them.

## How it works

`configure` starts a daemon in the background, which runs until `delete`.

The daemon starts a helper as pid 1 of new user, network, pid, IPC and UTS namespaces. The user
namespace maps only the caller's own uid, so it needs no privileges, setuid helpers or subordinate
ids. The helper keeps `CAP_NET_ADMIN` inside to bring up loopback and a TAP device routed through a
gateway, and starts commands without it. When the daemon ends, so does the helper, and every
process in the namespace with it.

The daemon stays in the caller's namespaces and serves the namespace:

- **Routes out.** gVisor's TCP/IP stack serves the TAP device. It terminates each TCP connection and UDP
  flow a command opens, checks it against the routes, and carries it on over an ordinary socket.
- **Localhost.** With `to_host`, an nftables rule inside sends TCP connections to `127.0.0.1`
  on ports nothing inside listens on out through the TAP device. The helper keeps the set of ports
  listening inside, and the daemon checks again as each connection arrives, so a port a command has
  just started listening on still reaches it.
- **`from_host` routes** listen on host ports and carry each connection to `localhost:<port>` inside.
- **Exec** passes the caller's stdin, stdout and stderr to the helper, which starts the command on
  them, and passes back its exit status.

A multithreaded Go process can't enter a user namespace, so the helper opens sockets inside the
namespace on the daemon's behalf and passes them back over a Unix socket.

Each namespace serves its API on `~/.network-namespace/<name>.sock`, with `<name>.exec.sock` for
exec and `<name>.log` for what a created namespace logs. A socket left behind by a namespace that
stopped, for example across a restart, is removed the next time it's found.

## Requirements

Linux, with unprivileged user namespaces allowed (on Ubuntu,
`kernel.apparmor_restrict_unprivileged_userns=0`) and `/dev/net/tun` readable and writable by the
caller.
