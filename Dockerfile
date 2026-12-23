# Build stage (shared)
FROM golang:1.27-alpine@sha256:373193bcdbf03ded14f4fce730caddd5fd877bebf719d7829c50a75589e45c8d AS builder

WORKDIR /app

COPY go.mod go.sum ./

RUN go mod download

COPY . .

# Downgrade protobuf's global-registry conflict policy from panic to ignore.
#
# The Pocket Sign generated package
# (buf.build/gen/go/pocketsign/apis/.../pocketsign/shared/options/v1) and the
# Zitadel Go SDK (github.com/zitadel/zitadel-go/v3/.../protoc/v2) BOTH register a
# custom extension at field number 50001 on google.protobuf.MethodOptions — a
# vendor-range collision neither side owns. Any binary that links both (every
# server/consumer/job here goes through the shared DI) otherwise panics at
# package-init before main() runs. These are server-side annotation options that
# neither SDK nor our code reflects on at runtime, so the collision is harmless
# (note: lookups by number resolve to the LAST registration, not the first).
#
# `ignore` rather than `warn`: both accept the collision identically, but `warn`
# prints plain text to stderr during init, which GKE ingests as severity=ERROR
# and trips the per-workload ERROR-log alerts on every start.
#
# protobuf reads this env var during its own init, so it MUST be a process env
# (it cannot be set from main()) — hence the `ENV` on every runtime stage below.
# The k8s ConfigMaps in cloud-provisioning set the same value and take
# precedence over this `ENV`; keep the two in sync.
# See https://protobuf.dev/reference/go/faq#namespace-conflict

# --- Static binaries (every target that does not link libvips) ---
# One `go build` for all the CGO-free binaries: the packages they share
# (internal/..., the generated SDKs, every dependency) compile once instead of
# once per image, and Bake builds this stage once for all their targets. With
# several main packages and a directory `-o`, go build writes each binary as
# /out/<last path element>. No main package carries a default.pgo, so
# `-pgo=auto` changes nothing today; it stays so a profile can be dropped in.
FROM builder AS build-static
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
    -ldflags='-w -s' \
    -pgo=auto \
    -o /out/ \
    ./cmd/api \
    ./cmd/consumer \
    ./cmd/identity \
    ./cmd/worker \
    ./cmd/job/concert-discovery \
    ./cmd/job/artist-image-sync \
    ./cmd/job/official-site-refresh \
    ./cmd/job/artist-refresh \
    ./cmd/job/sales-phase-discovery \
    ./cmd/job/sales-reminders \
    ./cmd/job/venue-coordinates-refresh \
    ./cmd/job/musicbrainz-import

# --- Server target ---
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS server
ENV GOLANG_PROTOBUF_REGISTRATION_CONFLICT=ignore
COPY --from=build-static /out/api /main
EXPOSE 8080
ENTRYPOINT ["/main"]

# --- Job target ---
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS concert-discovery
ENV GOLANG_PROTOBUF_REGISTRATION_CONFLICT=ignore
COPY --from=build-static /out/concert-discovery /concert-discovery
ENTRYPOINT ["/concert-discovery"]

# --- Artist Image Sync Job target ---
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS artist-image-sync
ENV GOLANG_PROTOBUF_REGISTRATION_CONFLICT=ignore
COPY --from=build-static /out/artist-image-sync /artist-image-sync
ENTRYPOINT ["/artist-image-sync"]

# --- Official Site Refresh Job target ---
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS official-site-refresh
ENV GOLANG_PROTOBUF_REGISTRATION_CONFLICT=ignore
COPY --from=build-static /out/official-site-refresh /official-site-refresh
ENTRYPOINT ["/official-site-refresh"]

# --- Venue Coordinates Refresh Job target ---
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS venue-coordinates-refresh
ENV GOLANG_PROTOBUF_REGISTRATION_CONFLICT=ignore
COPY --from=build-static /out/venue-coordinates-refresh /venue-coordinates-refresh
ENTRYPOINT ["/venue-coordinates-refresh"]

# --- Artist Refresh Job target ---
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS artist-refresh
ENV GOLANG_PROTOBUF_REGISTRATION_CONFLICT=ignore
COPY --from=build-static /out/artist-refresh /artist-refresh
ENTRYPOINT ["/artist-refresh"]

# --- Sales Phase Discovery Job target ---
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS sales-phase-discovery
ENV GOLANG_PROTOBUF_REGISTRATION_CONFLICT=ignore
COPY --from=build-static /out/sales-phase-discovery /sales-phase-discovery
ENTRYPOINT ["/sales-phase-discovery"]

# --- MusicBrainz Import Job target ---
# Streams the MusicBrainz core dump (about 8 GB) into the catalog copy: no
# file is written to disk.
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS musicbrainz-import
ENV GOLANG_PROTOBUF_REGISTRATION_CONFLICT=ignore
COPY --from=build-static /out/musicbrainz-import /musicbrainz-import
ENTRYPOINT ["/musicbrainz-import"]

