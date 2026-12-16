/*
 * The shim gives the commands of a namespace on macOS a localhost of their own. dyld loads it into
 * every process exec starts, through DYLD_INSERT_LIBRARIES, and it interposes the socket calls:
 *
 * - bind moves 127.0.0.1, 0.0.0.0, ::1 and :: to the namespace's loopback address, 127.0.0.N, so
 *   two namespaces can each listen on the same port.
 * - connect, sendto and sendmsg send localhost to the namespace's own listener if it has one, and
 *   else to the host's, if a route to the host allows it. Other destinations go as the routes say.
 * - getsockname, getpeername, accept, recvfrom and recvmsg report localhost, not 127.0.0.N.
 *
 * It also interposes execve and posix_spawn, to keep itself in every command's children: it puts
 * its variables back in their environment, and since macOS strips DYLD_ variables from programs
 * that System Integrity Protection covers, it has shells under /bin export it again, and runs the
 * interpreter of an "#!/usr/bin/env NAME" script itself.
 *
 * The daemon writes the routes to NETWORK_NAMESPACE_DIR/shim_routes.txt, a line for each:
 *
 *   host INTERNAL EXTERNAL     to-host: INTERNAL on localhost reaches the host's EXTERNAL (0 0: all)
 *   internet PORT              to-internet: addresses off the host on PORT (0: every port)
 *   blocked CIDR               a range the to-internet line before it doesn't reach
 *
 * DNS, on port 53, goes to any address with any route to the internet, as the resolvers are often
 * in a blocked range.
 */

#include <arpa/inet.h>
#include <crt_externs.h>
#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <netinet/in.h>
#include <pthread.h>
#include <spawn.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <sys/sysctl.h>
#include <unistd.h>

#define INTERPOSE(replacement, original)                                              \
    __attribute__((used)) static const struct {                                     \
        const void *replacement;                                                    \
        const void *original;                                                       \
    } interpose_##replacement __attribute__((section("__DATA,__interpose"))) = {   \
        (const void *)(unsigned long)&replacement, (const void *)(unsigned long)&original}

#define MAX_FDS 65536
#define MAX_ROUTES 256
#define MAX_BLOCKED 4096
#define DNS_PORT 53
#define MAX_ALLOCATIONS 256

enum kind { LOCAL, LOOPBACK, ELSEWHERE };

union address {
    struct sockaddr sa;
    struct sockaddr_in in;
    struct sockaddr_in6 in6;
};

struct prefix {
    unsigned char address[16];
    int bits;
};

struct route {
    int internet;
    unsigned short internal;
    unsigned short external;
    int first_blocked;
    int blocked_count;
};

struct arena {
    void *allocations[MAX_ALLOCATIONS];
    int count;
};

struct command {
    char *path;
    char **argv;
    char **env;
};

static const char *const variables[] = {
    "DYLD_INSERT_LIBRARIES", "NETWORK_NAMESPACE", "NETWORK_NAMESPACE_LOOPBACK_IP",
    "NETWORK_NAMESPACE_DIR", "NETWORK_NAMESPACE_SHIM_PATH",
};

#define VARIABLES (sizeof variables / sizeof variables[0])

static const char *const protected_dirs[] = {
    "/bin/", "/sbin/", "/usr/bin/", "/usr/sbin/", "/usr/libexec/", "/System/",
};

static const char *const shells[] = {"sh", "bash", "zsh", "dash", "ksh"};

static const char export_shim[] = "export DYLD_INSERT_LIBRARIES=\"$NETWORK_NAMESPACE_SHIM_PATH\"\n";

static int active;
static struct in_addr namespace_ip;
static struct in_addr localhost_ip;
static char *namespace_dir;
static char *shim_path;
static char *exports[VARIABLES];

static union address bound[MAX_FDS];
static union address peers[MAX_FDS];

static pthread_mutex_t routes_lock = PTHREAD_MUTEX_INITIALIZER;
static struct route routes[MAX_ROUTES];
static int route_count;
static struct prefix blocked[MAX_BLOCKED];
static int blocked_count;
static ino_t routes_inode;
static struct timespec routes_changed;

static void *arena_alloc(struct arena *arena, size_t size) {
    if (arena->count == MAX_ALLOCATIONS) {
        return NULL;
    }

    void *p = calloc(1, size);
    if (p != NULL) {
        arena->allocations[arena->count++] = p;
    }

    return p;
}

static void arena_free(struct arena *arena) {
    for (int i = 0; i < arena->count; i++) {
        free(arena->allocations[i]);
    }

    arena->count = 0;
}

static char *join(struct arena *arena, const char *a, const char *b, const char *c) {
    size_t size = strlen(a) + strlen(b) + strlen(c) + 1;
    char *s = arena_alloc(arena, size);
    if (s != NULL) {
        snprintf(s, size, "%s%s%s", a, b, c);
    }

    return s;
}

