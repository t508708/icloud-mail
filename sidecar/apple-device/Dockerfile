FROM golang:1.26-bookworm AS sap-builder

WORKDIR /src
COPY sap-helper/go.mod sap-helper/go.sum ./
RUN go mod download
COPY sap-helper/ ./
RUN GOPROXY=off GOSUMDB=off CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
        go build -trimpath -ldflags="-s -w" -o /build/sap-signer . \
    && GOPROXY=off GOSUMDB=off CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
        go build -trimpath -ldflags="-s -w" -o /build/nac-signer ./cmd/nac-signer

FROM debian:bookworm-slim AS fence-builder

RUN apt-get update && apt-get install -y --no-install-recommends gcc libc6-dev \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /build
COPY fence.c ./
COPY sap-cache/ /build/sap-cache/
RUN gcc -shared -fPIC -O2 -o /build/libfence.so /build/fence.c -ldl -lpthread \
    && chmod 0755 /build/libfence.so \
    && chmod -R u+rwX,go+rX /build/sap-cache \
    && find /build/sap-cache -name 'libunicorn.so*' -exec chmod 0755 {} +

FROM debian:bookworm-slim

RUN apt-get update && apt-get install -y --no-install-recommends \
        ca-certificates \
        tzdata \
        python3 \
        python3-cryptography \
        zlib1g \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd -r -g 10002 sidecar \
    && useradd -r -u 10002 -g sidecar -M -s /usr/sbin/nologin sidecar \
    && mkdir -p /app /app/sap-cache /data/profiles /usr/share/licenses/icloud-mail/sidecar \
    && chmod 0755 /usr/share/licenses/icloud-mail /usr/share/licenses/icloud-mail/sidecar \
    && chown -R sidecar:sidecar /app /data

WORKDIR /app
COPY --chmod=0755 --from=fence-builder /build/libfence.so /app/libfence.so
COPY --chmod=0755 --from=sap-builder /build/sap-signer /app/sap-signer
COPY --chmod=0755 --from=sap-builder /build/nac-signer /app/nac-signer
COPY --chmod=0644 common_proc.py bridge.py worker_provision.py worker_adi.py store_http.py store_sap.py server.py /app/
COPY --chmod=0755 librust_lib_bluebubbles.so /app/librust_lib_bluebubbles.so
COPY --from=fence-builder --chown=sidecar:sidecar /build/sap-cache/ /app/sap-cache/
COPY --chmod=0644 THIRD_PARTY_NOTICES.md /usr/share/licenses/icloud-mail/sidecar/THIRD_PARTY_NOTICES.md

ARG SIDECAR_LIBRARY_SHA256=""
ARG SIDECAR_UNICORN_LIBRARY_PATH=""
ARG SIDECAR_NAC_MODE="pure"

ENV SIDECAR_LISTEN_ADDR=0.0.0.0:7979 \
    SIDECAR_DATA_DIR=/data/profiles \
    SIDECAR_LIBRARY_PATH=/app/librust_lib_bluebubbles.so \
    SIDECAR_LIBRARY_SHA256=${SIDECAR_LIBRARY_SHA256} \
    SIDECAR_UNICORN_LIBRARY_PATH=${SIDECAR_UNICORN_LIBRARY_PATH} \
    SIDECAR_FENCE_PATH=/app/libfence.so \
    SIDECAR_SAP_SIGNER_PATH=/app/sap-signer \
    SIDECAR_NAC_HELPER_BIN=/app/nac-signer \
    SIDECAR_NAC_MODE=${SIDECAR_NAC_MODE} \
    XDG_CACHE_HOME=/app/sap-cache \
    SIDECAR_SAP_MAX_WORKERS=4 \
    SIDECAR_SAP_MAX_SIGNERS_PER_WORKER=8 \
    SIDECAR_MAX_ADI_WORKERS=8 \
    SIDECAR_MAX_PROVISION_CONCURRENCY=2 \
    SIDECAR_IDLE_TTL_SECONDS=900

USER sidecar
EXPOSE 7979

HEALTHCHECK --interval=15s --timeout=5s --retries=3 --start-period=5s \
    CMD python3 -c "import urllib.request; urllib.request.urlopen('http://127.0.0.1:7979/healthz', timeout=3)"

CMD ["python3", "/app/server.py"]
