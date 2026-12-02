# Stage 1: 纯 Go 静态编译（零 CGO，原生支持 linux/amd64 与 linux/arm64）
ARG GO_IMAGE=golang:1.25-alpine
FROM ${GO_IMAGE} AS builder

ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
ARG VERSION=0.0.1
RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/zblog ./cmd/zblog

# Stage 2: 仅抽取 cwebp 及其最小动态库、CA 根证书与时区数据（剔除 shell、apk 与冗余工具）
FROM alpine:3.20 AS runtime-deps

RUN apk add --no-cache ca-certificates tzdata libwebp-tools \
    && mkdir -p /rootfs/usr/bin /rootfs/usr/local/bin /rootfs/etc/ssl/certs \
                /rootfs/usr/share /rootfs/tmp \
                /rootfs/data/.tmp/uploads /rootfs/data/db /rootfs/data/config \
                /rootfs/data/uploads /rootfs/data/www/releases /rootfs/data/www/.tmp \
    && cp /usr/bin/cwebp /rootfs/usr/bin/cwebp \
    && ldd /usr/bin/cwebp | awk '/=>/ {print $3} /^\t\// {print $1}' | sort -u | while read -r lib; do \
           [ -n "$lib" ] && mkdir -p "/rootfs$(dirname "$lib")" && cp -L "$lib" "/rootfs$lib"; \
       done \
    && cp /etc/ssl/certs/ca-certificates.crt /rootfs/etc/ssl/certs/ca-certificates.crt \
    && cp -a /usr/share/zoneinfo /rootfs/usr/share/zoneinfo \
    && printf 'zblog:x:10001:10001:zblog:/nonexistent:/sbin/nologin\n' > /rootfs/etc/passwd \
    && printf 'zblog:x:10001:\n' > /rootfs/etc/group \
    && chown -R 10001:10001 /rootfs/data \
    && chmod 1777 /rootfs/tmp

# Stage 3: Distroless 级 scratch 极简非 root 运行时（无 shell / apk，镜像体积 <= 30 MB）
FROM scratch

COPY --from=runtime-deps /rootfs /
COPY --from=builder /out/zblog /usr/local/bin/zblog

ENV TZ=Asia/Shanghai \
    ZBLOG_ADDR=:8080 \
    ZBLOG_DATA_DIR=/data \
    GOMEMLIMIT=96MiB \
    GOGC=50

USER 10001:10001
EXPOSE 8080
VOLUME ["/data"]

HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --retries=3 \
    CMD ["/usr/local/bin/zblog", "healthcheck"]

ENTRYPOINT ["/usr/local/bin/zblog"]
CMD ["serve"]