static int count(char *const list[]) {
    int n = 0;
    while (list != NULL && list[n] != NULL) {
        n++;
    }

    return n;
}

static char *concat(const char *a, const char *b) {
    size_t size = strlen(a) + strlen(b) + 1;
    char *s = malloc(size);
    if (s != NULL) {
        snprintf(s, size, "%s%s", a, b);
    }

    return s;
}

static int start_time(pid_t pid, struct timeval *time) {
    int mib[4] = {CTL_KERN, KERN_PROC, KERN_PROC_PID, pid};
    struct kinfo_proc info;
    size_t size = sizeof info;

    if (sysctl(mib, 4, &info, &size, NULL, 0) != 0 || size == 0) {
        return -1;
    }

    *time = info.kp_proc.p_starttime;

    return 0;
}

static void register_pid(void) {
    int saved = errno;
    struct timeval time;
    char path[PATH_MAX];
    char line[64];

    if (start_time(getpid(), &time) == 0) {
        snprintf(path, sizeof path, "%s/pids/%d", namespace_dir, getpid());
        int fd = open(path, O_WRONLY | O_CREAT | O_TRUNC | O_CLOEXEC, 0600);
        if (fd >= 0) {
            int n = snprintf(line, sizeof line, "%ld.%06d\n", (long)time.tv_sec, (int)time.tv_usec);
            write(fd, line, (size_t)n);
            close(fd);
        }
    }

    errno = saved;
}

static void unregister_pid(void) {
    char path[PATH_MAX];

    snprintf(path, sizeof path, "%s/pids/%d", namespace_dir, getpid());
    unlink(path);
}

__attribute__((constructor)) static void start(void) {
    const char *address = getenv("NETWORK_NAMESPACE_LOOPBACK_IP");
    const char *dir = getenv("NETWORK_NAMESPACE_DIR");
    const char *shim = getenv("NETWORK_NAMESPACE_SHIM_PATH");

    if (address == NULL || dir == NULL || shim == NULL ||
        inet_pton(AF_INET, address, &namespace_ip) != 1) {
        return;
    }

    inet_pton(AF_INET, "127.0.0.1", &localhost_ip);
    namespace_dir = strdup(dir);
    shim_path = strdup(shim);

    for (size_t i = 0; i < VARIABLES; i++) {
        const char *value = i == 0 ? shim : getenv(variables[i]);
        char *name = concat(variables[i], "=");
        exports[i] = concat(name, value != NULL ? value : "");
        free(name);
    }

    active = 1;
    register_pid();
    pthread_atfork(NULL, NULL, register_pid);
}

__attribute__((destructor)) static void stop(void) {
    if (active) {
        unregister_pid();
    }
}

static int parse_prefix(const char *text, struct prefix *prefix) {
    char copy[64];
    struct in_addr v4;
    int bits = -1;

    strlcpy(copy, text, sizeof copy);
    copy[strcspn(copy, " \t\r\n")] = '\0';

    char *slash = strchr(copy, '/');
    if (slash != NULL) {
        *slash = '\0';
        bits = atoi(slash + 1);
    }

    memset(prefix, 0, sizeof *prefix);

    if (inet_pton(AF_INET, copy, &v4) == 1) {
        prefix->address[10] = 0xff;
        prefix->address[11] = 0xff;
        memcpy(&prefix->address[12], &v4, 4);
        prefix->bits = (bits < 0 ? 32 : bits) + 96;
        return 1;
    }

    if (inet_pton(AF_INET6, copy, prefix->address) == 1) {
        prefix->bits = bits < 0 ? 128 : bits;
        return 1;
    }

    return 0;
}

static void parse_line(const char *line) {
    unsigned internal = 0, external = 0;
    char cidr[64];

    if (sscanf(line, "blocked %63s", cidr) == 1) {
        if (route_count > 0 && routes[route_count - 1].internet && blocked_count < MAX_BLOCKED &&
            parse_prefix(cidr, &blocked[blocked_count])) {
            blocked_count++;
            routes[route_count - 1].blocked_count++;
        }

        return;
    }

    if (route_count == MAX_ROUTES) {
        return;
    }

    struct route *route = &routes[route_count];

    if (sscanf(line, "host %u %u", &internal, &external) == 2) {
        route->internet = 0;
    } else if (sscanf(line, "internet %u", &external) == 1) {
        route->internet = 1;
    } else {
        return;
    }

    route->internal = (unsigned short)internal;
    route->external = (unsigned short)external;
    route->first_blocked = blocked_count;
    route->blocked_count = 0;
    route_count++;
}

