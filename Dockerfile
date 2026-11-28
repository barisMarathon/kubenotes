# Stage 1: Generate Templ templates & cross-compile static Go binary (fast native multi-arch)
FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS builder

WORKDIR /src

RUN apk add --no-cache ca-certificates
ARG TEMPL_VERSION=v0.3.857
RUN go install github.com/a-h/templ/cmd/templ@${TEMPL_VERSION}

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/

ARG TARGETOS=linux
ARG TARGETARCH
RUN templ generate && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w" -o /out/kubenotes ./cmd/kubenotes

# Stage 2: Minimal non-root runtime image
FROM alpine:3.21

LABEL org.opencontainers.image.source="https://github.com/barisMarathon/kubenotes"

RUN apk add --no-cache ca-certificates tzdata && \
    addgroup -g 10001 -S kubenotes && \
    adduser -u 10001 -S kubenotes -G kubenotes && \
    mkdir -p /data && \
    chown -R 10001:10001 /data

COPY --from=builder /out/kubenotes /usr/local/bin/kubenotes

USER 10001:10001
EXPOSE 8080

ENV KUBENOTES_ADDR=":8080" \
    KUBENOTES_DB_PATH="/data/kubenotes.db"

ENTRYPOINT ["/usr/local/bin/kubenotes"]
