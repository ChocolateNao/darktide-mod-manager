import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import wails from "@wailsio/runtime/plugins/vite";
import path from "path";
import { defineConfig } from "vite";

// https://vite.dev/config/
export default defineConfig({
  plugins: [react(), wails("./bindings"), tailwindcss()],
  server: {
    host: "127.0.0.1",
    port: Number(process.env.WAILS_VITE_PORT) || 9245,
    strictPort: true,
  },
  resolve: {
    alias: {
      "@": path.resolve(import.meta.dirname, "./src"),
      // Generated bindings sit outside node_modules; Vite does not read
      // tsconfig paths, so the alias is repeated here.
      "@bindings": path.resolve(import.meta.dirname, "./bindings"),
    },
  },
});