static void load_routes(void) {
    char path[PATH_MAX];
    char line[128];
    struct stat info;

    snprintf(path, sizeof path, "%s/shim_routes.txt", namespace_dir);

    if (stat(path, &info) != 0) {
        route_count = 0;
        return;
    }

    if (info.st_ino == routes_inode && info.st_mtimespec.tv_sec == routes_changed.tv_sec &&
        info.st_mtimespec.tv_nsec == routes_changed.tv_nsec) {
        return;
    }

    FILE *file = fopen(path, "r");
    if (file == NULL) {
        return;
    }

    route_count = 0;
    blocked_count = 0;

    while (fgets(line, sizeof line, file) != NULL) {
        parse_line(line);
    }

    fclose(file);

    routes_inode = info.st_ino;
    routes_changed = info.st_mtimespec;
}

static int host_port(unsigned short port, unsigned short *external) {
    int allowed = 0;

    pthread_mutex_lock(&routes_lock);
    load_routes();

    for (int i = 0; i < route_count && !allowed; i++) {
        if (routes[i].internet || (routes[i].internal != 0 && routes[i].internal != port)) {
            continue;
        }

        *external = routes[i].external != 0 ? routes[i].external : port;
        allowed = 1;
    }

    pthread_mutex_unlock(&routes_lock);

    return allowed;
}

static int prefix_contains(const struct prefix *prefix, const unsigned char address[16]) {
    int whole = prefix->bits / 8, rest = prefix->bits % 8;

    if (memcmp(prefix->address, address, (size_t)whole) != 0) {
        return 0;
    }

    if (rest == 0) {
        return 1;
    }

    unsigned char mask = (unsigned char)(0xff << (8 - rest));

    return (prefix->address[whole] & mask) == (address[whole] & mask);
}

static int blocks(const struct route *route, const unsigned char address[16]) {
    for (int i = route->first_blocked; i < route->first_blocked + route->blocked_count; i++) {
        if (prefix_contains(&blocked[i], address)) {
            return 1;
        }
    }

    return 0;
}

static int internet_allows(const unsigned char address[16], unsigned short port) {
    int allowed = 0;

    pthread_mutex_lock(&routes_lock);
    load_routes();

    for (int i = 0; i < route_count && !allowed; i++) {
        const struct route *r = &routes[i];

        allowed = r->internet &&
                  (port == DNS_PORT ||
                   ((r->external == 0 || r->external == port) && !blocks(r, address)));
    }

    pthread_mutex_unlock(&routes_lock);

    return allowed;
}

static void as_ipv6(const struct sockaddr *sa, unsigned char address[16]) {
    memset(address, 0, 16);

    if (sa->sa_family == AF_INET) {
        address[10] = 0xff;
        address[11] = 0xff;
        memcpy(&address[12], &((const struct sockaddr_in *)sa)->sin_addr, 4);
    } else {
        memcpy(address, &((const struct sockaddr_in6 *)sa)->sin6_addr, 16);
    }
}

static int socket_type(int fd) {
    int type = 0;
    socklen_t size = sizeof type;

    getsockopt(fd, SOL_SOCKET, SO_TYPE, &type, &size);

    return type;
}

static int ipv4(const struct sockaddr *sa, socklen_t size, struct in_addr *address,
                unsigned short *port) {
    if (sa->sa_family == AF_INET && size >= sizeof(struct sockaddr_in)) {
        const struct sockaddr_in *in = (const struct sockaddr_in *)sa;
        *address = in->sin_addr;
        *port = ntohs(in->sin_port);
        return 1;
    }

    if (sa->sa_family == AF_INET6 && size >= sizeof(struct sockaddr_in6)) {
        const struct sockaddr_in6 *in6 = (const struct sockaddr_in6 *)sa;
        if (IN6_IS_ADDR_V4MAPPED(&in6->sin6_addr)) {
            memcpy(&address->s_addr, &in6->sin6_addr.s6_addr[12], 4);
            *port = ntohs(in6->sin6_port);
            return 1;
        }
    }

    return 0;
}

static enum kind classify4(struct in_addr address) {
    uint32_t a = address.s_addr;

    if (a == localhost_ip.s_addr || a == INADDR_ANY || a == namespace_ip.s_addr) {
        return LOCAL;
    }

    if ((ntohl(a) >> 24) == 127) {
        return LOOPBACK;
    }

    return ELSEWHERE;
}

static enum kind classify6(const struct in6_addr *address) {
    if (IN6_IS_ADDR_LOOPBACK(address) || IN6_IS_ADDR_UNSPECIFIED(address)) {
        return LOCAL;
    }

    return ELSEWHERE;
}

static socklen_t make_address(union address *out, int family, struct in_addr address,
                              unsigned short port) {
    memset(out, 0, sizeof *out);

    if (family == AF_INET) {
        out->in.sin_len = sizeof out->in;
        out->in.sin_family = AF_INET;
        out->in.sin_port = htons(port);
        out->in.sin_addr = address;
        return sizeof out->in;
    }

    out->in6.sin6_len = sizeof out->in6;
    out->in6.sin6_family = AF_INET6;
    out->in6.sin6_port = htons(port);
    out->in6.sin6_addr.s6_addr[10] = 0xff;
    out->in6.sin6_addr.s6_addr[11] = 0xff;
    memcpy(&out->in6.sin6_addr.s6_addr[12], &address.s_addr, 4);

    return sizeof out->in6;
}

