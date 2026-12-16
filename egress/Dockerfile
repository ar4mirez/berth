# berth-egress: the package mirror (docs/guides/mirror.md), one static program in an empty image.
# The build context is this repo's go.mod, go.sum, cmd/berth-egress and internal/mirror: berth
# writes them to <state>/berth/egress for a local build (internal/assets), and the release workflow
# builds that same folder.
FROM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd/berth-egress ./cmd/berth-egress
COPY internal/mirror ./internal/mirror
RUN CGO_ENABLED=0 GOTOOLCHAIN=local GOFLAGS=-mod=readonly go build -trimpath -ldflags="-s -w" -o /out/berth-egress ./cmd/berth-egress \
    && mkdir /out/cache

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/berth-egress /berth-egress
# Owned by the mirror's user: a named volume first mounted here takes the folder's owner.
COPY --from=build --chown=65532:65532 /out/cache /cache
USER 65532:65532
ENTRYPOINT ["/berth-egress"]
CMD ["mirror"]
