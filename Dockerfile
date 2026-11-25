# leftoff server image (SPEC.md §3c), published as ghcr.io/arminmacx/leftoff-server.
# Built from source for each platform by cross-compiling; the result holds
# only the static leftoff program (no shell, no system files).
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
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/leftoff ./cmd/leftoff \
 && mkdir -p /out/data

FROM scratch
COPY --from=build /out/leftoff /leftoff
# An empty data folder owned by the leftoff user, so a new volume starts with that owner.
COPY --from=build --chown=65532:65532 /out/data /data
ENV LEFTOFF_DATA_DIR=/data
USER 65532:65532
EXPOSE 47475
HEALTHCHECK --interval=30s --timeout=6s --start-period=20s --retries=3 CMD ["/leftoff", "server", "health"]
ENTRYPOINT ["/leftoff"]
CMD ["serve", "-server"]
