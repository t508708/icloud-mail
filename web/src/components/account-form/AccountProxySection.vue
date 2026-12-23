<template>
  <section
    id="account-proxy-section"
    class="form-span proxy-card lg-crystal-subrow"
    :class="{ 'is-focused-card': highlighted }"
    aria-labelledby="proxy-heading"
  >
    <div class="switch-field lg-crystal-subrow">
      <div>
        <h2 id="proxy-heading">{{ t("accountsSec.form.proxyTitle", {}, "独立出口代理") }}</h2>
        <p>{{ tt("支持 http、https、socks5；前置代理可选。", "Supports http, https, and socks5; upstream proxy is optional.") }}</p>
      </div>
      <el-switch
        v-model="form.proxyEnabled"
        inline-prompt
        :active-text="tt('开启', 'On')"
        :inactive-text="tt('关闭', 'Off')"
        :aria-label="t('accountsSec.form.proxyTitle', {}, '启用主号代理')"
      />
    </div>

    <p v-if="!form.proxyEnabled" class="field-help" role="status">
      {{ tt("代理已关闭，主号连接将直接访问邮件服务器。", "Proxy disabled; account connects directly to mail servers.") }}
    </p>

    <template v-else>
      <div class="proxy-fields">
        <el-form-item
          :label="t('accountsSec.form.proxyUrlLabel', {}, '代理地址')"
          prop="proxyEndpoint"
          :required="!isEdit || !proxy.configured"
        >
          <el-input
            v-model="form.proxyEndpoint"
            placeholder="http://user:password@proxy.example.com:8080"
            autocomplete="off"
          />
          <p v-if="proxy.configured" class="field-help">
            {{ tt("已保存代理地址；留空保留当前配置，输入新地址可覆盖。", "Proxy saved; leave blank to keep current URL or enter a new one to overwrite.") }}
          </p>
          <p v-else class="field-help">
            {{ tt("启用代理时必填，例如 socks5://127.0.0.1:1080。", "Required when proxy is enabled, e.g. socks5://127.0.0.1:1080.") }}
          </p>
        </el-form-item>

        <el-form-item :label="tt('前置代理', 'Upstream Proxy')" prop="proxyUpstream">
          <el-input
            v-model="form.proxyUpstream"
            :disabled="form.clearProxyUpstream"
            placeholder="https://proxy.example.com:8443"
            autocomplete="off"
          />
          <p v-if="proxy.upstreamConfigured" class="field-help">
            {{ tt("已保存前置代理；留空保留当前配置。", "Upstream proxy saved; leave blank to keep current URL.") }}
          </p>
          <p v-else class="field-help">{{ tt("可选，留空表示不设置前置代理。", "Optional; leave blank for direct proxy connection.") }}</p>
        </el-form-item>
      </div>

      <el-checkbox
        v-if="isEdit && proxy.upstreamConfigured"
        v-model="form.clearProxyUpstream"
        @change="onClearUpstreamChange"
      >
        {{ tt("清除已保存的前置代理", "Clear saved upstream proxy") }}
      </el-checkbox>

      <div class="proxy-test-row">
        <el-button :loading="proxyTesting" @click="emit('test-proxy')">
          {{ tt("测试代理", "Test Proxy") }}
        </el-button>
        <span
          v-if="proxyTestResult"
          :class="[
            proxyTestResult.ok ? 'proxy-test-success' : 'proxy-test-error',
            'proxy-test-message',
          ]"
          role="status"
        >
          {{ localizedProxyMessage }}
        </span>
      </div>

      <div
        v-if="proxyTestResult?.ok && egressProfile"
        class="proxy-egress-card lg-crystal-subrow"
        role="status"
        :aria-label="t('accountsSec.form.proxyEgressTitle', {}, '出口五维体检')"
      >
        <div class="proxy-egress-card__head">
          <strong>{{ t("accountsSec.form.proxyEgressTitle", {}, "出口五维体检") }}</strong>
          <div class="proxy-egress-card__badges">
            <el-tag :type="egressIpTypeTag" size="small" disable-transitions>
              {{ egressIpTypeLabel }}
            </el-tag>
            <el-tag :type="egressMatchTag" size="small" effect="plain" disable-transitions>
              {{ egressMatchLabel }}
            </el-tag>
          </div>
        </div>
        <dl class="proxy-egress-grid lg-tabular">
          <div v-if="egressProfile.exitIp">
            <dt>{{ t("accountsSec.form.proxyEgressIp", {}, "出口 IP") }}</dt>
            <dd class="proxy-egress-mono">{{ egressProfile.exitIp }}</dd>
          </div>
          <div v-if="egressLocationText">
            <dt>{{ t("accountsSec.form.proxyEgressLocation", {}, "国家 / 城市") }}</dt>
            <dd>{{ egressLocationText }}</dd>
          </div>
          <div v-if="egressProfile.timezone">
            <dt>{{ t("accountsSec.form.proxyEgressTimezone", {}, "时区") }}</dt>
            <dd>{{ egressProfile.timezone }}</dd>
          </div>
          <div v-if="egressAsnText">
            <dt>{{ t("accountsSec.form.proxyEgressAsn", {}, "ASN / 运营商") }}</dt>
            <dd>{{ egressAsnText }}</dd>
          </div>
        </dl>
        <p v-if="safeMatchDetail" class="proxy-egress-detail field-help">
          {{ safeMatchDetail }}
        </p>
      </div>
    </template>
  </section>
