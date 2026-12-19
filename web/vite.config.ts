import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import fs from "fs";
import path from "path";
import type { Plugin } from "vite";

// web/dist/.gitkeep is committed so `//go:embed all:dist` (web/embed.go) compiles on a clean checkout without a
// frontend build. emptyOutDir deletes it on every build, so put it back once the bundle is written.
function keepDistGitkeep(): Plugin {
  return {
    name: "keep-dist-gitkeep",
    apply: "build",
    closeBundle() {
      fs.writeFileSync(path.resolve(import.meta.dirname, "dist", ".gitkeep"), "");
    },
  };
}

export default defineConfig({
  plugins: [react(), tailwindcss(), keepDistGitkeep()],
  resolve: { alias: { "@": path.resolve(import.meta.dirname, "src") } },
  server: { proxy: { "/api": "http://127.0.0.1:8080" } },
  build: { outDir: "dist", emptyOutDir: true },
  test: { environment: "jsdom", setupFiles: ["./src/test/setup.ts"], globals: true,
    // scripts/build.* run the suite; the 5s default flakes on loaded build machines.
    testTimeout: 15_000, hookTimeout: 15_000 },
});
