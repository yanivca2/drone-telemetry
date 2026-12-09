import react from "@vitejs/plugin-react";
import { defineConfig } from "vitest/config";

export default defineConfig({
  plugins: [react()],
  resolve: {
    // Resolve the "@/*" import alias from tsconfig.json.
    tsconfigPaths: true,
  },
  test: {
    environment: "jsdom",
    setupFiles: ["./vitest.setup.ts"],
    include: ["**/*.test.{ts,tsx}"],
    exclude: ["node_modules/**", ".next/**", "e2e/**"],
    coverage: {
      provider: "v8",
      // lcov feeds the merged report from `make coverage`; html is for local browsing.
      reporter: ["text-summary", "lcov", "html"],
      reportsDirectory: "coverage",
      include: ["app/**/*.{ts,tsx}", "lib/**/*.{ts,tsx}", "components/**/*.{ts,tsx}"],
      // Root layout: entry wiring (next/font needs Next's build). components/ui:
      // the shadcn/ui kit, copied in by its CLI. Both are left out of the goal.
      exclude: ["**/*.test.{ts,tsx}", "**/*.d.ts", "lib/types.ts", "app/layout.tsx", "components/ui/**"],
    },
  },
});
