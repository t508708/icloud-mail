import { createApp } from "vue";
import "element-plus/es/components/message/style/css";
import "element-plus/es/components/message-box/style/css";
import "element-plus/es/components/notification/style/css";
import "element-plus/theme-chalk/dark/css-vars.css";

import App from "./App.vue";
import { verifyCommunityIntegrity } from "./config/community.js";
import { vLiquidSpecular } from "./composables/useLiquidMotion.js";
import { initializePerformanceTier } from "./composables/usePerformanceTier.js";
import { vLiquidLens } from "./directives/liquidSdfLens.js";
import router from "./router/index.js";
import { initializeTheme } from "./stores/theme.js";
import { initializeDensityPreference } from "./utils/densityPreference.js";
import { installGlobalLiquidGlassAutoLens } from "./utils/liquidGlassAutoMount.js";
import { initializeGlassIntensity, syncRootSdfCapabilityClass } from "./utils/liquidGlassSdfLens.js";
import "./styles/theme.css";
import "./styles/index.css";
import "./styles/list-standard.css";
import "./styles/liquid-glass.css";
import "./styles/liquid-glass-pages.css";
import "./styles/liquid-glass-controls.css";
import "./styles/ios26-buttons.css";
import "./styles/liquid-glass-audit-fixes.css";
import "./styles/mobile-audit-fixes.css";
import "./styles/liquid-glass-tokens-2026.css";
import "./styles/liquid-motion-2026.css";
import "./styles/desktop-density.css";

// Install dialog defaults before the first non-login view mounts.
const removeOverlayGuard = router.beforeResolve(async (to) => {
  if (to.name === "login") return;
  const { applyGlobalOverlayDefaults } = await import("./utils/elementOverlayDefaults.js");
  applyGlobalOverlayDefaults();
  removeOverlayGuard();
});

initializeTheme();
initializeDensityPreference();
initializePerformanceTier();
initializeGlassIntensity();
syncRootSdfCapabilityClass();
verifyCommunityIntegrity();
const app = createApp(App)
  .directive("liquid-lens", vLiquidLens)
  .directive("liquid-specular", vLiquidSpecular)
  .use(router);
// Keep the initial loading/recovery UI until authentication and route imports settle.
router.isReady().then(() => {
  app.mount("#app");
  installGlobalLiquidGlassAutoLens();
}).catch(() => {
  window.dispatchEvent(new Event("icloud:startup-error"));
});
