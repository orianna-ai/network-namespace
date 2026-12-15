# network-namespace

Run a command in a network namespace of its own, without root, and route ports in and out of it.

The command and everything it starts get a private `localhost`, so several commands can listen on
the same port side by side. They reach the internet through a user-space TCP/IP stack, and the
host reaches their ports, and they reach the host's, only where you ask.

## Getting started

```sh
go install github.com/orianna-ai/network-namespace@latest
```

Run two dev servers on port 3000 at once, published on different host ports:

```sh
network-namespace run --name a --publish 32001:3000 -- npm run dev &
network-namespace run --name b --publish 32002:3000 -- npm run dev &
```

Inspect and change a running namespace:

```sh
network-namespace ports --name a          # ports the command listens on inside
network-namespace publish --name a 0:8081 # publish another port on a free host port, and print it
network-namespace unpublish --name a 32001
network-namespace status --name a
```

## How it works

`run` starts a helper in new user, network, pid, IPC and UTS namespaces. The user namespace maps
only the caller's own uid, so it needs no privileges, setuid helpers or subordinate ids. The helper
gets `CAP_NET_ADMIN` inside its namespaces for long enough to bring up loopback and a TAP device
routed through a gateway, then starts the command without it. When the command exits, the helper
exits with its code, and every process left in the namespace ends with it.

`run` itself stays in the caller's namespaces and serves the namespace:

- **Outbound.** gVisor's TCP/IP stack serves the TAP device. It terminates each TCP connection and
  UDP flow the command opens and carries it on over an ordinary socket, so the command reaches
  whatever the caller can. The gateway's own address (`192.168.127.1` by default) reaches the
  caller's loopback.
- **Publications** (`--publish`, `publish`) listen on a host port and carry each connection to
  `localhost:<port>` inside.
- **Mirrors** (`--mirror`, `--mirror-all`) make the caller's listening ports reachable at the same
  ports on `localhost` inside.
- **Docker** (`--docker`) serves `DOCKER_HOST` inside. Ports the command's containers publish on
  the host's wildcard or loopback addresses are published on `--docker-address`, the namespace's
  own address on the host, instead, and forwarded to the same ports on `localhost` inside. Two
  namespaces can both run a container on port 5432.

A multithreaded Go process can't enter a user namespace, so the helper opens sockets inside the
namespace on `run`'s behalf and passes them back over a Unix socket.

While it runs, a namespace serves its API on `$XDG_RUNTIME_DIR/network-namespace/<name>.sock`,
which the `ports`, `publish`, `unpublish` and `status` commands call.

## Requirements

Linux, with unprivileged user namespaces allowed (on Ubuntu,
`kernel.apparmor_restrict_unprivileged_userns=0`) and `/dev/net/tun` readable and writable by the
caller.