# --- Sales Reminders Job target ---
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS sales-reminders
ENV GOLANG_PROTOBUF_REGISTRATION_CONFLICT=ignore
COPY --from=build-static /out/sales-reminders /sales-reminders
ENTRYPOINT ["/sales-reminders"]

# --- Consumer target ---
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS consumer
ENV GOLANG_PROTOBUF_REGISTRATION_CONFLICT=ignore
COPY --from=build-static /out/consumer /consumer
ENTRYPOINT ["/consumer"]

# --- Identity service target ---
# The only image that holds identity-provider credentials; it has no database.
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS identity
ENV GOLANG_PROTOBUF_REGISTRATION_CONFLICT=ignore
COPY --from=build-static /out/identity /identity
ENTRYPOINT ["/identity"]

# --- Workflow worker target ---
# The only process that runs durable workflows. An admin also runs
# `/worker workflow ...` in its Pod (cloud-provisioning runbook
# workflow-needs-admin.md).
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS worker
ENV GOLANG_PROTOBUF_REGISTRATION_CONFLICT=ignore
COPY --from=build-static /out/worker /worker
ENTRYPOINT ["/worker"]

# --- Series Image Consumer target (libvips / CGO) ---
# Unlike every other target, the series-image-consumer links libvips (a C library),
# so it builds with CGO enabled and the `vips` build tag, and it runs on a base
# that ships the libvips shared objects — distroless/static (no libc/libvips)
# cannot run it. The build- and run-time Alpine releases MUST provide the same
# libvips major so the soname matches; keep both pinned to the same Alpine as
# the golang builder image.
FROM builder AS vips-builder
RUN apk add --no-cache vips-dev gcc musl-dev pkgconfig

FROM vips-builder AS build-series-image-consumer
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build \
    -tags vips \
    -ldflags='-w -s' \
    -o /out ./cmd/consumer/series-image-consumer

FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf AS series-image-consumer
RUN apk add --no-cache vips ca-certificates \
    && addgroup -S nonroot && adduser -S -G nonroot nonroot
USER nonroot:nonroot
ENV GOLANG_PROTOBUF_REGISTRATION_CONFLICT=ignore
COPY --from=build-series-image-consumer /out /series-image-consumer
ENTRYPOINT ["/series-image-consumer"]

# --- Series Image Processor target (libvips / CGO) ---
# The only process that decodes an image a person uploaded. It links libvips
# like the series-image-consumer, so it builds from the same vips-builder and
# runs on the same Alpine release.
FROM vips-builder AS build-series-image-processor
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build \
    -tags vips \
    -ldflags='-w -s' \
    -o /out ./cmd/series-image-processor

FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf AS series-image-processor
RUN apk add --no-cache vips ca-certificates \
    && addgroup -S nonroot && adduser -S -G nonroot nonroot
USER nonroot:nonroot
ENV GOLANG_PROTOBUF_REGISTRATION_CONFLICT=ignore
COPY --from=build-series-image-processor /out /series-image-processor
ENTRYPOINT ["/series-image-processor"]

# --- Artist Hero Mirror Job target (libvips / CGO) ---
# The daily job that copies each artist's background image into the served
# bucket links libvips like the series-image-consumer, so it builds from the
# same vips-builder and runs on the same Alpine release (the libvips major, and
# so the soname, must match between the two).
FROM vips-builder AS build-artist-hero-mirror
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build \
    -tags vips \
    -ldflags='-w -s' \
    -o /out ./cmd/job/artist-hero-mirror

FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf AS artist-hero-mirror
RUN apk add --no-cache vips ca-certificates \
    && addgroup -S nonroot && adduser -S -G nonroot nonroot
USER nonroot:nonroot
ENV GOLANG_PROTOBUF_REGISTRATION_CONFLICT=ignore
COPY --from=build-artist-hero-mirror /out /artist-hero-mirror
ENTRYPOINT ["/artist-hero-mirror"]

# --- Series Image Consumer test target (libvips / CGO) ---
# CI runs `go vet`/`go test` for the vips-tagged series-image processing code
# (internal/adapter/event/*_vips*.go, and the running series image process in
# cmd/series-image-processor) through THIS stage rather than on a
# bare GitHub-hosted runner, so the tests exercise the exact same libvips
# build (same builder base image + same `apk add vips-dev ...` line) that
# ships in the series-image-consumer, series-image-processor and
# artist-hero-mirror runtime images
# (the stage also tests the hero renderer). Building from
# vips-builder, the stage build-series-image-consumer also starts from, shares
# the installed vips-dev/gcc/musl-dev/pkgconfig layer without running the
# production `go build`, which the tests do not use (it took 84 s of a 331 s
# job: its cache mount is not visible to this stage's RUN).
# `docker build --target test-series-image-consumer` fails the build (and so the
# CI job) if either command exits non-zero.
FROM vips-builder AS test-series-image-consumer
ENV GOLANG_PROTOBUF_REGISTRATION_CONFLICT=ignore
RUN CGO_ENABLED=1 go vet -tags vips ./internal/adapter/event/... ./cmd/series-image-processor/... \
    && CGO_ENABLED=1 go test -tags vips -v ./internal/adapter/event/... ./cmd/series-image-processor/...
