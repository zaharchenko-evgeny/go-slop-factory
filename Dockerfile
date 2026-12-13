# syntax=docker/dockerfile:1
# Orchestrator image for the kubernetes surface. The sqlite plugin is pure Go (modernc), so no CGO.
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# The release workflow passes the tag, so the image reports the version it was published as.
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X github.com/zaharchenko-evgeny/go-slop-factory/internal/cli.Version=${VERSION}" -o /out/factory ./cmd/factory

FROM alpine:3.23
# sh, git and ca-certificates serve the loop and the agent pods' init container (cp); kubectl serves the pod executor.
RUN apk add --no-cache git ca-certificates kubectl \
 && adduser -D -u 10001 -h /home/factory factory
COPY --from=build /out/factory /usr/local/bin/factory
USER 10001
ENV HOME=/home/factory
ENTRYPOINT ["factory"]
