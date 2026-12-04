# differently-console image: the admin console in server mode, with sign-in
# (Better Auth) and a proxy that calls Differently with a key only the server
# holds. See console/README.md for the settings; the Helm chart sets them
# with console.enabled=true.
FROM --platform=$BUILDPLATFORM node:26-bookworm-slim AS build
WORKDIR /src
# The console compiles the TypeScript SDK from source, and its provider
# catalog is the website's: the data file and the providers' marks.
COPY sdk/typescript/src sdk/typescript/src
COPY site/src/data/providers.ts site/src/data/providers.ts
COPY site/public/providers site/public/providers
COPY console/package.json console/package-lock.json console/
RUN cd console && npm ci --no-audit --no-fund
COPY internal/dashboard/static/summary.* internal/dashboard/static/usage.js internal/dashboard/static/webmcp.js internal/dashboard/static/navigation.* internal/dashboard/static/
COPY console console
COPY internal/dashboard/static/ask-openwork.js internal/dashboard/static/
RUN cd console && npm run build:server

# Runtime dependencies only, installed for the target platform.
FROM node:26-bookworm-slim AS deps
WORKDIR /app
COPY console/package.json console/package-lock.json ./
RUN npm ci --omit=dev --no-audit --no-fund && mkdir /data

FROM gcr.io/distroless/nodejs26-debian13:nonroot
ENV NODE_ENV=production CONSOLE_MODE=server HOST=0.0.0.0 PORT=4321 CONSOLE_DB_PATH=/data/console.db
WORKDIR /app
COPY --from=deps /app/node_modules ./node_modules
COPY --from=deps --chmod=0444 /app/package.json ./
COPY --from=build /src/console/dist ./dist
# Users and sessions live in /data/console.db; mount a volume there.
COPY --from=deps --chown=65532:65532 /data /data
USER 65532:65532
EXPOSE 4321
CMD ["dist/server/entry.mjs"]
