import { defineConfig, devices } from '@playwright/test'

// Every spec runs in Chromium. The shell spec, and the desktop tests tagged
// @webkit (the popovers, the Dashboard, the property panel and the phone
// Radios rows), also run in WebKit: layout differs there in ways only a real
// engine shows (a `position: relative` table row is not the containing block
// of an absolute descendant, which once let one row's hit area cover the
// whole Dashboard).
const webkit = { browserName: 'webkit' as const, viewport: devices['Desktop Safari'].viewport }

export default defineConfig({
  testDir: './e2e',
  fullyParallel: true,
  forbidOnly: Boolean(process.env.CI),
  retries: process.env.CI ? 1 : 0,
  reporter: 'line',
  use: {
    baseURL: 'http://127.0.0.1:4173',
    headless: true,
    screenshot: 'only-on-failure',
    trace: 'retain-on-failure',
  },
  projects: [
    { name: 'chromium', use: { browserName: 'chromium' } },
    { name: 'webkit-shell', use: webkit, testMatch: 'shell.spec.ts' },
    { name: 'webkit-desktop', use: webkit, testMatch: 'desktop.spec.ts', grep: /@webkit/ },
  ],
  webServer: [
    {
      command: 'vite --config vite.e2e.config.ts --host 127.0.0.1 --port 4173 --strictPort',
      url: 'http://127.0.0.1:4173',
      reuseExistingServer: false,
    },
    {
      // The shell checks (contrast, text size, palette layout) read the BUILT
      // demo CSS. Building first guarantees it matches the current sources.
      command: 'vite build --config vite.demo.config.ts && vite preview --config vite.demo.config.ts --host 127.0.0.1 --port 4174 --strictPort',
      url: 'http://127.0.0.1:4174',
      reuseExistingServer: false,
      timeout: 240_000,
    },
  ],
})
