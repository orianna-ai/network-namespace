# network-namespace

Give commands a private `localhost`, without root. Commands in different namespaces can listen on
the same port, and routes decide what reaches them and what they reach. With no routes, nothing gets
in or out.

## Getting started

```sh
go install github.com/orianna-ai/network-namespace@latest
```

```sh
network-namespace create web
network-namespace route web from-host --internal-port 3000 --external-port 32001
network-namespace route web to-internet
network-namespace exec web -- npm run dev &
network-namespace exec web -- npm test   # exits with the command's status
network-namespace route web to-host --internal-port 5432 --external-port 15432
network-namespace route web to-internet --remove
network-namespace get web                # the namespace as JSON
network-namespace list                   # the namespaces running, as JSON
network-namespace delete web             # ends everything in it
```

Two dev servers on port 3000 at once:

```sh
network-namespace create a
network-namespace route a from-host --internal-port 3000 --external-port 32001
network-namespace create b
network-namespace route b from-host --internal-port 3000 --external-port 32002
network-namespace exec a -- npm run dev &
network-namespace exec b -- npm run dev &
```

`network-namespace <command> --help` describes each command in full.

## Commands

| Command | Does |
|---|---|
| `create NAME [-f FILE] [--subnet SUBNET] [--mtu MTU]` | Creates the namespace, unless it's running, and prints it as JSON |
| `route NAME KIND [--FIELD VALUE]... [--remove]` | Adds a route to it, or removes routes, and prints it as JSON |
| `route NAME -f FILE [--overwrite]` | Adds a file's routes to it, or replaces its routes with them |
| `exec NAME [--] COMMAND...` | Runs a command in it, on exec's stdio, directory and environment |
| `get NAME` | Prints it as JSON |
| `list` | Prints the running namespaces as a JSON array of what `get` prints |
| `delete NAME...` | Ends every command in each namespace, and the namespace |

A `NAME` is up to 63 letters, digits, `.`, `_` and `-`, starting with a letter or digit, such as
`web` or `pr-123`.

A namespace runs in the background until it's deleted, and doesn't survive a reboot. `exec` exits
with its command's status, or 128+N if signal N ended it, and passes SIGINT, SIGTERM, SIGHUP,
SIGQUIT and SIGCONT on to it, so `timeout` ends a stopped command. If the command doesn't start,
`exec` says why and exits 127 if it wasn't found and 126 if it couldn't be run. If `exec` itself
fails, as when the namespace isn't running, it exits 125. The other commands exit 0, or 125 on an
error.

## Routes

`route` takes a route's kind, then its fields as flags. Each kind and flag is the JSON's name, with
`-` for `_`:

| Kind | Fields | Lets |
|---|---|---|
| `from-host` | `--internal-port` `[--external-port]` `[--external-ip]` | connections to `--external-port` on the host reach `--internal-port` inside |
| `to-internet` | `[--external-port]` | commands inside reach public addresses, and the host's DNS resolvers |
| `to-host` | `[--internal-port [--external-port]]` | commands inside reach the host's `localhost` |
| `to-docker` | `--external-ip` `[--external-address]` `[--internal-port]` | commands inside use the host's Docker daemon |

Internal ports are inside the namespace. External ports and addresses are on the host.

- **`from-host`** listens on `127.0.0.1` unless `--external-ip` names another address, so only
  the host and other namespaces reach it. `--external-ip 0.0.0.0` listens on every address, which
  the network can reach. Without `--external-port`, it takes a free port, which `status.routes`
  shows.
- **`to-internet`** allows every port, or only `--external-port`. Names resolve either way, also
  when the host's resolver is on a loopback address, as systemd-resolved's is. The host's own
  addresses aren't on the internet: only `to-host` reaches the host.
- **`to-host`** allows every port, or only `--internal-port`, which reaches the host's
  `--external-port` (the same port by default). Inside, TCP to `127.0.0.1:PORT` reaches the host
  unless a command inside listens on `PORT`, and TCP and UDP to the gateway address always do. That
  includes other namespaces' `from_host` ports and ports Docker publishes on the host's localhost.
