FROM golang:1.25.14-alpine AS tools-build
ARG RELEASE_VERSION=0.1.0-dev
ARG AGENT_RELEASE_VERSION=0.1.0-dev
ARG BUILD_GIT_COMMIT=unknown
ARG BUILD_TIME=unknown
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY VERSION ./VERSION
COPY agent ./agent
COPY cli ./cli
COPY internal ./internal
RUN set -eu; for target in linux-amd64 linux-arm64 darwin-amd64 darwin-arm64; do \
      export CGO_ENABLED=0 GOOS="${target%-*}" GOARCH="${target#*-}"; \
      go build -buildvcs=false -trimpath -ldflags="-s -w -X main.version=$AGENT_RELEASE_VERSION" \
        -o "/out/noderivo-agent-$target" ./agent/cmd/noderivo-agent; \
      if [ "$GOOS" = linux ]; then \
        go build -buildvcs=false -trimpath -ldflags="-s -w -X main.version=$AGENT_RELEASE_VERSION" \
          -o "/out/noderivo-agent-updater-$target" ./agent/cmd/noderivo-agent-updater; \
      fi; \
    done; unset GOOS GOARCH CGO_ENABLED; \
    for ARCH in arm64 amd64; do \
      CGO_ENABLED=0 GOOS=darwin GOARCH="$ARCH" go build -buildvcs=false \
        -trimpath -ldflags="-s -w -X main.version=$RELEASE_VERSION -X main.gitCommit=$BUILD_GIT_COMMIT -X main.buildTime=$BUILD_TIME" \
        -o "/out/noderivo-darwin-$ARCH" ./cli/cmd/noderivo; \
      CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -buildvcs=false \
        -trimpath -ldflags="-s -w -X main.version=$RELEASE_VERSION -X main.gitCommit=$BUILD_GIT_COMMIT -X main.buildTime=$BUILD_TIME" \
        -o "/out/noderivo-linux-$ARCH" ./cli/cmd/noderivo; \
    done

FROM node:22-alpine AS build
WORKDIR /app
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM nginx:1.27-alpine
ARG RELEASE_VERSION=0.1.0-dev
ARG AGENT_RELEASE_VERSION=0.1.0-dev
ARG BUILD_GIT_COMMIT=unknown
ARG BUILD_TIME=unknown
LABEL org.opencontainers.image.version="$RELEASE_VERSION" \
      org.opencontainers.image.revision="$BUILD_GIT_COMMIT" \
      org.opencontainers.image.created="$BUILD_TIME"
COPY deploy/nginx.conf /etc/nginx/templates/default.conf.template
COPY --from=build /app/dist /usr/share/nginx/html
COPY --from=tools-build /out/ /usr/share/nginx/html/downloads/
RUN cd /usr/share/nginx/html/downloads && \
    for artifact in noderivo-agent-linux-arm64 noderivo-agent-updater-linux-arm64 noderivo-agent-darwin-amd64 noderivo-agent-darwin-arm64 noderivo-agent-linux-amd64 noderivo-agent-updater-linux-amd64 noderivo-darwin-arm64 noderivo-darwin-amd64 noderivo-linux-arm64 noderivo-linux-amd64; do \
      sha256sum "$artifact" > "$artifact.sha256"; \
    done && \
    agent_hash="$(sha256sum noderivo-agent-linux-amd64 | awk '{print $1}')" && \
    updater_hash="$(sha256sum noderivo-agent-updater-linux-amd64 | awk '{print $1}')" && \
    printf '{"version":"%s","architecture":"amd64","agent":{"url":"/downloads/noderivo-agent-linux-amd64","sha256":"%s"},"updater":{"url":"/downloads/noderivo-agent-updater-linux-amd64","sha256":"%s"}}\n' \
      "$AGENT_RELEASE_VERSION" "$agent_hash" "$updater_hash" > agent-release.json && \
    darwin_amd64_hash="$(sha256sum noderivo-darwin-amd64 | awk '{print $1}')" && \
    darwin_arm64_hash="$(sha256sum noderivo-darwin-arm64 | awk '{print $1}')" && \
    linux_amd64_hash="$(sha256sum noderivo-linux-amd64 | awk '{print $1}')" && \
    linux_arm64_hash="$(sha256sum noderivo-linux-arm64 | awk '{print $1}')" && \
    darwin_amd64_size="$(wc -c < noderivo-darwin-amd64 | tr -d ' ')" && \
    darwin_arm64_size="$(wc -c < noderivo-darwin-arm64 | tr -d ' ')" && \
    linux_amd64_size="$(wc -c < noderivo-linux-amd64 | tr -d ' ')" && \
    linux_arm64_size="$(wc -c < noderivo-linux-arm64 | tr -d ' ')" && \
    printf '{"version":"%s","released_at":"%s","artifacts":{"darwin-amd64":{"url":"/downloads/noderivo-darwin-amd64","sha256":"%s","size":%s},"darwin-arm64":{"url":"/downloads/noderivo-darwin-arm64","sha256":"%s","size":%s},"linux-amd64":{"url":"/downloads/noderivo-linux-amd64","sha256":"%s","size":%s},"linux-arm64":{"url":"/downloads/noderivo-linux-arm64","sha256":"%s","size":%s}}}\n' \
      "$RELEASE_VERSION" "$BUILD_TIME" \
      "$darwin_amd64_hash" "$darwin_amd64_size" "$darwin_arm64_hash" "$darwin_arm64_size" \
      "$linux_amd64_hash" "$linux_amd64_size" "$linux_arm64_hash" "$linux_arm64_size" \
      > ../cli-release.json
EXPOSE 80
