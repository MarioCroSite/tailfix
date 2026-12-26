FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /tailfix ./cmd/tailfix
RUN scripts/third-party-licenses.sh > /THIRD_PARTY_LICENSES

FROM alpine:3.25
RUN apk add --no-cache ca-certificates && adduser -D -H -u 10001 tailfix
COPY --from=builder /tailfix /usr/local/bin/tailfix
COPY --from=builder /src/LICENSE /THIRD_PARTY_LICENSES /usr/share/licenses/tailfix/
USER 10001
ENTRYPOINT ["tailfix", "run", "--config", "/config.yaml"]