- **`to-docker`** serves the Docker API inside, at `DOCKER_HOST`. See [Docker](#docker).

Private, link-local and other special-purpose addresses, such as the cloud's metadata server, are
never reachable. Refused connections fail at once, and are logged to the
namespace's `log` (see [How it works](#how-it-works)), once a minute for each destination.

Routes keep honest commands from reaching what they shouldn't by mistake. They aren't a boundary
against hostile code inside, which can reach this tool's API sockets and change its own routes.

### Changing routes

`route` changes a running namespace's routes, and commands in it keep running. It doesn't create
the namespace: `create` does.

- Adding a route the namespace has changes nothing.
- A `from-host` route on a host port the namespace already listens on replaces that route, and a
  `to-docker` route replaces the one it has. Other routes are added.
- `--remove` removes the routes of the kind that have every field given: with no fields, every
  route of the kind. A `from-host` route whose host port was picked matches that port too. It's an
  error if no route matches.
- Port flags take 1 to 65535: leave one out for any port, or a free one.
- The subnet and MTU can't change: delete the namespace first.
- Creates and routes of one name at once are safe: one create creates the namespace, and the
  routes are all added to it.

Inbound routes that stay keep their host ports and their connections, and removed ones close
theirs. Outbound changes apply to new connections: open ones keep working after their route is
removed, UDP flows for up to 10 minutes.

To set every route at once, give `route -f` the namespace as JSON. It adds those routes, and with
`--overwrite` it replaces all of the namespace's routes with them:

```sh
network-namespace get web | jq 'del(.routes[] | select(.to_internet))' |
  network-namespace route web -f - --overwrite
```

## The namespace as JSON

`get`, `create` and `route` print a namespace, and `create -f` and `route -f` take the same JSON,
ignoring `status`. Names are case-sensitive, and an unknown or repeated name is an error:

```json
{
  "name": "web",
  "routes": [
    {
      "from_host": {
        "external_port": 32001,
        "internal_port": 3000
      }
    },
    {
      "to_internet": {}
    },
    {
      "to_host": {
        "internal_port": 5432,
        "external_port": 15432
      }
    },
    {
      "to_docker": {
        "external_ip": "127.0.0.2"
      }
    }
  ],
  "subnet": "192.168.127.0/24",
  "mtu": 65520,
  "status": {
    "pid": 4123,
    "address": "192.168.127.2",
    "gateway": "192.168.127.1",
    "routes": [
      {
        "from_host": {
          "external_ip": "127.0.0.1",
          "external_port": 32001,
          "internal_port": 3000
        }
      },
      …
    ],
    "dir": "/home/me/.network-namespace/namespace/web",
    "listening_ports": [
      3000
    ]
  }
}
```

Each route sets exactly one kind. `status.routes` are the routes as they run, with the host ports
inbound routes listen on, `status.dir` the namespace's folder, which holds its log, and
`status.listening_ports` the ports listening on localhost inside: those commands inside listen on,
and those the namespace's containers publish.

`subnet` is a private IPv4 subnet, from /8 to /29, inside `10.0.0.0/8`, `172.16.0.0/12`,
`192.168.0.0/16` or `100.64.0.0/10`, with no host bits set, as `10.8.0.0/24`. `mtu` is from 68
to 65520.

## Docker

```json
{
  "to_docker": {
    "internal_port": 2375,
    "external_address": "127.0.0.1:2375",
    "external_ip": "127.0.0.2"
  }
}
```

`to_docker` serves the Docker API on `localhost:internal_port` inside (2375 by default) and sets
`DOCKER_HOST` to it for commands `exec` starts. Requests pass through to the host's daemon at
`external_address`, except that:

- Containers, volumes and networks created inside are labelled `network-namespace.name=NAME`.
  `delete` removes them, as `docker compose down --volumes` would, the containers' anonymous
  volumes too.
- TCP ports they publish on a wildcard or loopback address, or with `-P`, are published on
  `external_ip` instead, and reach `localhost` inside. So two namespaces with different
  `external_ip`s can each run a container on port 5432. UDP ports are published on `external_ip`
  but don't reach `localhost` inside.
- Publishing on any other address, `--network host`, the network of a container created elsewhere,
  and swarm services are refused, for containers and for builds through `POST /build`.
- BuildKit's `/grpc` and `/session` pass through unchecked. `docker build` uses them when buildx
  is installed, so `docker build --network host`, and `RUN --network=host` with
  `--allow network.host`, run build steps on the host's network. To refuse both, set
  `"builder": {"entitlements": {"network-host": false}}` in the daemon's `daemon.json`.

`external_ip` is a loopback address other than `127.0.0.1`, such as `127.0.0.2`, and each namespace
needs its own: a namespace locks it while it uses it, with `~/.network-namespace/ip/IP/lock`. The
ports of the namespace's running containers stay forwarded however the containers start, across
changes to the route to Docker, and across restarts of the daemon. A port that can't be forwarded,
because something inside already listens on it, is logged as a warning to the namespace's `log`
(see [How it works](#how-it-works)).

A namespace has at most one route to Docker. The containers run in the host's daemon, so the
namespace's routes don't limit them.

**`to_docker` gives commands inside full control of the host's Docker daemon, which is equivalent
to root on the host.** A container can mount the host's files or run privileged. The namespace keeps
containers' ports apart, but it isn't a security boundary between namespaces with routes to Docker.
With `to_host` as well, a command can reach the host's Docker daemon directly, if it listens on the
host's `localhost`, and bypass the proxy's rules.

## How it works

`create` starts a daemon in the background, which runs until `delete`. The daemon starts a helper
in new user, network, IPC and UTS namespaces. The user namespace maps only the caller's uid, so this
needs no privileges, setuid helpers or subordinate ids. The helper brings up loopback and a TAP
device, and starts commands without any capabilities. It's their subreaper, so every process started
inside stays its descendant, also one that daemonizes or starts a session of its own. When the
daemon ends, or is killed, the helper kills each of them, and exits. Only a SIGKILL of the helper
itself can leave them running.

Commands share the host's pids, so `$$`, `/proc`, `ps`, `pkill` and `lsof` work inside as they do
outside. A pid namespace would need a `/proc` of its own, which hosts that cover part of theirs,
as Kubernetes pods do, don't let an unprivileged namespace mount.

- **Outbound.** gVisor's TCP/IP stack serves the TAP device in the daemon. It terminates each TCP
  connection and UDP flow a command opens, checks it against the routes, and carries it on over an
  ordinary socket.
- **Localhost.** With `to_host`, an nftables rule inside sends connections to `127.0.0.1` out
  through the TAP device when nothing inside listens on their port.
- **DNS.** When the host's resolver is on a loopback address, which inside is the namespace's own,
  an nftables rule inside sends DNS queries to it out through the TAP device, and the daemon carries
  them on to the host's resolver.
- **Inbound.** `from_host` routes listen on host ports and carry each connection to
  `localhost:internal_port` inside.
- **Exec** passes the caller's stdin, stdout and stderr to the helper, which starts the command on
  them and passes back its exit status.

Only the network is private. Commands inside see the host's filesystem and processes, as the same
user, so Unix sockets and other filesystem IPC aren't isolated. They reach the host's
Docker socket if the user is in the docker group, the systemd user bus, ssh-agent, and this tool's
own API sockets, so they can run `network-namespace` too, and create namespaces of their own. They
can also signal the user's other processes.

A multithreaded Go process can't enter a user namespace, so the helper opens sockets inside on the
daemon's behalf and passes them back over a Unix socket.

Each namespace has a directory, `~/.network-namespace/namespace/NAME`, which `status.dir` shows.
It serves the API on `api.sock` and exec on `exec.sock`, and logs to `log`, which each start of
the namespace appends to. Sockets are bound and dialled through `/proc/self/fd`, so a long `$HOME`
doesn't hit Linux's 107-byte limit on socket paths. `create` locks `lock` while it checks whether
the namespace runs and starts it, so concurrent creates start it once. Sockets left behind by a
namespace that stopped are removed the next time `list` finds them. The API times out after 30
seconds, and `list` shows a namespace that doesn't answer with an `error`.

## Requirements

Linux, with unprivileged user namespaces allowed (on Ubuntu,
`kernel.apparmor_restrict_unprivileged_userns=0`), and `/dev/net/tun` readable and writable by the
caller.

macOS (a prototype), with a loopback alias for each namespace that runs at once, which needs root
once per boot, and a C compiler (the Xcode Command Line Tools):

```sh
for i in 2 3 4 5; do sudo ifconfig lo0 alias 127.0.0.$i up; done
```

## macOS

macOS has no network namespaces. A namespace there is a loopback address of its own, 127.0.0.N,
and a library, the shim, that `exec` loads into each command through `DYLD_INSERT_LIBRARIES`:

- **Ports.** A bind to `127.0.0.1`, `0.0.0.0`, `::1` or `::` binds 127.0.0.N, so two namespaces
  each listen on port 3000. Commands see the address they asked for.
- **Localhost.** A connection to localhost reaches the namespace's own listener, or, with
  `to-host`, the host's.
- **Children.** The shim keeps itself in the commands' children. Programs that System Integrity
  Protection covers, those under `/bin` and `/usr/bin`, drop it, so it has shells there load it
  again for `sh -c` and their scripts, and runs `#!/usr/bin/env` scripts' interpreters itself.
  Other programs there, such as `/usr/bin/curl` and `/usr/bin/python3`, and programs signed with
  the hardened runtime that don't allow `DYLD_` variables, run without it: their localhost is the
  host's.
- **Routes.** The shim checks connections against the routes, but nothing below it does: routes
  keep the namespaces' ports apart, and aren't a limit on what commands reach. `to-internet`
  can't stop names resolving, nor a program without the shim reaching anything. Anything on the
  host can reach a namespace's ports at 127.0.0.N.
- **Processes.** `delete` kills the processes the shim registered. `exec` becomes its command,
  so a command a signal ends is reported as such, not as 128+N.
- **Docker.** `to-docker` isn't supported yet.
