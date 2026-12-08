import { defineConfig, devices } from "@playwright/test";

/**
 * Browser tests run against the stack started by `make up` (the web service
 * on :3000). Set BASE_URL to point them elsewhere.
 */
export default defineConfig({
  testDir: "e2e",
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI ? [["list"], ["html", { open: "never" }]] : "list",
  use: {
    baseURL: process.env.BASE_URL ?? "http://localhost:3000",
    trace: "retain-on-failure",
  },
  projects: [
    { name: "chromium", use: { ...devices["Desktop Chrome"] }, testIgnore: /\.drill\.spec\.ts$/ },
    // Drills break part of the stack on purpose (*.drill.spec.ts). They run
    // after the other tests, one test at a time, so they never disturb them.
    {
      name: "drills",
      use: { ...devices["Desktop Chrome"] },
      testMatch: /\.drill\.spec\.ts$/,
      dependencies: ["chromium"],
      fullyParallel: false,
    },
  ],
});