</template>

<script setup>
import { computed } from "vue";
import * as i18nMod from "../../i18n/index.js";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const t = (key, params = {}, fallback = "") => (_i18n ? _i18n.t(key, params, fallback) : fallback || key);
const tt = (zh, en, params = {}) => (_i18n ? _i18n.tt(zh, en, params) : zh);

const props = defineProps({
  form: { type: Object, required: true },
  isEdit: { type: Boolean, default: false },
  proxy: { type: Object, required: true },
  proxyTesting: { type: Boolean, default: false },
  proxyTestResult: { type: Object, default: null },
  highlighted: { type: Boolean, default: false },
});

const emit = defineEmits(["test-proxy"]);

function onClearUpstreamChange(checked) {
  if (checked) props.form.proxyUpstream = "";
}

function translateProxyErrorDetailEn(detail) {
  const text = String(detail || "").trim();
  if (!text || !/[\u4e00-\u9fff]/.test(text)) return text;
  if (/内网|私网|回环|保留|SSRF|禁止访问/i.test(text)) return "blocked private or restricted address";
  if (/超时|timeout/i.test(text)) return "connection timed out";
  if (/认证|鉴权|密码|407|auth/i.test(text)) return "proxy authentication failed";
  if (/拒绝|refused/i.test(text)) return "connection refused by proxy";
  if (/解析|DNS|域名/i.test(text)) return "failed to resolve proxy host";
  if (/证书|TLS|SSL|握手/i.test(text)) return "TLS handshake failed";
  if (/格式|协议|scheme|地址/i.test(text)) return "invalid proxy URL or protocol";
  return "check proxy URL, credentials, and network reachability";
}

const localizedProxyMessage = computed(() => {
  const raw = String(props.proxyTestResult?.message || "");
  if (!raw || !(_i18n && _i18n.isEn?.value)) return raw;
  if (raw.includes("代理已关闭")) return "Proxy is disabled; connecting directly.";
  const okMatch = raw.match(/代理连接成功(?:，目标 HTTP (\d+))?，耗时 (\d+) ms/);
  if (okMatch) {
    return `Proxy connected${okMatch[1] ? ` (HTTP ${okMatch[1]})` : ""} in ${okMatch[2]} ms`;
  }
  if (raw.startsWith("代理连接失败：")) {
    const detail = raw.slice("代理连接失败：".length).replace("请检查代理配置", "check proxy settings");
    return `Proxy connection failed: ${translateProxyErrorDetailEn(detail)}`;
  }
  if (raw.startsWith("Proxy connection failed: ")) {
    const detail = raw.slice("Proxy connection failed: ".length);
    return `Proxy connection failed: ${translateProxyErrorDetailEn(detail)}`;
  }
  if (/[\u4e00-\u9fff]/.test(raw)) {
    return props.proxyTestResult?.ok
      ? "Proxy connected."
      : `Proxy connection failed: ${translateProxyErrorDetailEn(raw)}`;
  }
  return raw;
});

const egressProfile = computed(() => props.proxyTestResult?.egressProfile || null);

const egressLocationText = computed(() => {
  const p = egressProfile.value;
  if (!p) return "";
  return [p.countryCode, p.regionName, p.city].filter(Boolean).join(" · ");
});

const egressAsnText = computed(() => {
  const p = egressProfile.value;
  if (!p) return "";
  const asnPart = p.asn ? (String(p.asn).toUpperCase().startsWith("AS") ? p.asn : `AS${p.asn}`) : "";
  return [asnPart, p.asOrg].filter(Boolean).join(" ");
});

