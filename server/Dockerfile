FROM golang:1.25.14-alpine AS build
ARG RELEASE_VERSION=0.1.0-dev
ARG BUILD_GIT_COMMIT=unknown
ARG BUILD_TIME=unknown
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal ./internal
COPY server ./server
RUN CGO_ENABLED=0 go build -buildvcs=false -trimpath -ldflags="-s -w -X main.version=$RELEASE_VERSION -X main.gitCommit=$BUILD_GIT_COMMIT -X main.buildTime=$BUILD_TIME" -o /out/noderivo-server ./server/cmd/noderivo-server
RUN CGO_ENABLED=0 go build -buildvcs=false -trimpath -ldflags="-s -w" -o /out/noderivo-hash ./server/cmd/noderivo-hash

RUN CGO_ENABLED=0 go build -buildvcs=false -trimpath -ldflags="-s -w -X main.version=$RELEASE_VERSION" -o /out/noderivo-gateway ./server/cmd/noderivo-gateway

FROM gcr.io/distroless/static-debian12:nonroot
ARG RELEASE_VERSION=0.1.0-dev
ARG BUILD_GIT_COMMIT=unknown
ARG BUILD_TIME=unknown
LABEL org.opencontainers.image.version="$RELEASE_VERSION" \
      org.opencontainers.image.revision="$BUILD_GIT_COMMIT" \
      org.opencontainers.image.created="$BUILD_TIME"
COPY --from=build /out/noderivo-gateway /noderivo-gateway
COPY --from=build /out/noderivo-server /noderivo-server
COPY --from=build /out/noderivo-hash /noderivo-hash
EXPOSE 8080
ENTRYPOINT ["/noderivo-server"]
