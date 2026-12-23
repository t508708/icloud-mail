<template>
  <section v-if="visible" class="updates" :class="{ 'lg-surface lg-tier-2 lg-crystal-card lg-conic-rim': !embedded }">
    <header>
      <h2 v-if="!embedded">{{ t("systemVersion.title") }}</h2>
      <el-button :icon="Refresh" :loading="busy === 'check' || busy === 'load'" :disabled="!!busy" @click="check">
        {{ t("systemVersion.check") }}
      </el-button>
      <a v-if="version?.release_url" :href="version.release_url" target="_blank" rel="noopener noreferrer">
        {{ t("systemVersion.open") }} ↗
      </a>
    </header>
    <RequestAlert v-if="error" :error="error" />
    <el-skeleton v-if="!version && busy" :rows="3" animated />
    <template v-if="version">
      <div class="overview">
        <div class="lg-crystal-subrow">
          <small>{{ t("systemVersion.current") }}</small>
          <strong>{{ version.current_version }}</strong>
          <el-tag size="small" effect="plain">{{ t(isDocker ? "systemVersion.docker" : "systemVersion.binary") }}</el-tag>
          <code v-if="version.commit" :title="version.build_time">{{ version.commit.slice(0, 8) }}</code>
        </div>
        <div class="lg-crystal-subrow">
          <small>{{ t("systemVersion.latest") }}</small>
          <strong>{{ version.latest_version || "—" }}</strong>
          <span :class="{ highlight: version.has_update }">{{ status }}</span>
        </div>
        <div class="lg-crystal-subrow">
          <small>{{ t("systemVersion.checked") }}</small>
          <time>{{ date(version.checked_at) }}</time>
        </div>
      </div>
      <aside class="update-community lg-crystal-subrow" :aria-label="t('community.updateBannerTitle')">
        <div class="update-community__copy">
          <strong>{{ t("community.updateBannerTitle") }}</strong>
          <small>{{ t("community.updateBannerDesc") }}</small>
        </div>
        <div class="update-community__actions">
          <a
            class="update-community__pill update-community__pill--qq lg-motion-press"
            :href="community.qq.url"
            target="_blank"
            rel="noopener noreferrer"
          >
            <span class="lg-tabular">QQ {{ community.qq.number }}</span>
            <span aria-hidden="true">↗</span>
          </a>
          <a
            class="update-community__pill update-community__pill--tg lg-motion-press"
            :href="community.telegram.url"
            target="_blank"
            rel="noopener noreferrer"
          >
            <span>Telegram</span>
            <span aria-hidden="true">↗</span>
          </a>
          <button
            type="button"
            class="update-community__pill update-community__pill--ghost lg-motion-press"
            @click="openUpdateCommunity"
          >
            {{ t("community.loginScanBtn") }}
          </button>
          <button
            type="button"
            class="update-community__pill update-community__pill--ghost lg-motion-press"
            @click="copyDiagnosticSummary"
          >
            {{ t("community.alertCopyDiag") }}
          </button>
        </div>
      </aside>
      <form @submit.prevent="save(draft)">
        <div class="row">
          <h3>{{ t("systemVersion.remote") }}</h3>
          <el-tag size="small" round>{{ t(version.is_default_remote ? "systemVersion.default" : "systemVersion.custom") }}</el-tag>
        </div>
        <el-input v-model="draft" :aria-label="t('systemVersion.remote')" :placeholder="version.default_remote_url"
          :readonly="!canConfigure || !!busy" :maxlength="8192" autocomplete="off" spellcheck="false" />
        <small>{{ t("systemVersion.fallback", { url: version.default_remote_url }) }}</small>
        <small v-if="canConfigure">{{ t("systemVersion.hint") }}</small>
        <div v-if="canConfigure" class="row">
          <el-button type="primary" native-type="submit" :disabled="!!busy || !dirty" :loading="busy === 'save'">{{ t("systemVersion.save") }}</el-button>
          <el-button :disabled="!!busy || version.is_default_remote" @click="save('')">{{ t("systemVersion.reset") }}</el-button>
          <span v-if="notice && !dirty" role="status">{{ t(notice) }}</span>
        </div>
      </form>
      <div v-if="version.latest_version" class="release">
        <h3>{{ version.release_title || t("systemVersion.notes") }}</h3>
        <small v-if="version.published_at">{{ date(version.published_at) }}</small>
        <pre v-if="version.release_notes">{{ version.release_notes }}</pre>
        <details v-if="version.assets?.length" :open="isDocker && version.has_update">
          <summary>{{ t("systemVersion.assets") }} ({{ version.assets.length }})</summary>
          <a v-for="(asset, i) in version.assets" :key="i" :href="asset.url" target="_blank" rel="noopener noreferrer">{{ asset.name }} ↗</a>
        </details>
      </div>
      <div v-if="isDocker && version.docker_command && version.has_update" class="release">
        <p>{{ t("systemVersion.dockerGuide") }}</p>
        <p v-if="version.docker_command.includes('ICLOUD_API_IMAGE_REPOSITORY')">{{ t("systemVersion.repo") }}</p>
        <pre><code>{{ version.docker_command }}</code></pre>
        <el-button @click="copyCommand">{{ t("systemVersion.copy") }}</el-button>
      </div>
      <div v-if="!isDocker" class="row">
        <el-alert v-if="version.need_restart" type="warning" :title="t('systemVersion.restart')" :closable="false" />
        <small v-else-if="version.has_update && version.can_manage && !canUpdate">{{ t("systemVersion.noPackage") }}</small>
        <el-button v-if="canUpdate" type="primary" :disabled="!!busy || dirty" :loading="busy === 'update'" @click="confirm('update')">
          {{ t("systemVersion.update", { version: version.latest_version }) }}
        </el-button>
        <el-button v-if="canRollback" :disabled="!!busy" :loading="busy === 'rollback'" @click="confirm('rollback')">
          {{ t("systemVersion.rollback") }}
        </el-button>
      </div>
    </template>
  </section>
