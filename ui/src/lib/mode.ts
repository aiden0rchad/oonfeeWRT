/** Whether this build is the isolated demo. The demo build swaps this module for src/demo/mode.ts (vite.demo.config.ts),
 *  so shared components can ask without importing the API client. */
export const isDemo: boolean = false
