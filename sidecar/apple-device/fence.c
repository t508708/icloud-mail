#define _GNU_SOURCE
#include <stddef.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <strings.h>
#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <poll.h>
#include <time.h>
#include <unistd.h>
#include <netinet/in.h>
#include <sys/socket.h>
#include <arpa/inet.h>

static int fence_block_non_loopback_enabled(void) {
    const char *val = getenv("SIDECAR_FENCE_BLOCK_NON_LOOPBACK");
    if (!val || !val[0]) {
        return 0;
    }
    return (strcmp(val, "1") == 0 || strcasecmp(val, "true") == 0 || strcasecmp(val, "yes") == 0);
}

static uint16_t fence_parse_port_env(const char *name) {
    const char *val = getenv(name);
    char *end = NULL;
    long parsed;
    if (!val || val[0] < '1' || val[0] > '9') {
        return 0;
    }
    errno = 0;
    parsed = strtol(val, &end, 10);
    if (errno != 0 || !end || *end != '\0' || parsed < 1 || parsed > 65535) {
        return 0;
    }
    return (uint16_t)parsed;
}

static int64_t fence_monotonic_ms(void) {
    struct timespec ts;
    if (clock_gettime(CLOCK_MONOTONIC, &ts) != 0) {
        return 0;
    }
    return (int64_t)ts.tv_sec * 1000 + (int64_t)(ts.tv_nsec / 1000000);
}

static int64_t fence_tunnel_timeout_ms(int caller_nonblock) {
    const char *val = getenv("SIDECAR_FENCE_TUNNEL_TIMEOUT_MS");
    char *end = NULL;
    long parsed;
    if (!val || val[0] < '1' || val[0] > '9') {
        return caller_nonblock ? 2000 : 20000;
    }
    errno = 0;
    parsed = strtol(val, &end, 10);
    if (errno != 0 || !end || *end != '\0' || parsed < 200 || parsed > 60000) {
        return caller_nonblock ? 2000 : 20000;
    }
    return (int64_t)parsed;
}

static int fence_is_ipv4_loopback(const struct sockaddr_in *in) {
    uint32_t host_ip = ntohl(in->sin_addr.s_addr);
    return (host_ip & 0xFF000000U) == 0x7F000000U;
}

static int fence_is_ipv6_loopback(const struct sockaddr_in6 *in6) {
    if (IN6_IS_ADDR_LOOPBACK(&in6->sin6_addr)) {
        return 1;
    }
    if (IN6_IS_ADDR_V4MAPPED(&in6->sin6_addr) && in6->sin6_addr.s6_addr[12] == 127) {
        return 1;
    }
    return 0;
}

static int fence_addr_is_loopback(const struct sockaddr *addr, socklen_t addrlen) {
    if (!addr) {
        return 1;
    }
    if (addr->sa_family == AF_INET && addrlen >= (socklen_t)sizeof(struct sockaddr_in)) {
        return fence_is_ipv4_loopback((const struct sockaddr_in *)addr);
    }
    if (addr->sa_family == AF_INET6 && addrlen >= (socklen_t)sizeof(struct sockaddr_in6)) {
        return fence_is_ipv6_loopback((const struct sockaddr_in6 *)addr);
    }
    return 1;
}

static int fence_addr_matches_token(const struct sockaddr *addr, socklen_t addrlen, const char *token) {
    struct in_addr v4;
    struct in6_addr v6;
    if (!addr || !token || !token[0]) {
        return 0;
    }
    if (addr->sa_family == AF_INET && addrlen >= (socklen_t)sizeof(struct sockaddr_in) &&
        inet_pton(AF_INET, token, &v4) == 1) {
        return memcmp(&v4, &((const struct sockaddr_in *)addr)->sin_addr, sizeof(v4)) == 0;
    }
    if (addr->sa_family == AF_INET6 && addrlen >= (socklen_t)sizeof(struct sockaddr_in6)) {
        const struct sockaddr_in6 *in6 = (const struct sockaddr_in6 *)addr;
        if (inet_pton(AF_INET6, token, &v6) == 1) {
            return memcmp(&v6, &in6->sin6_addr, sizeof(v6)) == 0;
        }
        if (inet_pton(AF_INET, token, &v4) == 1 && IN6_IS_ADDR_V4MAPPED(&in6->sin6_addr)) {
            return memcmp(&v4, &in6->sin6_addr.s6_addr[12], sizeof(v4)) == 0;
        }
    }
    return 0;
}

