import { defineConfig } from '@playwright/test';

export default defineConfig({
 testDir: './e2e',
 timeout: 20000,
 expect: { timeout: 5000 },
 fullyParallel: false,
 workers: 1,
 retries: 0,
 forbidOnly: true,
 reporter: 'line',
 outputDir: 'test-results',
 use: { baseURL: 'http://127.0.0.1:18765', browserName: 'chromium', headless: true, trace: 'retain-on-failure', screenshot: 'only-on-failure' },
 webServer: {
  command: 'python3 -m http.server 18765 --bind 127.0.0.1 --directory out',
  url: 'http://127.0.0.1:18765/',
  reuseExistingServer: false,
  timeout: 15000,
 },
});
