# Headless Easy Tailcat server/client for NAS, VPS and home servers.
#
#   docker run --rm -it --network host -v tailcat-easy:/data ghcr.io/tailcat-easy/tailcat-easy pair
#   docker run -d --restart unless-stopped --network host -v tailcat-easy:/data ghcr.io/tailcat-easy/tailcat-easy serve

FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION} -X github.com/tailcat-easy/tailcat-easy/core/version.Version=${VERSION}" \
    -o /out/tailcat-easy ./cmd/tailcat-easy

FROM alpine:3
# ca-certificates: TLS to DERP relays and the pairing rendezvous server.
# Alpine (not distroless) so Remote Control `exec` has a shell to run in.
RUN apk add --no-cache ca-certificates tzdata
COPY --from=build /out/tailcat-easy /usr/local/bin/tailcat-easy
ENV TAILCAT_EASY_DIR=/data
VOLUME ["/data"]
ENTRYPOINT ["tailcat-easy"]
CMD ["serve"]
