# Web dashboard

The Next.js dashboard for the drone telemetry system. Its design is in `docs/design/05-web-dashboard.md`; setup for the whole repository is in the root README.

```sh
pnpm install        # install dependencies
pnpm dev            # development server on http://localhost:3000
pnpm lint           # ESLint
pnpm typecheck      # TypeScript (generates route types first)
pnpm test           # Vitest, once
pnpm test:watch     # Vitest in watch mode
pnpm build          # production build
```