static socklen_t make_loopback6(union address *out, unsigned short port) {
    memset(out, 0, sizeof *out);
    out->in6.sin6_len = sizeof out->in6;
    out->in6.sin6_family = AF_INET6;
    out->in6.sin6_port = htons(port);
    out->in6.sin6_addr = in6addr_loopback;

    return sizeof out->in6;
}

static int is_namespace(const union address *address) {
    struct in_addr v4;
    unsigned short port;

    return ipv4(&address->sa, address->sa.sa_len, &v4, &port) &&
           v4.s_addr == namespace_ip.s_addr;
}

static void remember(union address *table, int fd, const struct sockaddr *sa, socklen_t size) {
    if (fd < 0 || fd >= MAX_FDS) {
        return;
    }

    memset(&table[fd], 0, sizeof table[fd]);

    if (sa != NULL) {
        memcpy(&table[fd], sa, size < sizeof table[fd] ? size : sizeof table[fd]);
        table[fd].sa.sa_len = (unsigned char)(size < sizeof table[fd] ? size : sizeof table[fd]);
    }
}

static void forget(int fd) {
    remember(bound, fd, NULL, 0);
    remember(peers, fd, NULL, 0);
}

static int listening(int type, unsigned short port) {
    int saved = errno;
    int fd = socket(AF_INET, type == SOCK_DGRAM ? SOCK_DGRAM : SOCK_STREAM, 0);
    int taken = 0;

    if (fd >= 0) {
        union address probe;
        socklen_t size = make_address(&probe, AF_INET, namespace_ip, port);
        int on = 1;

        setsockopt(fd, SOL_SOCKET, SO_REUSEADDR, &on, sizeof on);
        taken = bind(fd, &probe.sa, size) != 0 && errno == EADDRINUSE;
        close(fd);
    }

    errno = saved;

    return taken;
}

static socklen_t bind_target(int fd, const struct sockaddr *sa, socklen_t size, union address *out) {
    struct in_addr v4;
    unsigned short port = 0;
    int wildcard_ok;

    if (sa->sa_family == AF_INET6 && size >= sizeof(struct sockaddr_in6)) {
        port = ntohs(((const struct sockaddr_in6 *)sa)->sin6_port);
    } else if (sa->sa_family == AF_INET && size >= sizeof(struct sockaddr_in)) {
        port = ntohs(((const struct sockaddr_in *)sa)->sin_port);
    } else {
        return 0;
    }

    wildcard_ok = port != 0 || socket_type(fd) == SOCK_STREAM;

    if (ipv4(sa, size, &v4, &port)) {
        if (v4.s_addr == localhost_ip.s_addr || (v4.s_addr == INADDR_ANY && wildcard_ok)) {
            return make_address(out, sa->sa_family, namespace_ip, port);
        }

        return 0;
    }

    const struct in6_addr *v6 = &((const struct sockaddr_in6 *)sa)->sin6_addr;
    if (IN6_IS_ADDR_LOOPBACK(v6) || (IN6_IS_ADDR_UNSPECIFIED(v6) && wildcard_ok)) {
        return make_address(out, AF_INET6, namespace_ip, port);
    }

    return 0;
}

static void dual_stack(int fd) {
    int off = 0;

    setsockopt(fd, IPPROTO_IPV6, IPV6_V6ONLY, &off, sizeof off);
}

static int shim_bind(int fd, const struct sockaddr *sa, socklen_t size) {
    union address target;
    socklen_t target_size = active && sa != NULL ? bind_target(fd, sa, size, &target) : 0;

    if (target_size == 0) {
        remember(bound, fd, NULL, 0);
        return bind(fd, sa, size);
    }

    int on = 1;
    setsockopt(fd, SOL_SOCKET, SO_REUSEADDR, &on, sizeof on);

    if (target.sa.sa_family == AF_INET6) {
        dual_stack(fd);
    }

    int result = bind(fd, &target.sa, target_size);
    if (result == 0) {
        remember(bound, fd, sa, size);
    }

    return result;
}

static void note_port(int fd) {
    int saved = errno;
    union address local;
    socklen_t size = sizeof local;
    char path[PATH_MAX];

    if (getsockname(fd, &local.sa, &size) == 0 && is_namespace(&local)) {
        struct in_addr v4;
        unsigned short port;

        ipv4(&local.sa, size, &v4, &port);
        snprintf(path, sizeof path, "%s/listening_ports/%u", namespace_dir, port);

        int file = open(path, O_WRONLY | O_CREAT | O_CLOEXEC, 0600);
        if (file >= 0) {
            close(file);
        }
    }

    errno = saved;
}

static int shim_listen(int fd, int backlog) {
    int result = listen(fd, backlog);

    if (result == 0 && active) {
        note_port(fd);
    }

    return result;
}

