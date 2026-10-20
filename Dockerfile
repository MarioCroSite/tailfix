FROM golang:1.27-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -o /tailfix ./cmd/tailfix

FROM alpine:3.20
RUN apk add --no-cache ca-certificates
COPY --from=builder /tailfix /usr/local/bin/tailfix
ENTRYPOINT ["tailfix", "run", "--config", "/config.yaml"]
