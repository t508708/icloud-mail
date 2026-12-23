#define _GNU_SOURCE
#include <stddef.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include <strings.h>
#include <dlfcn.h>
#include <errno.h>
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

static int fence_should_block(const int sockfd, const struct sockaddr *addr, socklen_t addrlen) {
    unsigned short port;
    if (!addr) {
        return 0;
    }
    if (addr->sa_family == AF_INET && addrlen >= (socklen_t)sizeof(struct sockaddr_in)) {
        port = ntohs(((const struct sockaddr_in *)addr)->sin_port);
    } else if (addr->sa_family == AF_INET6 && addrlen >= (socklen_t)sizeof(struct sockaddr_in6)) {
        port = ntohs(((const struct sockaddr_in6 *)addr)->sin6_port);
    } else {
        return 0;
    }
    if (port == 5223) {
        const char *allow = getenv("SIDECAR_FENCE_ALLOW_5223");
        if (!allow || !(strcmp(allow, "1") == 0 || strcasecmp(allow, "true") == 0 ||
                        strcasecmp(allow, "yes") == 0)) {
            return 1;
        }
    }
    (void)sockfd;
    return fence_block_non_loopback_enabled() && !fence_addr_is_loopback(addr, addrlen) &&
        !fence_addr_is_explicitly_allowed(addr, addrlen);
}

static int fence_check_destination(int sockfd, const struct sockaddr *addr, socklen_t addrlen) {
    if (fence_should_block(sockfd, addr, addrlen)) {
        errno = EACCES;
        return -1;
    }
    return 0;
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
    if (fence_check_destination(sockfd, addr, addrlen) != 0) {
        return -1;
    }
    return real_connect(sockfd, addr, addrlen);
}

int connect64(int sockfd, const struct sockaddr *addr, socklen_t addrlen) {
    static int (*real_connect64)(int, const struct sockaddr *, socklen_t) = NULL;
    if (!real_connect64) {
        real_connect64 = dlsym(RTLD_NEXT, "connect64");
    }
    if (fence_check_destination(sockfd, addr, addrlen) != 0) {
        return -1;
    }
    if (real_connect64) {
        return real_connect64(sockfd, addr, addrlen);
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
    if (fence_check_destination(sockfd, dest_addr, addrlen) != 0) {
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
            sockfd, (const struct sockaddr *)msg->msg_name, (socklen_t)msg->msg_namelen) != 0) {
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
                sockfd,
                (const struct sockaddr *)msgvec[i].msg_hdr.msg_name,
                (socklen_t)msgvec[i].msg_hdr.msg_namelen) != 0) {
            return -1;
        }
    }
    return real_sendmmsg(sockfd, msgvec, vlen, flags);
}