static int fence_addr_is_explicitly_allowed(const struct sockaddr *addr, socklen_t addrlen) {
    const char *raw = getenv("SIDECAR_FENCE_ALLOW_ADDRS");
    char *copy;
    char *cursor;
    char *token;
    int allowed = 0;
    if (!raw || !raw[0]) {
        return 0;
    }
    copy = strdup(raw);
    if (!copy) {
        return 0;
    }
    cursor = copy;
    while ((token = strsep(&cursor, ",")) != NULL) {
        char *end;
        while (*token == ' ' || *token == '\t' || *token == '\r' || *token == '\n') {
            token++;
        }
        end = token + strlen(token);
        while (end > token && (end[-1] == ' ' || end[-1] == '\t' ||
                               end[-1] == '\r' || end[-1] == '\n')) {
            *--end = '\0';
        }
        if (fence_addr_matches_token(addr, addrlen, token)) {
            allowed = 1;
            break;
        }
    }
    free(copy);
    return allowed;
}

static int fence_addr_is_apple_apns(const struct sockaddr *addr, socklen_t addrlen) {
    if (!addr) {
        return 0;
    }
    if (addr->sa_family == AF_INET && addrlen >= (socklen_t)sizeof(struct sockaddr_in)) {
        uint32_t host_ip = ntohl(((const struct sockaddr_in *)addr)->sin_addr.s_addr);
        return (host_ip & 0xFF000000U) == 0x11000000U; /* Apple 17.0.0.0/8 */
    }
    if (addr->sa_family == AF_INET6 && addrlen >= (socklen_t)sizeof(struct sockaddr_in6)) {
        const struct in6_addr *a = &((const struct sockaddr_in6 *)addr)->sin6_addr;
        if (IN6_IS_ADDR_V4MAPPED(a) && a->s6_addr[12] == 17) {
            return 1;
        }
        /* Apple official IPv6 APNs ranges: 2620:149::/32 and 2403:300::/32 */
        if (a->s6_addr[0] == 0x26 && a->s6_addr[1] == 0x20 &&
            a->s6_addr[2] == 0x01 && a->s6_addr[3] == 0x49) {
            return 1;
        }
        if (a->s6_addr[0] == 0x24 && a->s6_addr[1] == 0x03 &&
            a->s6_addr[2] == 0x03 && a->s6_addr[3] == 0x00) {
            return 1;
        }
    }
    return 0;
}

static unsigned short fence_addr_port(const struct sockaddr *addr, socklen_t addrlen) {
    if (!addr) {
        return 0;
    }
    if (addr->sa_family == AF_INET && addrlen >= (socklen_t)sizeof(struct sockaddr_in)) {
        return ntohs(((const struct sockaddr_in *)addr)->sin_port);
    }
    if (addr->sa_family == AF_INET6 && addrlen >= (socklen_t)sizeof(struct sockaddr_in6)) {
        return ntohs(((const struct sockaddr_in6 *)addr)->sin6_port);
    }
    return 0;
}

static int fence_wait_fd(int sockfd, short events, int64_t deadline_ms) {
    for (;;) {
        int64_t now = fence_monotonic_ms();
        int64_t rem = deadline_ms - now;
        struct pollfd pfd;
        int rc;
        if (rem <= 0) {
            errno = ETIMEDOUT;
            return -1;
        }
        pfd.fd = sockfd;
        pfd.events = events;
        pfd.revents = 0;
        rc = poll(&pfd, 1, (int)(rem > 60000 ? 60000 : rem));
        if (rc < 0) {
            if (errno == EINTR) {
                continue;
            }
            return -1;
        }
        if (rc == 0) {
            errno = ETIMEDOUT;
            return -1;
        }
        if ((pfd.revents & POLLNVAL) != 0) {
            errno = EBADF;
            return -1;
        }
        if ((pfd.revents & (events | POLLERR | POLLHUP)) != 0) {
            return 0;
        }
    }
}

