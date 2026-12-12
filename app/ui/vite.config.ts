import react from "@vitejs/plugin-react";
import { loadEnv } from "vite";
import { defineConfig } from "vitest/config";

// In development the engine runs separately; ENGINE_URL overrides where.
export default defineConfig(({ mode }) => {
  const engine = loadEnv(mode, ".", "ENGINE_").ENGINE_URL ?? "http://localhost:8080";
  return {
    plugins: [react()],
    server: { proxy: { "/users": engine, "/candles": engine } },
    test: { environment: "jsdom", restoreMocks: true, unstubGlobals: true },
  };
});