</template>

<script setup>
import { Refresh } from "@element-plus/icons-vue";
import { ElMessage, ElMessageBox } from "element-plus";
import { computed, ref, watch } from "vue";
import { useCommunityDialog } from "../../composables/useCommunityDialog.js";
import { useSystemVersion } from "../../composables/useSystemVersion.js";
import { getCommunityConfig } from "../../config/community.js";
import { useI18n } from "../../i18n/index.js";
import { copyText } from "../../utils/clipboard.js";
import { buildRedactedDiagnosticText } from "../../utils/communityDiag.js";
import RequestAlert from "../RequestAlert.vue";

defineProps({ embedded: Boolean });
const { t, locale, isEnglish } = useI18n();
const { openCommunityDialog } = useCommunityDialog();
const community = getCommunityConfig();
const { visible, version, busy, error, notice, canConfigure, canUpdate, canRollback, save, check, install } = useSystemVersion();
const draft = ref("");
watch(() => version.value?.custom_remote_url, (url) => { draft.value = url || ""; }, { immediate: true });
const dirty = computed(() => draft.value.trim() !== version.value?.custom_remote_url);
const isDocker = computed(() => version.value?.build_mode === "docker");
const status = computed(() => {
  const v = version.value;
  if (v.check_status === "no_release") return t("systemVersion.noRelease");
  if (v.check_status === "rate_limited") return t("systemVersion.limited");
  if (v.check_status !== "ok") return isEnglish.value ? t("systemVersion.failed") : v.check_message;
  if (v.current_version === "dev") return t("systemVersion.unknown");
  return v.has_update ? t("systemVersion.available", { version: v.latest_version }) : t("systemVersion.upToDate");
});

function date(raw) {
  return Number.isFinite(Date.parse(raw)) ? new Date(raw).toLocaleString(locale.value) : "—";
}

async function copyCommand() {
  if (await copyText(version.value.docker_command)) ElMessage.success(t("systemVersion.copied"));
  else ElMessage.warning(t("systemVersion.copyFailed"));
}

function buildVersionDiagnostic() {
  const v = version.value || {};
  return buildRedactedDiagnosticText({
    version: v.current_version || "",
    buildMode: v.build_mode || "",
    commit: v.commit || "",
    routePath: typeof window !== "undefined" ? window.location.pathname : "",
    locale: locale.value,
    summary: status.value,
  });
}

async function copyDiagnosticSummary() {
  const ok = await copyText(buildVersionDiagnostic());
  if (ok) ElMessage.success(t("community.diagCopied"));
  else ElMessage.warning(t("community.copyFailed"));
}

function openUpdateCommunity() {
  openCommunityDialog({
    source: "system-update",
    diagnosticText: buildVersionDiagnostic(),
  });
}

async function confirm(action) {
  const snapshot = version.value;
  const update = action === "update";
  const params = { url: snapshot.remote_url, version: snapshot.latest_version };
  try {
    await ElMessageBox.confirm(t(update ? "systemVersion.confirmUpdate" : "systemVersion.confirmRollback", params),
      t("systemVersion.shortTitle"), {
        type: "warning",
        confirmButtonText: t(update ? "systemVersion.update" : "systemVersion.rollback", params),
        cancelButtonText: t("systemVersion.cancel"),
      });
  } catch {
    return;
  }
  await install(action, snapshot);
}
</script>

