import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import { fileURLToPath, URL } from "node:url";

// The Go server serves the built files from dist/. In development, `npm run dev`
// proxies /api to a locally running Go server (default http://localhost:3100).
export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: {
    alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) },
  },
  server: {
    port: 3000,
    proxy: { "/api": { target: process.env.API_URL ?? "http://localhost:3100", changeOrigin: false } },
    fs: { allow: [".", "../server/internal/llm/guidelines"] },
  },
  build: { outDir: "dist", sourcemap: false },
});