/*
 * route decides where a connection or datagram to `sa` goes: 1 to `out`, 0 where it was sent, or
 * -1 nowhere.
 */
static int route(int fd, const struct sockaddr *sa, socklen_t size, union address *out,
                 socklen_t *out_size) {
    struct in_addr v4;
    unsigned short port, external;
    enum kind kind;

    if (!active || sa == NULL || (sa->sa_family != AF_INET && sa->sa_family != AF_INET6)) {
        return 0;
    }

    int is4 = ipv4(sa, size, &v4, &port);

    if (is4) {
        kind = classify4(v4);
    } else if (size >= sizeof(struct sockaddr_in6)) {
        const struct sockaddr_in6 *in6 = (const struct sockaddr_in6 *)sa;
        kind = classify6(&in6->sin6_addr);
        port = ntohs(in6->sin6_port);
    } else {
        return 0;
    }

    switch (kind) {
    case LOCAL:
        if (listening(socket_type(fd), port)) {
            *out_size = make_address(out, sa->sa_family, namespace_ip, port);
            return 1;
        }

        if (!host_port(port, &external)) {
            return -1;
        }

        *out_size = is4 ? make_address(out, sa->sa_family, localhost_ip, external)
                        : make_loopback6(out, external);
        return 1;
    case LOOPBACK:
        if (!host_port(port, &external)) {
            return -1;
        }

        *out_size = make_address(out, sa->sa_family, v4, external);
        return 1;
    case ELSEWHERE:
        break;
    }

    unsigned char address[16];
    as_ipv6(sa, address);

    return internet_allows(address, port) ? 0 : -1;
}

static int connect_to(int (*real)(int, const struct sockaddr *, socklen_t), int fd,
                      const struct sockaddr *sa, socklen_t size) {
    union address target;
    socklen_t target_size = 0;

    switch (route(fd, sa, size, &target, &target_size)) {
    case -1:
        errno = ECONNREFUSED;
        return -1;
    case 0:
        remember(peers, fd, NULL, 0);
        return real(fd, sa, size);
    }

    if (target.sa.sa_family == AF_INET6) {
        dual_stack(fd);
    }

    int result = real(fd, &target.sa, target_size);
    if (result == 0 || errno == EINPROGRESS) {
        int saved = errno;
        remember(peers, fd, sa, size);
        errno = saved;
    }

    return result;
}

static void copy_out(struct sockaddr *sa, socklen_t *size, const union address *address,
                     socklen_t address_size) {
    if (sa == NULL || size == NULL) {
        return;
    }

    memcpy(sa, address, *size < address_size ? *size : address_size);
    *size = address_size;
}

static void as_localhost(union address *address) {
    struct in_addr v4;
    unsigned short port;

    ipv4(&address->sa, address->sa.sa_len, &v4, &port);
    make_address(address, address->sa.sa_family, localhost_ip, port);
}

static void local_name(int fd, union address *address) {
    if (!active || !is_namespace(address)) {
        return;
    }

    struct in_addr v4;
    unsigned short port, asked_port = 0;

    ipv4(&address->sa, address->sa.sa_len, &v4, &port);

    if (fd >= 0 && fd < MAX_FDS && bound[fd].sa.sa_family == address->sa.sa_family) {
        union address asked = bound[fd];

        asked_port = ntohs(asked.sa.sa_family == AF_INET ? asked.in.sin_port : asked.in6.sin6_port);
        if (asked_port == 0 || asked_port == port) {
            *address = asked;
            if (address->sa.sa_family == AF_INET) {
                address->in.sin_port = htons(port);
            } else {
                address->in6.sin6_port = htons(port);
            }

            return;
        }
    }

    as_localhost(address);
}

static void peer_name(int fd, union address *address) {
    if (!active) {
        return;
    }

    if (fd >= 0 && fd < MAX_FDS && peers[fd].sa.sa_family == address->sa.sa_family) {
        *address = peers[fd];
        return;
    }

    if (is_namespace(address)) {
        as_localhost(address);
    }
}

static int shim_connect(int fd, const struct sockaddr *sa, socklen_t size) {
    return connect_to(connect, fd, sa, size);
}

static int shim_socket(int domain, int type, int protocol) {
    int fd = socket(domain, type, protocol);

    if (fd >= 0) {
        forget(fd);
    }

    return fd;
}

static int shim_getsockname(int fd, struct sockaddr *sa, socklen_t *size) {
    union address address;
    socklen_t address_size = sizeof address;

    if (getsockname(fd, &address.sa, &address_size) != 0) {
        return -1;
    }

    local_name(fd, &address);
    copy_out(sa, size, &address, address.sa.sa_len ? address.sa.sa_len : address_size);

    return 0;
}

