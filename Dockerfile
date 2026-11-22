FROM node:26-bookworm AS web-build

# The commit the image was built from, shown in the app's header. The build
# context excludes .git, so it has to be handed in.
ARG GIT_SHA=dev
ENV VITE_GIT_SHA=$GIT_SHA

# Public browser key for Google Drive (public links only). Baked into the
# bundle at build time; restrict by HTTP referrer in the Google console.
ARG VITE_GOOGLE_DRIVE_API_KEY=
ENV VITE_GOOGLE_DRIVE_API_KEY=$VITE_GOOGLE_DRIVE_API_KEY

WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
# The install hook that keeps public/matroska-subtitles.min.js in step with
# the package runs as part of `npm ci`, so its script has to be here already,
# and so do the patches it applies to node_modules.
COPY web/scripts ./scripts
COPY web/patches ./patches
RUN npm ci
COPY web/ ./
# The manifest rules the page shares with Go and the extension host, read by its tests.
COPY extensions/manifest-cases.json /src/extensions/manifest-cases.json
RUN npm run build

FROM golang:1.27-bookworm AS go-build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /bin/server ./cmd/server
# The one-off import of accounts from Redis, run inside this image at deploy.
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /bin/migrate-redis ./cmd/migrate-redis
# One-shot worker enrollment tokens: docker compose exec app /bin/worker-token
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /bin/worker-token ./cmd/worker-token

FROM debian:trixie-slim

RUN apt-get update \
	&& apt-get install -y --no-install-recommends ca-certificates \
	&& useradd --system --uid 10001 --create-home app \
	&& mkdir -p /data /web \
	&& chown -R app:app /data /web \
	&& rm -rf /var/lib/apt/lists/*

COPY --from=go-build /bin/server /bin/server
COPY --from=go-build /bin/migrate-redis /bin/migrate-redis
COPY --from=go-build /bin/worker-token /bin/worker-token
COPY --from=web-build --chown=app:app /src/web/dist /web

ENV WEB_DIR=/web
USER app
EXPOSE 8080
ENTRYPOINT ["/bin/server"]