static int fence_send_all(int sockfd, const char *buf, size_t len, int64_t deadline_ms) {
    size_t sent = 0;
    while (sent < len) {
        ssize_t n;
        if (fence_wait_fd(sockfd, POLLOUT, deadline_ms) != 0) {
            return -1;
        }
        n = send(sockfd, buf + sent, len - sent, MSG_NOSIGNAL);
        if (n < 0) {
            if (errno == EINTR || errno == EAGAIN || errno == EWOULDBLOCK) {
                continue;
            }
            return -1;
        }
        if (n == 0) {
            errno = ECONNRESET;
            return -1;
        }
        sent += (size_t)n;
    }
    return 0;
}

static int fence_recv_http_connect_ok(int sockfd, int64_t deadline_ms) {
    char buf[4096];
    size_t used = 0;
    for (;;) {
        char ch = 0;
        ssize_t n;
        if (fence_wait_fd(sockfd, POLLIN, deadline_ms) != 0) {
            return -1;
        }
        n = recv(sockfd, &ch, 1, 0);
        if (n < 0) {
            if (errno == EINTR || errno == EAGAIN || errno == EWOULDBLOCK) {
                continue;
            }
            return -1;
        }
        if (n == 0) {
            errno = ECONNREFUSED;
            return -1;
        }
        if (used >= sizeof(buf)) {
            errno = ECONNREFUSED;
            return -1;
        }
        buf[used++] = ch;
        if (used >= 4 &&
            buf[used - 4] == '\r' && buf[used - 3] == '\n' &&
            buf[used - 2] == '\r' && buf[used - 1] == '\n') {
            break;
        }
    }
    if (used < 12) {
        errno = ECONNREFUSED;
        return -1;
    }
    if ((memcmp(buf, "HTTP/1.1 200", 12) != 0 && memcmp(buf, "HTTP/1.0 200", 12) != 0) ||
        (buf[12] != ' ' && buf[12] != '\r')) {
        errno = ECONNREFUSED;
        return -1;
    }
    return 0;
}

