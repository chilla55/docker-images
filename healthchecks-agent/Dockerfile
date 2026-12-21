# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod VERSION *.go ./
COPY examples ./examples
RUN go test ./... && go vet ./...
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} \
    go build -trimpath -ldflags="-s -w -X main.version=$(cat VERSION)" -o /out/healthchecks-agent .

FROM alpine:3.23
RUN apk add --no-cache ca-certificates && addgroup -g 10001 agent && adduser -D -H -u 10001 -G agent agent
COPY --from=build /out/healthchecks-agent /usr/local/bin/healthchecks-agent
USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/healthchecks-agent"]
CMD ["-config", "/etc/healthchecks-agent/config.json"]
