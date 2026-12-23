FROM --platform=$BUILDPLATFORM node:24-alpine AS web
WORKDIR /src
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY web/embed.go ./web/
COPY --from=web /src/dist ./web/dist
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/den ./cmd/den \
 && mkdir -p /out/data /out/keys

# No shell and no package manager: only the controller and CA certificates.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/den /den
COPY --from=build --chown=65532:65532 --chmod=700 /out/data /data
COPY --from=build --chown=65532:65532 --chmod=700 /out/keys /keys
EXPOSE 8420
VOLUME ["/data", "/keys"]
HEALTHCHECK --interval=30s --timeout=6s --start-period=10s CMD ["/den", "health"]
ENTRYPOINT ["/den"]
