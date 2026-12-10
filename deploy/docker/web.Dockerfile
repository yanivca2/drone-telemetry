# syntax=docker/dockerfile:1
# Web dashboard as a Next.js standalone server. Build from the repository root:
#   docker build -f deploy/docker/web.Dockerfile --build-arg NEXT_PUBLIC_API_URL=http://localhost:8080 .
FROM node:26-alpine AS build
RUN npm install --global pnpm@12.26.0
WORKDIR /app
# Dependencies first, in their own layer: a source change does not install
# them again. The pnpm store lives in a cache mount, so a lockfile change
# downloads only the packages that changed. node_modules is copied out of the
# store (the mount is another filesystem), so the layer holds the same files.
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml ./
RUN --mount=type=cache,id=pnpm-store,target=/pnpm/store \
    pnpm install --frozen-lockfile --store-dir /pnpm/store --package-import-method copy
COPY web/ ./
# The server's OpenAPI spec: the build generates lib/types.ts from it.
COPY internal/api/openapi.json /internal/api/openapi.json
# The browser's address for the server, inlined into the client bundle at build time.
ARG NEXT_PUBLIC_API_URL=http://localhost:8080
# The live socket's reconnect backoff, inlined the same way.
ARG NEXT_PUBLIC_WS_BACKOFF_MIN_MS=500
ARG NEXT_PUBLIC_WS_BACKOFF_MAX_MS=10000
ARG NEXT_PUBLIC_WS_IDLE_TIMEOUT_MS=30000
ARG NEXT_PUBLIC_LOG_BUFFER_LINES=5000
ARG NEXT_PUBLIC_LOG_BACKFILL_LINES=200
ARG NEXT_PUBLIC_FLEET_RECONCILE_MS=5000
ARG NEXT_PUBLIC_ALERT_FADE_MS=5000
ARG NEXT_PUBLIC_CHART_RELOAD_MS=60000
ARG NEXT_PUBLIC_CHART_GAP_MIN_MS=30000
ARG NEXT_PUBLIC_CHART_LIVE_FRAMES=4000
ARG NEXT_PUBLIC_LOG_RATE_WINDOW_S=5
ARG NEXT_PUBLIC_LOG_RATE_SKIPPING_S=3
ARG NEXT_PUBLIC_HEALTH_POLL_MS=5000
ENV NEXT_PUBLIC_API_URL=$NEXT_PUBLIC_API_URL NEXT_PUBLIC_WS_BACKOFF_MIN_MS=$NEXT_PUBLIC_WS_BACKOFF_MIN_MS \
    NEXT_PUBLIC_WS_BACKOFF_MAX_MS=$NEXT_PUBLIC_WS_BACKOFF_MAX_MS NEXT_PUBLIC_WS_IDLE_TIMEOUT_MS=$NEXT_PUBLIC_WS_IDLE_TIMEOUT_MS NEXT_PUBLIC_LOG_BUFFER_LINES=$NEXT_PUBLIC_LOG_BUFFER_LINES \
    NEXT_PUBLIC_LOG_BACKFILL_LINES=$NEXT_PUBLIC_LOG_BACKFILL_LINES NEXT_PUBLIC_FLEET_RECONCILE_MS=$NEXT_PUBLIC_FLEET_RECONCILE_MS \
    NEXT_PUBLIC_ALERT_FADE_MS=$NEXT_PUBLIC_ALERT_FADE_MS NEXT_PUBLIC_CHART_RELOAD_MS=$NEXT_PUBLIC_CHART_RELOAD_MS \
    NEXT_PUBLIC_CHART_GAP_MIN_MS=$NEXT_PUBLIC_CHART_GAP_MIN_MS NEXT_PUBLIC_CHART_LIVE_FRAMES=$NEXT_PUBLIC_CHART_LIVE_FRAMES \
    NEXT_PUBLIC_LOG_RATE_WINDOW_S=$NEXT_PUBLIC_LOG_RATE_WINDOW_S NEXT_PUBLIC_LOG_RATE_SKIPPING_S=$NEXT_PUBLIC_LOG_RATE_SKIPPING_S \
    NEXT_PUBLIC_HEALTH_POLL_MS=$NEXT_PUBLIC_HEALTH_POLL_MS \
    NEXT_TELEMETRY_DISABLED=1
# Next.js keeps its build cache in .next/cache: on a cache mount, a change to
# one file rebuilds incrementally. The cache is not part of the image; the
# runtime stage copies only the standalone output.
RUN --mount=type=cache,id=next-cache,target=/app/.next/cache pnpm build

FROM node:26-alpine
ENV NODE_ENV=production NEXT_TELEMETRY_DISABLED=1 HOSTNAME=0.0.0.0 PORT=3000
WORKDIR /app
COPY --from=build --chown=node /app/.next/standalone ./
COPY --from=build --chown=node /app/.next/static ./.next/static
COPY --from=build --chown=node /app/public ./public
USER node
EXPOSE 3000
CMD ["node", "server.js"]
