// The browser test of agent-kourier ui: ui.spec.ts, in Chromium only. README.md says how to run it.
import { defineConfig, devices } from '@playwright/test';

export default defineConfig({
  testDir: '.',
  testMatch: 'ui.spec.ts',
  // Each test starts its own server and waits on the page's checks; 30 s is several times what a run takes.
  timeout: 30_000,
  expect: { timeout: 10_000 },
  retries: 0,
  forbidOnly: !!process.env.CI,
  // The list reporter prints test titles and errors only. No HTML report: a step's title there can hold a call's
  // arguments.
  reporter: process.env.CI ? [['list'], ['github']] : 'list',
  use: {
    // The page's address carries the run's token in its fragment, and a trace records every address the page was at
    // and every call's arguments, so it is off. Video and screenshots hold no address; they are off since nothing
    // keeps them.
    trace: 'off',
    video: 'off',
    screenshot: 'off',
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
});
