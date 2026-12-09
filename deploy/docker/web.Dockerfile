# Web dashboard as a Next.js standalone server. Build from the repository root:
#   docker build -f deploy/docker/web.Dockerfile --build-arg NEXT_PUBLIC_API_URL=http://localhost:8080 .
FROM node:26-alpine AS build
RUN npm install --global pnpm@12.26.0
WORKDIR /app
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile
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
ENV NEXT_PUBLIC_API_URL=$NEXT_PUBLIC_API_URL NEXT_PUBLIC_WS_BACKOFF_MIN_MS=$NEXT_PUBLIC_WS_BACKOFF_MIN_MS \
    NEXT_PUBLIC_WS_BACKOFF_MAX_MS=$NEXT_PUBLIC_WS_BACKOFF_MAX_MS NEXT_PUBLIC_WS_IDLE_TIMEOUT_MS=$NEXT_PUBLIC_WS_IDLE_TIMEOUT_MS NEXT_PUBLIC_LOG_BUFFER_LINES=$NEXT_PUBLIC_LOG_BUFFER_LINES \
    NEXT_PUBLIC_LOG_BACKFILL_LINES=$NEXT_PUBLIC_LOG_BACKFILL_LINES \
    NEXT_TELEMETRY_DISABLED=1
RUN pnpm build

FROM node:26-alpine
ENV NODE_ENV=production NEXT_TELEMETRY_DISABLED=1 HOSTNAME=0.0.0.0 PORT=3000
WORKDIR /app
COPY --from=build --chown=node /app/.next/standalone ./
COPY --from=build --chown=node /app/.next/static ./.next/static
COPY --from=build --chown=node /app/public ./public
USER node
EXPOSE 3000
CMD ["node", "server.js"]
