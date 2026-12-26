FROM golang:1.27.5-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -o /tailfix ./cmd/tailfix

FROM alpine:3.23
RUN apk add --no-cache ca-certificates && adduser -D -H -u 10001 tailfix
COPY --from=builder /tailfix /usr/local/bin/tailfix
USER 10001
ENTRYPOINT ["tailfix", "run", "--config", "/config.yaml"]
