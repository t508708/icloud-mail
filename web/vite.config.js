import { defineConfig } from "vite";
import vue from "@vitejs/plugin-vue";
import Components from "unplugin-vue-components/vite";
import { ElementPlusResolver } from "unplugin-vue-components/resolvers";
import postcssPxToRem from "./scripts/postcssPxToRem.mjs";

export default defineConfig({
  base: "./",
  css: { postcss: { plugins: [postcssPxToRem()] } },
  plugins: [
    {
      name: "startup-public-scripts",
      apply: "build",
      transformIndexHtml: {
        order: "pre",
        handler(html) {
          // Let Vite resolve public files before it expands the relative base.
          return html
            .replace(/src="%BASE_URL%(assets\/(?:theme-init-v[2345]|startup-recovery-v2)\.js)"/g, 'src="/$1"')
            .replace(/href="%BASE_URL%(favicon\.(?:ico|svg)|apple-touch-icon\.png)"/g, 'href="/$1"');
        },
      },
    },
    {
      name: "vueuse-pure-comments",
      apply: "build",
      transform(code, id) {
        if (!id.endsWith("/node_modules/@vueuse/core/dist/index.js")) return;
        // Rollup only accepts PURE on calls, not on declarations or object literals.
        return code.replace(/\/\* #__PURE__ \*\/(?=\s*(?:const events =|\{))/g, "");
      },
    },
    vue(),
    Components({
      resolvers: [ElementPlusResolver()],
    }),
  ],
  server: {
    port: 5173,
    proxy: {
      "/admin/api/v1": {
        target: "http://127.0.0.1:8080",
        changeOrigin: false,
      },
      "/api/": {
        target: "http://127.0.0.1:8080",
        changeOrigin: false,
      },
      "/healthz": {
        target: "http://127.0.0.1:8080",
        changeOrigin: false,
      },
    },
  },
  build: {
    manifest: true,
    outDir: "dist",
    sourcemap: false,
    rollupOptions: {
      output: {
        manualChunks(id) {
          if (id.includes("/src/i18n/locales/")) return "locales";
          if (!id.includes("node_modules")) {
            return undefined;
          }
          // Only group the locales already used by App. Route components stay lazy.
          if (id.includes("/node_modules/element-plus/es/locale/lang/")) {
            return "element-plus-locales";
          }
          if (id.includes("@element-plus/icons-vue")) {
            return "icons-vendor";
          }
          if (
            id.includes("/node_modules/vue/") ||
            id.includes("/node_modules/@vue/") ||
            id.includes("/node_modules/vue-router/")
          ) {
            return "vue-vendor";
          }
          return undefined;
        },
      },
    },
  },
});