static int shim_getpeername(int fd, struct sockaddr *sa, socklen_t *size) {
    union address address;
    socklen_t address_size = sizeof address;

    if (getpeername(fd, &address.sa, &address_size) != 0) {
        return -1;
    }

    peer_name(fd, &address);
    copy_out(sa, size, &address, address.sa.sa_len ? address.sa.sa_len : address_size);

    return 0;
}

static int shim_accept(int fd, struct sockaddr *sa, socklen_t *size) {
    union address address;
    socklen_t address_size = sizeof address;

    int conn = accept(fd, &address.sa, &address_size);
    if (conn < 0) {
        return conn;
    }

    forget(conn);

    if (active && is_namespace(&address)) {
        as_localhost(&address);
    }

    copy_out(sa, size, &address, address_size);

    return conn;
}

static ssize_t shim_sendto(int fd, const void *buffer, size_t length, int flags,
                           const struct sockaddr *sa, socklen_t size) {
    union address target;
    socklen_t target_size = 0;

    switch (sa == NULL ? 0 : route(fd, sa, size, &target, &target_size)) {
    case -1:
        errno = ECONNREFUSED;
        return -1;
    case 0:
        return sendto(fd, buffer, length, flags, sa, size);
    }

    return sendto(fd, buffer, length, flags, &target.sa, target_size);
}

static ssize_t shim_recvfrom(int fd, void *buffer, size_t length, int flags, struct sockaddr *sa,
                             socklen_t *size) {
    union address address;
    socklen_t address_size = sizeof address;

    if (sa == NULL) {
        return recvfrom(fd, buffer, length, flags, NULL, NULL);
    }

    ssize_t n = recvfrom(fd, buffer, length, flags, &address.sa, &address_size);
    if (n < 0) {
        return n;
    }

    if (active && address_size > 0 && is_namespace(&address)) {
        as_localhost(&address);
    }

    copy_out(sa, size, &address, address_size);

    return n;
}

static ssize_t shim_sendmsg(int fd, const struct msghdr *message, int flags) {
    union address target;
    socklen_t target_size = 0;

    if (message == NULL || message->msg_name == NULL) {
        return sendmsg(fd, message, flags);
    }

    switch (route(fd, message->msg_name, message->msg_namelen, &target, &target_size)) {
    case -1:
        errno = ECONNREFUSED;
        return -1;
    case 0:
        return sendmsg(fd, message, flags);
    }

    struct msghdr copy = *message;
    copy.msg_name = &target;
    copy.msg_namelen = target_size;

    return sendmsg(fd, &copy, flags);
}

static ssize_t shim_recvmsg(int fd, struct msghdr *message, int flags) {
    ssize_t n = recvmsg(fd, message, flags);

    if (n >= 0 && active && message != NULL && message->msg_name != NULL &&
        message->msg_namelen >= sizeof(struct sockaddr_in)) {
        union address address;

        memset(&address, 0, sizeof address);
        memcpy(&address, message->msg_name,
               message->msg_namelen < sizeof address ? message->msg_namelen : sizeof address);

        if (is_namespace(&address)) {
            as_localhost(&address);
            memcpy(message->msg_name, &address,
                   message->msg_namelen < sizeof address ? message->msg_namelen : sizeof address);
        }
    }

    return n;
}

static int is_protected(const char *path) {
    for (size_t i = 0; i < sizeof protected_dirs / sizeof protected_dirs[0]; i++) {
        if (strncmp(path, protected_dirs[i], strlen(protected_dirs[i])) == 0) {
            return 1;
        }
    }

    return 0;
}

static const char *base_name(const char *path) {
    const char *slash = strrchr(path, '/');

    return slash != NULL ? slash + 1 : path;
}

static int is_shell(const char *path) {
    for (size_t i = 0; i < sizeof shells / sizeof shells[0]; i++) {
        if (strcmp(base_name(path), shells[i]) == 0) {
            return 1;
        }
    }

    return 0;
}

static const char *lookup(char **env, const char *name) {
    size_t length = strlen(name);

    for (int i = 0; env != NULL && env[i] != NULL; i++) {
        if (strncmp(env[i], name, length) == 0 && env[i][length] == '=') {
            return env[i] + length + 1;
        }
    }

    return NULL;
}

static int is_ours(const char *entry) {
    for (size_t i = 0; i < VARIABLES; i++) {
        size_t length = strlen(variables[i]);
        if (strncmp(entry, variables[i], length) == 0 && entry[length] == '=') {
            return 1;
        }
    }

    return 0;
}

static char **child_env(struct arena *arena, char *const env[]) {
    int n = count(env);
    char **result = arena_alloc(arena, (size_t)(n + VARIABLES + 1) * sizeof(char *));
    int k = 0;

    if (result == NULL) {
        return (char **)env;
    }

    for (int i = 0; i < n; i++) {
        if (!is_ours(env[i])) {
            result[k++] = env[i];
        }
    }

    const char *inserted = lookup((char **)env, "DYLD_INSERT_LIBRARIES");
    int libraries = k;

    for (size_t i = 0; i < VARIABLES; i++) {
        result[k++] = exports[i];
    }

    if (inserted != NULL && *inserted != '\0' && strstr(inserted, shim_path) == NULL) {
        result[libraries] = join(arena, exports[0], ":", inserted);
    }

    return result;
}

