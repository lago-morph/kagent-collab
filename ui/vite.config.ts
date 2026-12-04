// The visualizer's build (architecture/ui.md "Stack and build"). The proxy
// serves the built app at /ui/ (internal/admin), so every asset URL starts
// with /ui/. Shaped after kagent v1.0.1 ui/vite.config.ts.
import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";

export default defineConfig({
  base: "/ui/",
  // The JSX factory points at @emotion/react, which enables the `css` prop
  // without a Babel step (as kagent does).
  plugins: [react({ jsxImportSource: "@emotion/react" })],
  // antd's bundle assigns to `global` at module top level (kagent's note).
  define: { global: "globalThis" },
  optimizeDeps: {
    rolldownOptions: { transform: { define: { global: "globalThis" } } },
  },
  build: {
    outDir: "dist",
    emptyOutDir: true,
    chunkSizeWarningLimit: 2048,
  },
  server: {
    port: 5173,
    // `yarn dev` against a port-forward to the proxy (deployment-spec 2.11).
    proxy: { "/ui/api": { target: "http://localhost:8090", changeOrigin: true } },
  },
  preview: { port: 4173, strictPort: true, host: "127.0.0.1" },
  test: {
    globals: true,
    environment: "jsdom",
    setupFiles: ["./tests/setup.ts"],
    exclude: ["**/node_modules/**", "tests/playwright/**"],
  },
});