<style scoped>
.updates { display: grid; gap: 18px; min-width: 0; overflow-wrap: anywhere; color: var(--lg-text-strong, var(--text)); }
.updates.lg-surface { padding: clamp(16px, 3vw, 26px); border-radius: 22px; }
header, .row { display: flex; align-items: center; flex-wrap: wrap; gap: 10px; }
h2, h3, p, pre { margin: 0; }
h2 { margin-right: auto; font-size: 18px; }
h3 { font-size: 15px; }
small, time, .overview span { font-size: 13px; color: var(--lg-text-subtle, var(--muted, var(--text-muted))); }
.overview { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 160px), 1fr)); gap: 12px; }
.overview > div {
  padding: 14px;
  border-radius: 16px;
  background: var(--lg-text-carrier-sub-bg, var(--lg-row-bg));
  border: 1px solid var(--lg-crystal-subrow-rim, var(--lg-row-border));
  box-shadow: var(--lg-crystal-subrow-shadow, none);
}
.overview strong, small { display: block; }
.overview strong { margin: 6px 0; font-size: 19px; font-variant-numeric: tabular-nums; color: var(--lg-text-strong, var(--text)); }
.overview code {
  display: inline-block;
  margin-left: 8px;
  padding: 2px 8px;
  border-radius: 999px;
  font-size: 12px;
  background: var(--lg-chip-glass-bg, var(--lg-row-bg));
  border: 1px solid var(--lg-chip-glass-rim, var(--lg-row-border));
  color: var(--lg-text-body, var(--text));
}
form, .release { display: grid; gap: 10px; padding-top: 16px; border-top: 1px solid var(--lg-row-border, var(--border)); }
.updates > *, .release > * { min-width: 0; }
pre {
  padding: 12px 14px;
  font: inherit;
  max-height: 240px;
  overflow: auto;
  white-space: pre-wrap;
  background: var(--lg-text-carrier-sub-bg, var(--lg-row-bg));
  border: 1px solid var(--lg-crystal-subrow-rim, var(--lg-row-border));
  border-radius: 12px;
  color: var(--lg-text-body, var(--text));
}
details {
  padding: 10px 14px;
  border-radius: 12px;
  background: var(--lg-text-carrier-sub-bg, var(--lg-row-bg));
  border: 1px solid var(--lg-crystal-subrow-rim, var(--lg-row-border));
}
summary { cursor: pointer; color: var(--lg-text-strong, var(--text)); }
details a { display: block; margin-top: 8px; }
a, .overview .highlight { color: var(--primary); }
.updates :deep(.el-tag),
.updates :deep(.el-tag--plain) {
  --el-tag-bg-color: var(--lg-chip-glass-bg, var(--lg-row-bg));
  --el-tag-border-color: var(--lg-chip-glass-rim, var(--lg-row-border));
  --el-tag-text-color: var(--lg-text-body, var(--text));
  background: var(--lg-chip-glass-bg, var(--lg-row-bg));
  border-color: var(--lg-chip-glass-rim, var(--lg-row-border));
  color: var(--lg-text-body, var(--text));
}
.updates :deep(.el-input__wrapper:not(:hover):not(.is-focus)) {
  background: var(--lg-input-glass-bg, var(--lg-row-bg)) !important;
  box-shadow: 0 0 0 1px var(--lg-input-glass-rim, var(--lg-row-border)) inset !important;
}
.updates :deep(.el-input__inner) {
  color: var(--lg-text-strong, var(--text));
}
.updates :deep(.el-alert--warning) {
  background: var(--lg-warn-bg);
  border: 1px solid var(--lg-warn-rim);
  color: var(--lg-warn-fg);
}
.row :deep(.el-button + .el-button) { margin-left: 0; }
.update-community {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px 14px;
  padding: 13px 15px;
  border-radius: 14px;
  background: var(--lg-text-carrier-sub-bg, var(--lg-row-bg));
  border: 1px solid var(--lg-crystal-subrow-rim, var(--lg-row-border));
}
.update-community__copy {
  flex: 1 1 260px;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 3px;
}
.update-community__copy strong {
  font-size: 13.5px;
  font-weight: 700;
  color: var(--lg-text-strong, var(--text));
}
.update-community__actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.update-community__pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  min-height: 30px;
  padding: 0 11px;
  border-radius: 999px;
  font-size: 12px;
  font-weight: 650;
  text-decoration: none;
  white-space: nowrap;
  cursor: pointer;
  border: 1px solid transparent;
}
.update-community__pill--qq {
  background: linear-gradient(135deg, #007aff 0%, #0284c7 100%);
  color: #ffffff;
}
.update-community__pill--tg {
  background: linear-gradient(135deg, #229ed9 0%, #0ea5e9 100%);
  color: #ffffff;
}
.update-community__pill--ghost {
  background: var(--lg-chip-glass-bg, var(--lg-row-bg));
  border-color: var(--lg-chip-glass-rim, var(--lg-row-border));
  color: var(--lg-text-strong, var(--text));
}
.update-community__pill:hover { filter: brightness(1.06); }
</style>