static char *resolve(struct arena *arena, const char *name, const char *path) {
    if (strchr(name, '/') != NULL) {
        return (char *)name;
    }

    path = path != NULL ? path : "/usr/bin:/bin:/usr/sbin:/sbin";

    while (*path != '\0') {
        const char *end = strchr(path, ':');
        size_t length = end != NULL ? (size_t)(end - path) : strlen(path);
        char dir[PATH_MAX];
        struct stat info;

        snprintf(dir, sizeof dir, "%.*s/", (int)length, length > 0 ? path : ".");

        char *candidate = join(arena, dir, name, "");
        if (candidate != NULL && stat(candidate, &info) == 0 && S_ISREG(info.st_mode) &&
            access(candidate, X_OK) == 0) {
            return candidate;
        }

        path += length + (end != NULL ? 1 : 0);
    }

    return NULL;
}

static char **splice(struct arena *arena, char *const head[], int heads, char *const tail[]) {
    int tails = count(tail);
    char **argv = arena_alloc(arena, (size_t)(heads + tails + 1) * sizeof(char *));

    if (argv != NULL) {
        memcpy(argv, head, (size_t)heads * sizeof(char *));
        memcpy(argv + heads, tail, (size_t)tails * sizeof(char *));
    }

    return argv;
}

static int use_script(struct arena *arena, struct command *c, int script);

static int rewrite_shell(struct arena *arena, struct command *c) {
    int i = 1, command = 0;

    while (c->argv[i] != NULL && (c->argv[i][0] == '-' || c->argv[i][0] == '+')) {
        const char *option = c->argv[i];

        if (strcmp(option, "--") == 0 || strcmp(option, "-") == 0) {
            i++;
            break;
        }

        if (option[0] == '-' && option[1] != '-' && strchr(option + 1, 'c') != NULL) {
            command = 1;
        }

        i += strcmp(option + 1, "o") == 0 && c->argv[i + 1] != NULL ? 2 : 1;
    }

    if (c->argv[i] == NULL) {
        return 0;
    }

    if (command) {
        c->argv[i] = join(arena, export_shim, c->argv[i], "");
        return 1;
    }

    return use_script(arena, c, i);
}

static int use_script(struct arena *arena, struct command *c, int script) {
    int tails = count(c->argv + script + 1);
    char **argv = arena_alloc(arena, (size_t)(script + tails + 4) * sizeof(char *));
    const char *path = c->argv[script];
    int k = 0;

    if (argv == NULL) {
        return 0;
    }

    for (int i = 0; i < script; i++) {
        argv[k++] = c->argv[i];
    }

    argv[k++] = "-c";
    argv[k++] = join(arena, export_shim, ". \"$0\"", "");
    argv[k++] = strchr(path, '/') != NULL ? (char *)path : join(arena, "./", path, "");

    for (int i = 0; i < tails; i++) {
        argv[k++] = c->argv[script + 1 + i];
    }

    c->argv = argv;

    return 1;
}

static int set_env(struct arena *arena, struct command *c, char *assignment) {
    size_t length = (size_t)(strchr(assignment, '=') - assignment);
    int n = count(c->env);

    for (int i = 0; i < n; i++) {
        if (strncmp(c->env[i], assignment, length + 1) == 0) {
            c->env[i] = assignment;
            return 1;
        }
    }

    char **env = splice(arena, c->env, n, (char *[]){assignment, NULL});
    if (env == NULL) {
        return 0;
    }

    c->env = env;

    return 1;
}

static int rewrite_env(struct arena *arena, struct command *c) {
    int i = 1;

    while (c->argv[i] != NULL && c->argv[i][0] != '-' && strchr(c->argv[i], '=') != NULL) {
        if (!set_env(arena, c, c->argv[i])) {
            return 0;
        }

        i++;
    }

    if (c->argv[i] == NULL || c->argv[i][0] == '-') {
        return 0;
    }

    char *path = resolve(arena, c->argv[i], lookup(c->env, "PATH"));
    if (path == NULL) {
        return 0;
    }

    c->path = path;
    c->argv += i;

    return 1;
}

static int read_shebang(struct arena *arena, const char *path, char ***words) {
    char line[512];
    int fd = open(path, O_RDONLY | O_CLOEXEC);

    if (fd < 0) {
        return 0;
    }

    ssize_t n = read(fd, line, sizeof line - 1);
    close(fd);

    if (n < 3 || line[0] != '#' || line[1] != '!') {
        return 0;
    }

    line[n] = '\0';
    line[strcspn(line, "\n")] = '\0';

    char **list = arena_alloc(arena, 32 * sizeof(char *));
    char *copy = join(arena, line + 2, "", "");
    int k = 0;

    if (list == NULL || copy == NULL) {
        return 0;
    }

    for (char *word = strtok(copy, " \t"); word != NULL && k < 31; word = strtok(NULL, " \t")) {
        list[k++] = word;
    }

    *words = list;

    return k;
}

