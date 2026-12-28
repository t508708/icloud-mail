ARG DOCKER_HUB_MIRROR=docker.io

FROM ${DOCKER_HUB_MIRROR}/library/postgres:17-alpine AS postgres-runtime

ARG ALPINE_MIRROR=dl-cdn.alpinelinux.org
RUN sed -i "s#dl-cdn.alpinelinux.org#${ALPINE_MIRROR}#g" /etc/apk/repositories \
    && apk add --no-cache util-linux

COPY docker/postgres-entrypoint.sh /usr/local/bin/icloud-api-postgres-entrypoint
COPY --chmod=755 docker/postgres-restore-stream.sh /usr/local/bin/icloud-api-postgres-restore-stream
COPY docker/postgres-persist-credentials.sh /docker-entrypoint-initdb.d/001-icloud-api-persist-credentials.sh
COPY LICENSE NOTICE.md /usr/share/licenses/icloud-mail/
RUN sed -i 's/\r$//' \
        /usr/local/bin/icloud-api-postgres-entrypoint \
        /usr/local/bin/icloud-api-postgres-restore-stream \
        /docker-entrypoint-initdb.d/001-icloud-api-persist-credentials.sh \
    && chmod 755 \
        /usr/local/bin/icloud-api-postgres-entrypoint \
        /usr/local/bin/icloud-api-postgres-restore-stream \
        /docker-entrypoint-initdb.d/001-icloud-api-persist-credentials.sh

ENTRYPOINT ["/usr/local/bin/icloud-api-postgres-entrypoint"]
CMD ["postgres"]

FROM --platform=$BUILDPLATFORM ${DOCKER_HUB_MIRROR}/library/node:22-alpine AS web-builder

ARG NPM_REGISTRY=https://registry.npmjs.org

WORKDIR /src/web

COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund --fetch-retries=5 --fetch-retry-mintimeout=2000 --registry="${NPM_REGISTRY}" \
    && node -e "import('rolldown').catch((err) => { console.error(err); process.exit(1); })"

COPY web/ ./
ARG WEB_BUILD_MAX_OLD_SPACE_SIZE=1024
RUN NODE_OPTIONS=--max-old-space-size=${WEB_BUILD_MAX_OLD_SPACE_SIZE} npm run build
COPY scripts/collect-npm-notices.mjs /tmp/collect-npm-notices.mjs
RUN node /tmp/collect-npm-notices.mjs /out/licenses/npm

FROM --platform=$BUILDPLATFORM ${DOCKER_HUB_MIRROR}/library/golang:1.26-alpine AS go-builder

ARG TARGETOS
ARG TARGETARCH
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY} \
    GOTOOLCHAIN=local

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY scripts/collect-go-notices.sh ./scripts/collect-go-notices.sh
COPY LICENSE NOTICE.md VERSION ./
ARG BUILD_VERSION=""
ARG BUILD_COMMIT=""
ARG BUILD_TIME=""
ARG BUILD_MODE="docker"
RUN pkg=icloud-api/internal/systemupdate \
    && version="${BUILD_VERSION:-$(tr -d '[:space:]' < VERSION)}" \
    && printf '%s\n' "$version" | grep -Eq '^v?[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.+-]+)?$' \
    && { [ -z "$BUILD_COMMIT" ] || printf '%s\n' "$BUILD_COMMIT" | grep -Eq '^[0-9a-fA-F]{7,64}$'; } \
    && built="${BUILD_TIME:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}" \
    && target_os="${TARGETOS:-linux}" \
    && target_arch="${TARGETARCH:-$(go env GOARCH)}" \
    && GOMAXPROCS=2 GOMEMLIMIT=512MiB CGO_ENABLED=0 GOOS="$target_os" GOARCH="$target_arch" go build -p 1 \
    -trimpath \
    -ldflags="-s -w -X $pkg.Version=$version -X $pkg.Commit=$BUILD_COMMIT -X $pkg.BuildTime=$built -X $pkg.BuildMode=$BUILD_MODE" \
    -o /out/icloud-api \
    ./cmd/icloud-api
RUN target_os="${TARGETOS:-linux}" \
    && target_arch="${TARGETARCH:-$(go env GOARCH)}" \
    && GOMAXPROCS=2 GOMEMLIMIT=512MiB CGO_ENABLED=0 GOOS="$target_os" GOARCH="$target_arch" sh scripts/collect-go-notices.sh /out/licenses/go

FROM ${DOCKER_HUB_MIRROR}/library/alpine:3.22 AS runtime

ARG ALPINE_MIRROR=dl-cdn.alpinelinux.org
RUN sed -i "s#dl-cdn.alpinelinux.org#${ALPINE_MIRROR}#g" /etc/apk/repositories \
    && apk add --no-cache ca-certificates tzdata util-linux \
    && addgroup -S -g 10001 app \
    && adduser -S -D -H -u 10001 -G app app \
    && mkdir -p /app/data /app/keys /app/mail-archive \
    && chmod 755 /app \
    && chmod 700 /app/data /app/keys /app/mail-archive \
    && chown app:app /app/data /app/keys /app/mail-archive

WORKDIR /app

# Program files stay root-owned: the unprivileged runtime user can read and
# execute them but cannot replace the binary or the entrypoint scripts. Only
# the three state directories above are writable by it.
COPY --from=go-builder --chmod=755 /out/icloud-api /app/icloud-api
COPY --from=web-builder /src/web/dist/ /app/web/
COPY --from=go-builder /out/licenses/go/ /usr/share/licenses/icloud-mail/go/
COPY --from=web-builder /out/licenses/npm/ /usr/share/licenses/icloud-mail/npm/
COPY LICENSE NOTICE.md /usr/share/licenses/icloud-mail/
COPY CHANGELOG.md VERSION /app/
COPY docker/icloud-api-entrypoint.sh /usr/local/bin/icloud-api-entrypoint
COPY docker/keys-maintenance.sh /usr/local/bin/icloud-api-keys-maintenance
RUN sed -i 's/\r$//' \
        /usr/local/bin/icloud-api-entrypoint \
        /usr/local/bin/icloud-api-keys-maintenance \
    && chown root:root \
        /usr/local/bin/icloud-api-entrypoint \
        /usr/local/bin/icloud-api-keys-maintenance \
    && chmod 755 \
        /usr/local/bin/icloud-api-entrypoint \
        /usr/local/bin/icloud-api-keys-maintenance

ENV ICLOUD_API_WEB_ROOT=/app/web

USER app

EXPOSE 8080 1993

ENTRYPOINT ["/usr/local/bin/icloud-api-entrypoint"]
