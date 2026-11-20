import { defineConfig } from "vite";
import vue from "@vitejs/plugin-vue";

export default defineConfig({
  base: "/debug/device/",
  plugins: [vue()],
  build: {
    outDir: "../../internal/httpapi/devconsole_dist",
    emptyOutDir: true,
    sourcemap: false,
    target: "es2022"
  },
  server: {
    proxy: {
      "/debug/device/api": "http://127.0.0.1:18080",
      "/debug/device/ws": {
        target: "ws://127.0.0.1:18080",
        ws: true
      }
    }
  }
});