static void rewrite(struct arena *arena, struct command *c, int depth) {
    char **words;
    int n;

    if (depth > 4 || c->path == NULL || c->argv == NULL || c->argv[0] == NULL) {
        return;
    }

    if (is_protected(c->path)) {
        if (is_shell(c->path)) {
            rewrite_shell(arena, c);
        } else if (strcmp(c->path, "/usr/bin/env") == 0 && rewrite_env(arena, c)) {
            rewrite(arena, c, depth + 1);
        }

        return;
    }

    n = read_shebang(arena, c->path, &words);
    if (n == 0 || !is_protected(words[0])) {
        return;
    }

    if (strcmp(words[0], "/usr/bin/env") == 0 && n > 1 && strcmp(words[1], "-S") == 0) {
        memmove(words + 1, words + 2, (size_t)(n - 1) * sizeof(char *));
        n--;
    }

    char **argv = splice(arena, words, n, (char *[]){c->path, NULL});
    if (argv == NULL) {
        return;
    }

    c->argv = splice(arena, argv, n + 1, c->argv + 1);
    c->path = words[0];

    rewrite(arena, c, depth + 1);
}

static struct command prepare(struct arena *arena, const char *path, char *const argv[],
                              char *const env[]) {
    struct command c = {(char *)path, NULL, child_env(arena, env)};
    int n = count(argv);

    c.argv = splice(arena, argv, n, (char *[]){NULL});
    if (c.argv == NULL) {
        c.argv = (char **)argv;
        return c;
    }

    rewrite(arena, &c, 0);

    return c;
}

static int shim_execve(const char *path, char *const argv[], char *const env[]) {
    struct arena arena = {0};

    if (!active || path == NULL || argv == NULL) {
        return execve(path, argv, env);
    }

    struct command c = prepare(&arena, path, argv, env);
    int result = execve(c.path, c.argv, c.env);
    int saved = errno;

    arena_free(&arena);
    errno = saved;

    return result;
}

static int shim_execv(const char *path, char *const argv[]) {
    return shim_execve(path, argv, *_NSGetEnviron());
}

static int shim_execvp(const char *file, char *const argv[]) {
    struct arena arena = {0};
    char *path = active && file != NULL ? resolve(&arena, file, getenv("PATH")) : NULL;

    if (path == NULL) {
        arena_free(&arena);
        return execvp(file, argv);
    }

    int result = shim_execve(path, argv, *_NSGetEnviron());
    int saved = errno;

    arena_free(&arena);
    errno = saved;

    return result;
}

static int shim_posix_spawn(pid_t *pid, const char *path,
                            const posix_spawn_file_actions_t *actions,
                            const posix_spawnattr_t *attributes, char *const argv[],
                            char *const env[]) {
    struct arena arena = {0};

    if (!active || path == NULL || argv == NULL) {
        return posix_spawn(pid, path, actions, attributes, argv, env);
    }

    struct command c = prepare(&arena, path, argv, env != NULL ? env : *_NSGetEnviron());
    int result = posix_spawn(pid, c.path, actions, attributes, c.argv, c.env);

    arena_free(&arena);

    return result;
}

static int shim_posix_spawnp(pid_t *pid, const char *file,
                             const posix_spawn_file_actions_t *actions,
                             const posix_spawnattr_t *attributes, char *const argv[],
                             char *const env[]) {
    struct arena arena = {0};
    char *path = active && file != NULL ? resolve(&arena, file, getenv("PATH")) : NULL;

    if (path == NULL) {
        arena_free(&arena);
        return posix_spawnp(pid, file, actions, attributes, argv, env);
    }

    int result = shim_posix_spawn(pid, path, actions, attributes, argv, env);

    arena_free(&arena);

    return result;
}

INTERPOSE(shim_socket, socket);
INTERPOSE(shim_bind, bind);
INTERPOSE(shim_listen, listen);
INTERPOSE(shim_connect, connect);
INTERPOSE(shim_accept, accept);
INTERPOSE(shim_getsockname, getsockname);
INTERPOSE(shim_getpeername, getpeername);
INTERPOSE(shim_sendto, sendto);
INTERPOSE(shim_recvfrom, recvfrom);
INTERPOSE(shim_sendmsg, sendmsg);
INTERPOSE(shim_recvmsg, recvmsg);
INTERPOSE(shim_execve, execve);
INTERPOSE(shim_execv, execv);
INTERPOSE(shim_execvp, execvp);
INTERPOSE(shim_posix_spawn, posix_spawn);
INTERPOSE(shim_posix_spawnp, posix_spawnp);
