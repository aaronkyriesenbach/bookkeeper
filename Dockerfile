FROM --platform=linux/amd64 golang:1.26.12-alpine3.24@sha256:331a6c8bb44067c328e5bf9b1dece056b1583432ece8f14fd160166c12fc98ef AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/

ARG VERSION
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION:-dev}" \
    -o /out/bookkeeper ./cmd/bookkeeper
RUN mkdir /out/data

FROM --platform=linux/amd64 gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

COPY --from=builder /out/bookkeeper /usr/local/bin/bookkeeper
COPY --from=builder --chown=65532:65532 /out/data /data

USER 65532:65532

ENTRYPOINT ["/usr/local/bin/bookkeeper"]
