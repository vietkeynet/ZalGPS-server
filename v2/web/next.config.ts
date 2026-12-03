import type { NextConfig } from 'next';

// Mock-only static output. No server routes or real credentials.
const config: NextConfig = { output: 'export', poweredByHeader: false };
export default config;
