# syntax=docker/dockerfile:1
FROM node:24-alpine AS web
WORKDIR /src
COPY package.json package-lock.json ./
RUN npm ci
COPY tsconfig.json ./
COPY scripts ./scripts
COPY web ./web
RUN npm run build

FROM golang:1.27.4-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY extension ./extension
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/navbargo ./cmd/navbargo
ARG NAVBARGO_PAIRING_ORIGIN
RUN go run ./cmd/pack-extension -pairing-origin "$NAVBARGO_PAIRING_ORIGIN"

FROM alpine:3.23 AS runtime
RUN addgroup -S -g 10001 navbargo && adduser -S -D -H -u 10001 -G navbargo navbargo \
    && mkdir -p /data && chown navbargo:navbargo /data && chmod 0700 /data
COPY --from=build /out/navbargo /usr/local/bin/navbargo
COPY --from=web /src/dist/web /app/web
COPY --chmod=0644 --from=build /src/dist/web/navbargo-extension.zip /app/web/navbargo-extension.zip
ENV NAVBARGO_ADDR=:8080 NAVBARGO_DATA_DIR=/data NAVBARGO_WEB_DIR=/app/web
USER navbargo
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=3s --start-period=5s CMD wget -q --spider http://127.0.0.1:8080/healthz || exit 1
ENTRYPOINT ["navbargo"]
CMD ["serve"]