static int fence_tunnel_apple_5223(
    int (*real_connect_fn)(int, const struct sockaddr *, socklen_t),
    int sockfd,
    const struct sockaddr *addr,
    socklen_t addrlen
) {
    uint16_t v4_port = fence_parse_port_env("SIDECAR_FENCE_TUNNEL_5223_PORT");
    uint16_t v6_port = fence_parse_port_env("SIDECAR_FENCE_TUNNEL_5223_V6_PORT");
    struct sockaddr_storage bridge_ss;
    socklen_t bridge_len = 0;
    char ip_text[INET6_ADDRSTRLEN];
    char target_hostport[INET6_ADDRSTRLEN + 16];
    char req_buf[256];
    int req_len;
    int orig_flags;
    int caller_nonblock = 0;
    int changed_flags = 0;
    int64_t deadline_ms;
    int rc;
    int saved_errno = 0;

    if (v4_port == 0 && v6_port == 0) {
        errno = EACCES;
        return -1;
    }

    memset(&bridge_ss, 0, sizeof(bridge_ss));
    if (addr->sa_family == AF_INET && addrlen >= (socklen_t)sizeof(struct sockaddr_in)) {
        const struct sockaddr_in *in = (const struct sockaddr_in *)addr;
        struct sockaddr_in *dst = (struct sockaddr_in *)&bridge_ss;
        if (v4_port == 0 || !inet_ntop(AF_INET, &in->sin_addr, ip_text, sizeof(ip_text))) {
            errno = EACCES;
            return -1;
        }
        snprintf(target_hostport, sizeof(target_hostport), "%s:5223", ip_text);
        dst->sin_family = AF_INET;
        dst->sin_port = htons(v4_port);
        dst->sin_addr.s_addr = htonl(INADDR_LOOPBACK);
        bridge_len = (socklen_t)sizeof(struct sockaddr_in);
    } else if (addr->sa_family == AF_INET6 && addrlen >= (socklen_t)sizeof(struct sockaddr_in6)) {
        const struct sockaddr_in6 *in6 = (const struct sockaddr_in6 *)addr;
        struct sockaddr_in6 *dst6 = (struct sockaddr_in6 *)&bridge_ss;
        if (IN6_IS_ADDR_V4MAPPED(&in6->sin6_addr)) {
            struct in_addr v4;
            int v6only = 0;
            socklen_t optlen = sizeof(v6only);
            memcpy(&v4, &in6->sin6_addr.s6_addr[12], sizeof(v4));
            if (!inet_ntop(AF_INET, &v4, ip_text, sizeof(ip_text))) {
                errno = EACCES;
                return -1;
            }
            snprintf(target_hostport, sizeof(target_hostport), "%s:5223", ip_text);
            if (getsockopt(sockfd, IPPROTO_IPV6, IPV6_V6ONLY, &v6only, &optlen) != 0) {
                v6only = 1;
            }
            dst6->sin6_family = AF_INET6;
            if (!v6only && v4_port != 0) {
                dst6->sin6_port = htons(v4_port);
                dst6->sin6_addr.s6_addr[10] = 0xff;
                dst6->sin6_addr.s6_addr[11] = 0xff;
                dst6->sin6_addr.s6_addr[12] = 127;
                dst6->sin6_addr.s6_addr[13] = 0;
                dst6->sin6_addr.s6_addr[14] = 0;
                dst6->sin6_addr.s6_addr[15] = 1;
            } else if (v6_port != 0) {
                dst6->sin6_port = htons(v6_port);
                dst6->sin6_addr = in6addr_loopback;
            } else {
                errno = EACCES;
                return -1;
            }
            bridge_len = (socklen_t)sizeof(struct sockaddr_in6);
        } else {
            if (v6_port == 0 || !inet_ntop(AF_INET6, &in6->sin6_addr, ip_text, sizeof(ip_text))) {
                errno = EACCES;
                return -1;
            }
            snprintf(target_hostport, sizeof(target_hostport), "[%s]:5223", ip_text);
            dst6->sin6_family = AF_INET6;
            dst6->sin6_port = htons(v6_port);
            dst6->sin6_addr = in6addr_loopback;
            bridge_len = (socklen_t)sizeof(struct sockaddr_in6);
        }
    } else {
        errno = EACCES;
        return -1;
    }

    orig_flags = fcntl(sockfd, F_GETFL, 0);
    if (orig_flags < 0) {
        return -1;
    }
    caller_nonblock = (orig_flags & O_NONBLOCK) != 0;

    req_len = snprintf(
        req_buf,
        sizeof(req_buf),
        "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Connection: keep-alive\r\n%s\r\n",
        target_hostport,
        target_hostport,
        caller_nonblock ? "X-Sidecar-Fence-Nonblock: 1\r\n" : ""
    );
    if (req_len <= 0 || (size_t)req_len >= sizeof(req_buf)) {
        errno = EINVAL;
        return -1;
    }

    if (!caller_nonblock) {
        if (fcntl(sockfd, F_SETFL, orig_flags | O_NONBLOCK) != 0) {
            return -1;
        }
        changed_flags = 1;
    }

    deadline_ms = fence_monotonic_ms() + fence_tunnel_timeout_ms(caller_nonblock);
    rc = real_connect_fn(sockfd, (const struct sockaddr *)&bridge_ss, bridge_len);
    if (rc != 0) {
        if (errno == EINPROGRESS || errno == EINTR) {
            int so_err = 0;
            socklen_t so_len = sizeof(so_err);
            if (fence_wait_fd(sockfd, POLLOUT, deadline_ms) != 0) {
                saved_errno = errno;
                goto fail;
            }
            if (getsockopt(sockfd, SOL_SOCKET, SO_ERROR, &so_err, &so_len) != 0) {
                saved_errno = errno;
                goto fail;
            }
            if (so_err != 0) {
                saved_errno = so_err;
                goto fail;
            }
        } else {
            saved_errno = errno;
            goto fail;
        }
    }

    if (fence_send_all(sockfd, req_buf, (size_t)req_len, deadline_ms) != 0) {
        saved_errno = errno;
        goto fail;
    }
    if (fence_recv_http_connect_ok(sockfd, deadline_ms) != 0) {
        saved_errno = errno;
        goto fail;
    }

    if (changed_flags) {
        (void)fcntl(sockfd, F_SETFL, orig_flags);
    }
    return 0;

fail:
    (void)shutdown(sockfd, SHUT_RDWR);
    if (changed_flags) {
        (void)fcntl(sockfd, F_SETFL, orig_flags);
    }
    errno = saved_errno ? saved_errno : ECONNREFUSED;
    return -1;
}

static int fence_should_block(const struct sockaddr *addr, socklen_t addrlen) {
    unsigned short port = fence_addr_port(addr, addrlen);
    if (!addr || port == 0) {
        return 0;
    }
    /* Direct port 5223 is always blocked; Apple APNs TCP 5223 is only permitted via
       the loopback HTTP CONNECT proxy tunnel handled in fence_do_connect(). */
    if (port == 5223) {
        return 1;
    }
    return fence_block_non_loopback_enabled() && !fence_addr_is_loopback(addr, addrlen) &&
        !fence_addr_is_explicitly_allowed(addr, addrlen);
}

