import { reactive, ref } from "vue";
import { tt } from "../../i18n/index.js";
import { getAccountAutoLogin, normalizeProxyEgressProfile, testAccountProxy } from "../../api/admin.js";
import { createLatestRequestGate } from "../../utils/asyncState.js";

export function useAccountFormAuxState({
  form,
  isEdit,
  isCustomMailbox,
  route,
  routeKey,
  getCsrfToken,
}) {
  const proxy = reactive({ configured: false, upstreamConfigured: false });
  const proxyTesting = ref(false);
  const proxyTestResult = ref(null);

  const autoLoginReady = ref(false);
  const autoLoginLoading = ref(false);
  const autoLoginLoadError = ref(false);
  const savedAutoLogin = reactive({
    passwordConfigured: false,
    codeURLConfigured: false,
    fallbackCodeURLConfigured: false,
    fallbackMethod: "auto",
    channels: [],
  });
  const autoLoginGate = createLatestRequestGate();
  const proxyTestGate = createLatestRequestGate();

  async function testProxy() {
    proxyTestResult.value = null;
    if (!form.proxyEnabled) {
      proxyTestResult.value = {
        ok: true,
        message: tt("代理已关闭，当前不会通过代理连接。", "Proxy is disabled; direct connection is used."),
      };
      return;
    }
    const targetRouteKey = routeKey();
    const ticket = proxyTestGate.begin(targetRouteKey);
    proxyTesting.value = true;
    const started = performance.now();
    try {
      const result = await testAccountProxy(
        isEdit.value ? route.params.id : undefined,
        {
          enabled: form.proxyEnabled,
          endpoint: form.proxyEndpoint,
          upstream: form.proxyUpstream,
          clear_upstream: form.clearProxyUpstream,
        },
        getCsrfToken(),
      );
      if (!proxyTestGate.isCurrent(ticket, routeKey())) return;
      const elapsed = Number(result?.duration_ms ?? result?.elapsed_ms);
      const duration = Number.isFinite(elapsed)
        ? elapsed
        : Math.round(performance.now() - started);
      const status = Number(result?.status_code);
      const egressProfile = normalizeProxyEgressProfile(
        result?.egress_profile ?? result?.egressProfile ?? result?.data?.egress_profile ?? result?.data?.egressProfile,
      );
      proxyTestResult.value = {
        ok: true,
        message: Number.isInteger(status)
          ? tt("代理连接成功，目标 HTTP {status}，耗时 {duration} ms", "Proxy connected (HTTP {status}) in {duration} ms", { status, duration })
          : tt("代理连接成功，耗时 {duration} ms", "Proxy connected in {duration} ms", { duration }),
        egressProfile,
      };
    } catch (error) {
      if (!proxyTestGate.isCurrent(ticket, routeKey())) return;
      proxyTestResult.value = {
        ok: false,
        message: tt("代理连接失败：{msg}", "Proxy connection failed: {msg}", {
          msg: error?.message || tt("请检查代理配置", "Check proxy settings"),
        }),
      };
    } finally {
      if (proxyTestGate.isCurrent(ticket, routeKey())) proxyTesting.value = false;
    }
  }

  async function loadAutoLogin() {
    if (!isEdit.value || isCustomMailbox.value) return;
    const accountId = String(route.params.id || "");
    const ticket = autoLoginGate.begin(routeKey());
    autoLoginReady.value = false;
    autoLoginLoading.value = true;
    autoLoginLoadError.value = false;
    try {
      const config = await getAccountAutoLogin(accountId);
      if (!autoLoginGate.isCurrent(ticket, routeKey())) return;
      Object.assign(savedAutoLogin, config);
      form.autoLoginEnabled = config.enabled;
      form.autoLoginRegion = config.region;
      form.autoLoginCodeSource = config.codeSource || "trusted_device_local";
      form.autoLoginFallbackMethod = config.fallbackMethod || "auto";
      form.autoLoginFallbackCodeURL = "";
      form.autoLoginClearFallbackCodeURL = false;
      autoLoginReady.value = true;
    } catch {
      if (!autoLoginGate.isCurrent(ticket, routeKey())) return;
      autoLoginLoadError.value = true;
    } finally {
      if (autoLoginGate.isCurrent(ticket, routeKey())) autoLoginLoading.value = false;
    }
  }

  function resetAuxState() {
    autoLoginGate.invalidate();
    proxyTestGate.invalidate();
    proxyTesting.value = false;
    autoLoginReady.value = !isEdit.value;
    autoLoginLoading.value = false;
    autoLoginLoadError.value = false;
    Object.assign(savedAutoLogin, {
      passwordConfigured: false,
      codeURLConfigured: false,
      fallbackCodeURLConfigured: false,
      fallbackMethod: "auto",
      channels: [],
    });
    Object.assign(proxy, { configured: false, upstreamConfigured: false });
    proxyTestResult.value = null;
  }

  function deactivateAuxGates() {
    autoLoginGate.deactivate();
    proxyTestGate.deactivate();
  }

  return {
    proxy,
    proxyTesting,
    proxyTestResult,
    autoLoginReady,
    autoLoginLoading,
    autoLoginLoadError,
    savedAutoLogin,
    testProxy,
    loadAutoLogin,
    resetAuxState,
    deactivateAuxGates,
  };
}
