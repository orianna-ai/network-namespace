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
network-namespace create web --inbound 32001:3000 --outbound internet
network-namespace exec web -- npm run dev &
network-namespace exec web -- npm test                  # exits with the command's status
network-namespace update web --add-inbound 0:9229 --add-outbound host:15432:5432
network-namespace get web                               # the namespace as JSON
network-namespace list
network-namespace delete web                            # ends everything in it
```

Or do it all for one command, as two dev servers on port 3000 at once:

```sh
network-namespace run --inbound 32001:3000 --outbound internet -- npm run dev &
network-namespace run --inbound 32002:3000 --outbound internet -- npm run dev &
```

## The namespace

`get` prints a namespace, and `create -f` and `update -f` take the same JSON, ignoring `status`:

```json
{
  "name": "web",
  "spec": {
    "routes": [
      {"from": {"host": {"port": 32001}}, "to": {"namespace": {"port": 3000}}},
      {"from": {"namespace": {}}, "to": {"internet": {}}},
      {"from": {"namespace": {"port": 5432}}, "to": {"host": {"port": 15432}}},
      {"from": {"namespace": {}}, "to": {"docker": {"address": "127.0.0.2"}}}
    ],
    "subnet": "192.168.127.0/24",
    "mtu": 65520
  },
  "status": {
    "pid": 4123,
    "address": "192.168.127.2",
    "gateway": "192.168.127.1",
    "routes": [
      {"from": {"host": {"port": 32001, "ip": "0.0.0.0"}}, "to": {"namespace": {"port": 3000}}},
      …
    ],
    "listening_ports": [3000]
  }
}
```

`update` changes routes while commands run; `subnet` and `mtu` are fixed when the namespace is
created. To script a change, edit the JSON and update from it, or use `update`'s flags:

```sh
network-namespace get web | jq '.spec.routes += [{"from": {"namespace": {}}, "to": {"host": {}}}]' | network-namespace update web -f -
network-namespace update web --remove-inbound 32001 --remove-outbound internet
```

### Routes

A route goes `from` one endpoint `to` another, and the namespace is at exactly one end. An endpoint
is one of:

| Endpoint | Is |
|---|---|
| `{"namespace": {"port": …}}` | the namespace itself |
| `{"host": {"port": …, "ip": …}}` | the host the namespace runs on |
| `{"internet": {"port": …}}` | public addresses, and the host's DNS resolvers |
| `{"docker": {"address": …, "upstream": …}}` | the host's Docker daemon: see [Docker](#docker) |

Each kind has its own type, with options of its own, so kinds such as domains or address ranges can
come later. Routes only allow: a connection goes through when any route matches it.

### Inbound

A route from `host` to `namespace` listens on the host port, on every address unless `ip` names
one, and carries each connection to that port inside. Host port 0 takes a free one, which
`status.routes` shows and later updates keep. On the command line, `--inbound
[[ip:]host_port:]port`; a lone port listens on the same port on the host. A route that stays across
an update keeps listening, with its connections.

### Outbound

A route from `namespace` lets commands inside reach its `to`, on every port unless it names one:

| Flag | Commands inside reach |
|---|---|
| `--outbound internet[:port]` | public addresses, and the host's DNS resolvers |
| `--outbound host[:[host_port:]port]` | the host's `localhost`: at the gateway address, and at `127.0.0.1` on any port nothing inside listens on |
| `--outbound docker:ADDRESS` | the host's Docker daemon, at `DOCKER_HOST` inside |

A route to the host can map a port to another one: `host:15432:5432`, or `{"from": {"namespace":
{"port": 5432}}, "to": {"host": {"port": 15432}}}`, takes `localhost:5432` inside to the host's
`15432`. A route to the internet with a port still lets names resolve.

Private and link-local addresses, such as the pod network and the cloud's metadata server, are never
reachable. A refused connection fails at once and is logged, once a minute for each destination, to
the namespace's log. Outbound changes apply to new connections.

With a route to `host`, `localhost:<port>` inside tries the namespace first and then the host: a
port a command inside listens on stays its own, and any other reaches the host's, if a route allows
it.

### Docker

A route to `docker` serves the Docker API inside, on `localhost:2375` unless the route's `from`
names another port, and sets `DOCKER_HOST` to it for commands `exec` starts:

```json
{"from": {"namespace": {}}, "to": {"docker": {"address": "127.0.0.2", "upstream": "127.0.0.1:2375"}}}
```

The API passes through to `upstream`, the host's Docker daemon, except that ports a container
publishes on the host's wildcard or loopback addresses are published on `address`, the namespace's
own address on the host, instead, and reach `localhost` inside. Two namespaces with their own
addresses can both run a container on port 5432.

A namespace has at most one route to Docker. Updating it starts, moves or stops the API. The
containers run in the host's Docker daemon, so routes don't limit them.

## How it works

`create` starts a daemon in the background, which runs until `delete`. `run` runs the daemon
itself, for as long as its command runs.

The daemon starts a helper as pid 1 of new user, network, pid, IPC and UTS namespaces. The user
namespace maps only the caller's own uid, so it needs no privileges, setuid helpers or subordinate
ids. The helper keeps `CAP_NET_ADMIN` inside to bring up loopback and a TAP device routed through a
gateway, and starts commands without it. When the daemon ends, so does the helper, and every
process in the namespace with it.

The daemon stays in the caller's namespaces and serves the namespace:

- **Outbound routes.** gVisor's TCP/IP stack serves the TAP device. It terminates each TCP connection and UDP
  flow a command opens, checks it against the routes out, and carries it on over an ordinary socket.
- **Localhost.** With a route to `host`, an nftables rule inside sends TCP connections to `127.0.0.1`
  on ports nothing inside listens on out through the TAP device. The helper keeps the set of ports
  listening inside, and the daemon checks again as each connection arrives, so a port a command has
  just started listening on still reaches it.
- **Inbound routes** listen on host ports and carry each connection to `localhost:<port>` inside.
- **Exec** passes the caller's stdin, stdout and stderr to the helper, which starts the command on
  them, and passes back its exit status.

A multithreaded Go process can't enter a user namespace, so the helper opens sockets inside the
namespace on the daemon's behalf and passes them back over a Unix socket.

Each namespace serves its API on `$XDG_RUNTIME_DIR/network-namespace/<name>.sock`, with
`<name>.exec.sock` for exec and `<name>.log` for what a created namespace logs.

## Requirements

Linux, with unprivileged user namespaces allowed (on Ubuntu,
`kernel.apparmor_restrict_unprivileged_userns=0`) and `/dev/net/tun` readable and writable by the
caller.