const egressIpTypeTag = computed(() => {
  const ipType = egressProfile.value?.ipType;
  if (ipType === "residential" || ipType === "isp") return "success";
  if (ipType === "datacenter") return "danger";
  return "info";
});

const egressIpTypeLabel = computed(() => {
  const ipType = egressProfile.value?.ipType;
  if (ipType === "residential") return t("accountsSec.form.proxyEgressTypeResidential", {}, "住宅 IP");
  if (ipType === "isp") return t("accountsSec.form.proxyEgressTypeIsp", {}, "ISP 宽带");
  if (ipType === "datacenter") return t("accountsSec.form.proxyEgressTypeDatacenter", {}, "机房 IP");
  return t("accountsSec.form.proxyEgressTypeUnknown", {}, "未识别");
});

const egressMatchTag = computed(() => {
  const status = egressProfile.value?.matchStatus;
  if (status === "matched") return "success";
  if (status === "region_mismatch") return "warning";
  if (status === "datacenter_risk") return "danger";
  return "info";
});

const egressMatchLabel = computed(() => {
  const status = egressProfile.value?.matchStatus;
  if (status === "matched") return t("accountsSec.form.proxyEgressMatchMatched", {}, "与账号分区一致");
  if (status === "region_mismatch") return t("accountsSec.form.proxyEgressMatchRegionMismatch", {}, "跨区不一致");
  if (status === "datacenter_risk") return t("accountsSec.form.proxyEgressMatchDatacenterRisk", {}, "机房 IP 风险");
  return t("accountsSec.form.proxyEgressMatchUnknown", {}, "分区未判定");
});

const safeMatchDetail = computed(() => {
  const p = egressProfile.value;
  if (!p) return "";
  const detail = String(p.matchDetail || "").trim();
  const isEn = Boolean(_i18n?.isEn?.value);
  if (detail && !(isEn && /[\u4e00-\u9fff]/.test(detail))) return detail;
  if (!isEn) return detail;
  if (p.matchStatus === "region_mismatch") {
    return p.countryCode
      ? `Exit country (${p.countryCode}) does not match the account's Apple region.`
      : "Exit country does not match the account's Apple region.";
  }
  if (p.matchStatus === "datacenter_risk") {
    return p.asOrg
      ? `Exit IP belongs to a datacenter/hosting network (${p.asOrg}).`
      : "Exit IP is classified as a datacenter/hosting network.";
  }
  if (p.matchStatus === "matched") {
    return "Exit location and network profile align with this account.";
  }
  return "";
});
</script>

<style scoped>
.proxy-card {
  display: grid;
  gap: 14px;
  min-width: 0;
  padding: 18px;
  border-radius: 16px;
  transition: border-color 0.2s ease, box-shadow 0.2s ease;
}
.proxy-card.is-focused-card {
  border-color: var(--primary);
  box-shadow: 0 0 0 2px var(--primary-soft);
}
.proxy-card h2 {
  margin: 0;
  font-size: 15px;
  font-weight: 650;
}
.proxy-fields {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 20px;
}
.proxy-fields :deep(.el-form-item) {
  min-width: 0;
  margin-bottom: 0;
}
.proxy-test-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 12px;
}
.proxy-test-message {
  font-variant-numeric: tabular-nums lining-nums;
}
.proxy-test-success {
  color: var(--success);
}
.proxy-test-error {
  color: var(--danger);
}
.proxy-egress-card {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 12px 14px;
  border-radius: 12px;
  min-width: 0;
  max-width: 100%;
  border: 1px solid var(--lg-page-card-rim, var(--border));
}
.proxy-egress-card__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
  min-width: 0;
  font-size: 13px;
  color: var(--lg-text-strong, var(--text));
}
.proxy-egress-card__badges {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}
.proxy-egress-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 6px 14px;
  margin: 0;
  min-width: 0;
}
.proxy-egress-grid > div {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}
.proxy-egress-grid dt {
  font-size: 11px;
  color: var(--lg-text-subtle, var(--text-secondary));
}
.proxy-egress-grid dd {
  margin: 0;
  font-size: 12.5px;
  font-weight: 600;
  color: var(--lg-text-strong, var(--text));
  overflow-wrap: anywhere;
  word-break: break-word;
}
.proxy-egress-mono {
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
}
.proxy-egress-detail {
  margin: 0;
  font-size: 12px;
  overflow-wrap: anywhere;
}
@media (max-width: 720px) {
  .proxy-fields,
  .proxy-egress-grid {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