static int fence_check_destination(const struct sockaddr *addr, socklen_t addrlen) {
    if (fence_should_block(addr, addrlen)) {
        errno = EACCES;
        return -1;
    }
    return 0;
}

static int fence_do_connect(
    int (*real_connect_fn)(int, const struct sockaddr *, socklen_t),
    int sockfd,
    const struct sockaddr *addr,
    socklen_t addrlen
) {
    if (addr && fence_addr_port(addr, addrlen) == 5223 && fence_addr_is_apple_apns(addr, addrlen)) {
        int sock_type = 0;
        socklen_t optlen = sizeof(sock_type);
        if (getsockopt(sockfd, SOL_SOCKET, SO_TYPE, &sock_type, &optlen) == 0 &&
            sock_type == SOCK_STREAM) {
            return fence_tunnel_apple_5223(real_connect_fn, sockfd, addr, addrlen);
        }
    }
    if (fence_check_destination(addr, addrlen) != 0) {
        return -1;
    }
    return real_connect_fn(sockfd, addr, addrlen);
}

int connect(int sockfd, const struct sockaddr *addr, socklen_t addrlen) {
    static int (*real_connect)(int, const struct sockaddr *, socklen_t) = NULL;
    if (!real_connect) {
        real_connect = dlsym(RTLD_NEXT, "connect");
    }
    if (!real_connect) {
        errno = ENOSYS;
        return -1;
    }
    return fence_do_connect(real_connect, sockfd, addr, addrlen);
}

int connect64(int sockfd, const struct sockaddr *addr, socklen_t addrlen) {
    static int (*real_connect64)(int, const struct sockaddr *, socklen_t) = NULL;
    if (!real_connect64) {
        real_connect64 = dlsym(RTLD_NEXT, "connect64");
    }
    if (real_connect64) {
        return fence_do_connect(real_connect64, sockfd, addr, addrlen);
    }
    return connect(sockfd, addr, addrlen);
}

ssize_t sendto(int sockfd, const void *buf, size_t len, int flags,
               const struct sockaddr *dest_addr, socklen_t addrlen) {
    static ssize_t (*real_sendto)(int, const void *, size_t, int,
                                  const struct sockaddr *, socklen_t) = NULL;
    if (!real_sendto) {
        real_sendto = dlsym(RTLD_NEXT, "sendto");
    }
    if (!real_sendto) {
        errno = ENOSYS;
        return -1;
    }
    if (fence_check_destination(dest_addr, addrlen) != 0) {
        return -1;
    }
    return real_sendto(sockfd, buf, len, flags, dest_addr, addrlen);
}

ssize_t sendmsg(int sockfd, const struct msghdr *msg, int flags) {
    static ssize_t (*real_sendmsg)(int, const struct msghdr *, int) = NULL;
    if (!real_sendmsg) {
        real_sendmsg = dlsym(RTLD_NEXT, "sendmsg");
    }
    if (!real_sendmsg) {
        errno = ENOSYS;
        return -1;
    }
    if (msg && msg->msg_name && fence_check_destination(
            (const struct sockaddr *)msg->msg_name, (socklen_t)msg->msg_namelen) != 0) {
        return -1;
    }
    return real_sendmsg(sockfd, msg, flags);
}

int sendmmsg(int sockfd, struct mmsghdr *msgvec, unsigned int vlen, int flags) {
    static int (*real_sendmmsg)(int, struct mmsghdr *, unsigned int, int) = NULL;
    unsigned int i;
    if (!real_sendmmsg) {
        real_sendmmsg = dlsym(RTLD_NEXT, "sendmmsg");
    }
    if (!real_sendmmsg) {
        errno = ENOSYS;
        return -1;
    }
    for (i = 0; msgvec && i < vlen; i++) {
        if (msgvec[i].msg_hdr.msg_name && fence_check_destination(
                (const struct sockaddr *)msgvec[i].msg_hdr.msg_name,
                (socklen_t)msgvec[i].msg_hdr.msg_namelen) != 0) {
            return -1;
        }
    }
    return real_sendmmsg(sockfd, msgvec, vlen, flags);
}
