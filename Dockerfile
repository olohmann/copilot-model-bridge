FROM golang:1.26-alpine AS builder

ARG VERSION=dev

WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download && go mod verify

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build \
    -ldflags="-s -w -X main.version=${VERSION}" \
    -trimpath \
    -o /server ./cmd/server

# Distroless runtime (CA certificates, no shell or package manager). The
# server is a static binary that talks to Copilot over HTTPS.
FROM gcr.io/distroless/cc-debian13@sha256:e8343d4a7da8bb210df0c3ea29de38bbadbba6c773bed0cd8bde506fca3a5c44

COPY --from=builder /server /server

# uid/gid 1000 matches the Helm chart's securityContext.runAsUser.
USER 1000:1000
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/server", "--healthcheck"]

ENTRYPOINT ["/server"]
