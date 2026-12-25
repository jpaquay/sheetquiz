# Multi-stage Dockerfile for SheetQuiz (multi-arch static Go binary)
ARG TARGETARCH=amd64
FROM --platform=${BUILDPLATFORM:-linux/amd64} golang:1.26-alpine AS builder
ARG TARGETARCH=amd64

RUN apk add --no-cache ca-certificates tzdata

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .

RUN CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w" -o /build/sheetquiz ./cmd/server

FROM scratch

COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder /usr/share/zoneinfo /usr/share/zoneinfo
COPY --from=builder /build/sheetquiz /app/sheetquiz

WORKDIR /app
USER 65532:65532

ENV PORT=8080
EXPOSE 8080

ENTRYPOINT ["/app/sheetquiz"]
