# leftoff server image (SPEC.md §3c), published as ghcr.io/arminmacx/leftoff-server.
# Built from source for each platform by cross-compiling, on a small Alpine
# base so Docker web interfaces can open a terminal in the container.
FROM --platform=$BUILDPLATFORM golang:1.27.4 AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY web ./web
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/leftoff ./cmd/leftoff

FROM alpine:3.24.4
# The leftoff user runs the server; /data (the volume) starts owned by it.
RUN addgroup -S -g 65532 leftoff \
 && adduser -S -D -H -u 65532 -G leftoff -s /bin/sh leftoff \
 && mkdir /data && chown leftoff:leftoff /data
COPY --from=build /out/leftoff /usr/local/bin/leftoff
RUN ln -s /usr/local/bin/leftoff /leftoff
ENV LEFTOFF_DATA_DIR=/data
USER leftoff
EXPOSE 47475
HEALTHCHECK --interval=30s --timeout=6s --start-period=20s --retries=3 CMD ["leftoff", "server", "health"]
ENTRYPOINT ["leftoff"]
CMD ["serve", "-server"]
