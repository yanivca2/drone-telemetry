# Web dashboard

The Next.js dashboard for the drone telemetry system. Its design is in `docs/design/05-web-dashboard.md`; setup for the whole repository is in the root README.

```sh
pnpm install        # install dependencies
pnpm dev            # development server on http://localhost:3000
pnpm lint           # ESLint
pnpm typecheck      # TypeScript (generates route types first)
pnpm test           # Vitest, once
pnpm test:watch     # Vitest in watch mode
pnpm coverage       # Vitest with V8 coverage, report in coverage/index.html
pnpm e2e            # Playwright browser tests against the stack from `make up`
pnpm build          # production build
```

Test helpers and conventions are described in `docs/TESTING.md`.
