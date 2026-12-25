<template>
  <Teleport to="body">
    <Transition name="lg-overlay-pop">
      <div
        v-if="modelValue"
        class="cmdk-backdrop"
        :class="{ 'is-dark': isDark }"
        role="dialog"
        aria-modal="true"
        :aria-label="tt('搜索与快捷跳转面板', 'Search and command palette')"
        @mousedown.self="closePalette"
        @click.self="closePalette"
      >
        <div
          v-liquid-lens="{ preset: 'cmdk', scale: 84, bezel: 34, specular: 0.52 }"
          class="cmdk-dialog cmdk-panel lg-panel lg-sdf-lens lg-sdf-lens--panel lg-conic-rim"
          @keydown="handleDialogKeydown"
        >
          <div class="cmdk-search-bar">
            <el-icon class="cmdk-search-bar__icon" aria-hidden="true"><Search /></el-icon>
            <input
              ref="inputRef"
              v-model="query"
              type="text"
              class="cmdk-search-bar__input"
              :placeholder="t('cmdk.placeholder')"
              autocomplete="off"
              spellcheck="false"
              :aria-label="t('cmdk.placeholder')"
              aria-controls="cmdk-results-list"
            />
            <span v-if="remoteLoading" class="cmdk-loading-tag">{{ t("common.loading") }}</span>
            <button v-if="query" type="button" class="cmdk-clear-btn" :aria-label="t('common.clear')" @click="clearQuery">
              {{ t("common.clear") }}
            </button>
            <kbd class="cmdk-kbd" @click="closePalette">ESC</kbd>
          </div>

          <div id="cmdk-results-list" class="cmdk-results" :class="{ 'is-compact-home': !trimmedQuery }" role="listbox">
            <section
              v-for="group in visibleGroups"
              :key="group.key"
              class="cmdk-section"
              :class="{ 'cmdk-section--grid': !trimmedQuery && (group.key === 'portals' || group.key === 'quick' || group.key === 'recent') }"
            >
              <div class="cmdk-section__head">
                <span>{{ group.label }}</span>
                <button v-if="group.clearable" type="button" class="cmdk-link-btn" @click="handleClearRecent">
                  {{ t("cmdk.clearRecent") }}
                </button>
              </div>
              <div class="cmdk-section__items">
                <div
                  v-for="entry in group.items"
                  :key="entry.uid"
                  role="option"
                  tabindex="-1"
                  class="cmdk-item"
                  :class="{ 'is-active': activeIndex === entry.flatIndex }"
                  :aria-selected="activeIndex === entry.flatIndex"
                  :title="entry.subtitle ? `${entry.title} — ${entry.subtitle}` : entry.title"
                  @mouseenter="activeIndex = entry.flatIndex"
                  @click="activateItem(entry)"
                >
                  <div class="cmdk-item__main">
                    <span class="cmdk-item__badge" :class="{ 'cmdk-item__badge--accent': entry.accentBadge }">
                      {{ entry.badge }}
                    </span>
                    <span class="cmdk-item__title">{{ entry.title }}</span>
                    <span v-if="entry.matchedLegacyAlias" class="cmdk-item__alias-hint">
                      {{ tt(`原「${entry.matchedLegacyAlias}」`, `was "${entry.matchedLegacyAlias}"`) }}
                    </span>
                    <span v-if="entry.subtitle && trimmedQuery" class="cmdk-item__sub">{{ entry.subtitle }}</span>
                  </div>
                  <div class="cmdk-item__actions">
                    <button
                      v-if="entry.secondaryTo"
                      type="button"
                      class="cmdk-sub-action"
                      @click.stop="activateSecondary(entry)"
                    >
                      {{ entry.secondaryLabel }}
                    </button>
                    <span class="cmdk-item__enter" aria-hidden="true">↵</span>
                  </div>
                </div>
              </div>
            </section>

            <div v-if="trimmedQuery && flatEntries.length === 0 && !remoteLoading" class="cmdk-empty">
              <p>{{ tt(`未找到匹配「${trimmedQuery}」的内容`, `No matches for "${trimmedQuery}"`) }}</p>
              <span>{{ tt("可输入页面名称、Apple 账号或隐私邮箱前缀", "Try a page name, Apple ID, or alias prefix") }}</span>
            </div>
          </div>

          <footer class="cmdk-footer">
            <span><kbd>↑</kbd> <kbd>↓</kbd> {{ tt("选择", "Navigate") }}</span>
            <span><kbd>↵</kbd> {{ tt("打开", "Open") }}</span>
            <span><kbd>⌘K</kbd> / <kbd>Ctrl+K</kbd></span>
          </footer>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<script setup>
import { Search } from "@element-plus/icons-vue";
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { useRouter } from "vue-router";

import { getAccountPage, getAliasPage } from "../api/admin.js";
import { apiRequest } from "../api/client.js";
import { listFrom } from "../api/helpers.js";
import { useI18n } from "../i18n/index.js";
import { useAuth } from "../stores/auth.js";
import { useTheme } from "../stores/theme.js";
import { createLatestRequestGate } from "../utils/asyncState.js";
import {
  PALETTE_SEARCH_DEBOUNCE_MS,
  clearRecentPaletteVisits,
  detectTraceTargets,
  filterAccessibleRecentVisits,
  getVisibleQuickActions,
  loadRecentPaletteVisits,
  saveRecentPaletteVisit,
  searchGlossaryCommands,
} from "../utils/glossaryCommandIndex.js";
import { detectAdminBasePath } from "../utils/runtimePath.js";

const props = defineProps({
  modelValue: { type: Boolean, default: false },
});
const emit = defineEmits(["update:modelValue"]);

const router = useRouter();
const auth = useAuth();
const theme = useTheme();
const { locale, t, tt } = useI18n();
const isDark = computed(() => theme.resolvedTheme.value === "dark");
const inputRef = ref(null);
const query = ref("");
const activeIndex = ref(0);
const remoteLoading = ref(false);
const recentVisits = ref([]);
const accountResults = ref([]);
const aliasResults = ref([]);
const poolResults = ref([]);

const requestGate = createLatestRequestGate();
let debounceTimer = null;
let activeAbortController = null;
let cachedPoolClients = null;
let cachedPoolClientsPrincipal = "";

const storageScope = computed(() => ({
  username: auth.state.username || "default",
  adminPath: detectAdminBasePath(),
}));
const trimmedQuery = computed(() => String(query.value || "").trim());

function refreshRecentVisits() {
  if (!auth.isAuthenticated.value) {
    recentVisits.value = [];
    return;
  }
  recentVisits.value = loadRecentPaletteVisits(globalThis.localStorage, storageScope.value);
}

const visibleRecentVisits = computed(() =>
  filterAccessibleRecentVisits(recentVisits.value, {
    can: (perm) => auth.can(perm),
    canAccount: (accountId, perm = "view") => auth.canAccount(accountId, perm),
  }),
);

function kindLabel(kind) {
  if (kind === "account") return tt("账号", "Account");
  if (kind === "alias") return tt("邮箱", "Alias");
  if (kind === "pool") return tt("邮箱池", "Pool");
  if (kind === "trace") return tt("追踪", "Trace");
  return tt("最近", "Recent");
}

const rawCommandMatches = computed(() => {
  void locale.value;
  return searchGlossaryCommands(trimmedQuery.value, (perm) => auth.can(perm)).slice(0, trimmedQuery.value ? 8 : 12);
});
const rawTraceMatches = computed(() => {
  void locale.value;
  return trimmedQuery.value ? detectTraceTargets(trimmedQuery.value, (perm) => auth.can(perm)) : [];
});
const rawQuickActions = computed(() => {
  void locale.value;
  return getVisibleQuickActions((perm) => auth.can(perm));
});

const indexedState = computed(() => {
  void locale.value;
  let cursor = 0;
  const groups = [];
  const pushGroup = (key, label, rawItems, clearable = false) => {
    if (!rawItems.length) return;
    groups.push({
      key,
      label,
      clearable,
      items: rawItems.map((item, idx) => ({
        ...item,
        uid: `${key}-${item.id || item.key || idx}`,
        flatIndex: cursor++,
      })),
    });
  };

  if (!trimmedQuery.value) {
    pushGroup(
      "recent",
      t("cmdk.groupRecent"),
      visibleRecentVisits.value.slice(0, 4).map((r) => ({ ...r, badge: kindLabel(r.kind) })),
      true,
    );
    pushGroup(
      "quick",
      t("cmdk.groupQuick"),
      rawQuickActions.value.map((q) => ({ ...q, kind: "action", badge: tt("快捷", "Quick"), accentBadge: true })),
    );
    pushGroup(
      "portals",
      t("cmdk.groupNav"),
      rawCommandMatches.value.map((c) => ({ ...c, kind: "page", badge: c.domainLabel })),
    );
  } else {
    const matchedCommands = rawCommandMatches.value.map((c) => ({ ...c, kind: "page", badge: c.domainLabel }));
    pushGroup("commands", t("cmdk.groupNav"), matchedCommands);
    pushGroup(
      "traces",
      t("cmdk.groupTrace"),
      rawTraceMatches.value.map((tr) => ({ ...tr, kind: "trace", badge: tt("追踪", "Trace"), accentBadge: true })),
    );
    pushGroup("accounts", tt("账号列表", "Accounts"), accountResults.value);
    pushGroup("aliases", tt("隐私邮箱", "Hide My Email"), aliasResults.value);
    pushGroup("pools", tt("邮箱池项目", "Pool Projects"), poolResults.value);
  }

  return {
    groups,
    flat: groups.flatMap((g) => g.items),
  };
});

const visibleGroups = computed(() => indexedState.value.groups);
const flatEntries = computed(() => indexedState.value.flat);

function cancelPendingRemote() {
  if (debounceTimer) {
    clearTimeout(debounceTimer);
    debounceTimer = null;
  }
  if (activeAbortController) {
    activeAbortController.abort();
    activeAbortController = null;
  }
  requestGate.invalidate();
  remoteLoading.value = false;
}

async function fetchPoolClients(signal) {
  const principal = `${auth.state.id || ""}:${auth.state.username || ""}`;
  if (cachedPoolClientsPrincipal !== principal) {
    cachedPoolClients = null;
    cachedPoolClientsPrincipal = principal;
  }
  if (Array.isArray(cachedPoolClients)) return cachedPoolClients;
  const raw = await apiRequest("/pool/clients", { method: "GET", signal });
  const list = listFrom(raw?.data || raw, "clients", "items");
  if (cachedPoolClientsPrincipal === principal) {
    cachedPoolClients = Array.isArray(list) ? list : [];
    return cachedPoolClients;
  }
  return Array.isArray(list) ? list : [];
}

async function runCrossEntitySearch(keyword) {
  const ticket = requestGate.begin(keyword);
  const controller = new AbortController();
  activeAbortController = controller;
  remoteLoading.value = true;

  const canView = auth.can("view");
  const canGlobalManageKeys =
    typeof auth.canGlobal === "function"
      ? auth.canGlobal("manage_keys")
      : auth.canAccount(0, "manage_keys");
  const canApproveSignin = auth.can("approve_signin");
  const lowerKeyword = keyword.toLowerCase();

  try {
    const [accRes, aliasRes, poolRes] = await Promise.allSettled([
      canView ? getAccountPage({ query: keyword, limit: 5, signal: controller.signal }) : Promise.resolve({ items: [] }),
      canView
        ? getAliasPage("", { query: keyword, limit: 5, view: "summary", signal: controller.signal })
        : Promise.resolve({ items: [] }),
      canGlobalManageKeys ? fetchPoolClients(controller.signal) : Promise.resolve([]),
    ]);

    if (!requestGate.isCurrent(ticket, trimmedQuery.value)) return;

    const accItems = accRes.status === "fulfilled" && Array.isArray(accRes.value?.items) ? accRes.value.items : [];
    accountResults.value = accItems
      .filter((acc) => auth.canAccount(acc.id, "view"))
      .slice(0, 5)
      .map((acc) => ({
        id: `account-${acc.id}`,
        kind: "account",
        badge: tt("账号", "Account"),
        accountId: String(acc.id),
        title: acc.email || tt(`账号 #${acc.id}`, `Account #${acc.id}`),
        subtitle: [acc.accountRole === "member" ? tt("家庭子号", "Family Member") : tt("主账号", "Primary Account"), acc.notes || ""].filter(Boolean).join(" · "),
        to: { path: `/accounts/${acc.id}` },
        secondaryLabel: canApproveSignin && auth.canAccount(acc.id, "approve_signin") ? tt("登录码", "2FA Code") : "",
        secondaryTo:
          canApproveSignin && auth.canAccount(acc.id, "approve_signin")
            ? { path: "/devices", query: { account: String(acc.id) } }
            : null,
      }));

    const alItems = aliasRes.status === "fulfilled" && Array.isArray(aliasRes.value?.items) ? aliasRes.value.items : [];
    aliasResults.value = alItems
      .filter((al) => {
        const accId = al.accountId ?? al.account_id;
        return !accId || auth.canAccount(accId, "view");
      })
      .slice(0, 5)
      .map((al) => {
        const accId = al.accountId ?? al.account_id;
        return {
          id: `alias-${al.id || al.address}`,
          kind: "alias",
          badge: tt("邮箱", "Alias"),
          ...(accId ? { accountId: String(accId) } : {}),
          title: al.address,
          subtitle: [al.label || al.groupName || tt("隐私邮箱", "Hide My Email"), al.accountEmail || ""].filter(Boolean).join(" · "),
          to: { path: "/inbox", query: { ...(al.id ? { alias_id: String(al.id) } : {}), address: al.address } },
          secondaryLabel: tt("管理", "Manage"),
          secondaryTo: {
            path: "/aliases",
            query: {
              query: al.address,
              ...(accId ? { account_id: String(accId) } : {}),
            },
          },
        };
      });

    const poolItems = poolRes.status === "fulfilled" && Array.isArray(poolRes.value) ? poolRes.value : [];
    poolResults.value = poolItems
      .filter((c) => {
        const project = String(c?.project || c?.name || "").toLowerCase();
        const cid = String(c?.id ?? "").toLowerCase();
        return project.includes(lowerKeyword) || cid.includes(lowerKeyword);
      })
      .slice(0, 5)
      .map((c) => ({
        id: `pool-${c.id}`,
        kind: "pool",
        badge: tt("邮箱池", "Pool"),
        title: c.project || c.name || tt(`项目 #${c.id}`, `Project #${c.id}`),
        subtitle: `${tt("项目", "Project")} #${c.id}${c.enabled === false ? ` · ${t("common.disabled")}` : ""}`,
        to: { path: "/pool", query: { client_id: String(c.id) } },
      }));
  } finally {
    if (requestGate.isCurrent(ticket, trimmedQuery.value)) {
      remoteLoading.value = false;
    }
  }
}

watch(trimmedQuery, (next) => {
  activeIndex.value = 0;
  cancelPendingRemote();
  if (next.length < 2) {
    accountResults.value = [];
    aliasResults.value = [];
    poolResults.value = [];
    return;
  }
  debounceTimer = setTimeout(() => {
    void runCrossEntitySearch(next);
  }, PALETTE_SEARCH_DEBOUNCE_MS);
});

watch(
  () => props.modelValue,
  async (opened) => {
    if (opened) {
      refreshRecentVisits();
      activeIndex.value = 0;
      await nextTick();
      inputRef.value?.focus();
      inputRef.value?.select();
    } else {
      cancelPendingRemote();
      query.value = "";
      cachedPoolClients = null;
    }
  },
);

watch(
  () => auth.state.username,
  () => {
    refreshRecentVisits();
    cachedPoolClients = null;
  },
);

function closePalette() {
  emit("update:modelValue", false);
}
function clearQuery() {
  query.value = "";
  inputRef.value?.focus();
}
function handleClearRecent() {
  clearRecentPaletteVisits(globalThis.localStorage, storageScope.value);
  recentVisits.value = [];
  activeIndex.value = 0;
}

async function activateItem(entry) {
  if (!entry?.to) return;
  const targetTo = entry.to;
  recentVisits.value = saveRecentPaletteVisit(
    {
      key: entry.key || entry.id,
      kind: entry.kind || "page",
      title: entry.title,
      subtitle: entry.subtitle || "",
      ...(entry.accountId ? { accountId: entry.accountId } : {}),
      to: targetTo,
    },
    globalThis.localStorage,
    storageScope.value,
  );
  closePalette();
  await nextTick();
  try {
    await router.push(targetTo);
  } catch {
    // ignore duplicate navigation rejection
  }
}

async function activateSecondary(entry) {
  if (!entry?.secondaryTo) return;
  const targetTo = entry.secondaryTo;
  recentVisits.value = saveRecentPaletteVisit(
    {
      key: `${entry.id || entry.title}:secondary`,
      kind: entry.kind || "page",
      title: `${entry.title} · ${entry.secondaryLabel}`,
      subtitle: entry.subtitle || "",
      ...(entry.accountId ? { accountId: entry.accountId } : {}),
      to: targetTo,
    },
    globalThis.localStorage,
    storageScope.value,
  );
  closePalette();
  await nextTick();
  try {
    await router.push(targetTo);
  } catch {
    // ignore duplicate navigation rejection
  }
}

function handleDialogKeydown(event) {
  if (event.key === "Escape") {
    event.preventDefault();
    closePalette();
    return;
  }
  const total = flatEntries.value.length;
  if (!total) return;
  if (event.key === "ArrowDown") {
    event.preventDefault();
    activeIndex.value = (activeIndex.value + 1) % total;
  } else if (event.key === "ArrowUp") {
    event.preventDefault();
    activeIndex.value = (activeIndex.value - 1 + total) % total;
  } else if (event.key === "Enter") {
    const target = flatEntries.value[activeIndex.value] || flatEntries.value[0];
    if (target) {
      event.preventDefault();
      void activateItem(target);
    }
  }
}

function handleGlobalKeydown(event) {
  if ((event.metaKey || event.ctrlKey) && String(event.key).toLowerCase() === "k") {
    if (!auth.isAuthenticated.value) return;
    event.preventDefault();
    emit("update:modelValue", !props.modelValue);
    return;
  }
  if (props.modelValue && !event.defaultPrevented && event.key === "Escape") {
    event.preventDefault();
    closePalette();
  }
}

onMounted(() => window.addEventListener("keydown", handleGlobalKeydown));
onBeforeUnmount(() => {
  window.removeEventListener("keydown", handleGlobalKeydown);
  cancelPendingRemote();
  requestGate.deactivate();
});
</script>

<style scoped>
.cmdk-backdrop {
  position: fixed; inset: 0; z-index: 2600;
  display: flex; align-items: flex-start; justify-content: center;
  padding: min(6vh, 48px) 16px 16px;
  background: transparent;
}
.cmdk-backdrop::before {
  content: ""; position: fixed; inset: 0; z-index: 0; pointer-events: none;
  background: var(--lg-overlay-scrim, rgba(10, 18, 34, 0.46));
}
.cmdk-backdrop.is-dark::before {
  background: radial-gradient(circle at 50% 24%, rgba(8, 14, 28, 0.44), rgba(2, 6, 15, 0.64));
}
.cmdk-dialog {
  position: relative; z-index: 1;
  --lg-lens-fill: var(--lg-popper-bg);
  --lg-lens-blur: 16px;
  --lg-fallback-blur: 16px;
  width: min(700px, 100%); max-height: min(84vh, 680px);
  display: flex; flex-direction: column;
  border-radius: 20px; overflow: clip; overflow-clip-margin: border-box;
  border: 1px solid var(--lg-popper-rim);
  background: var(--lg-cmdk-bg, var(--lg-popper-bg));
  box-shadow: var(--lg-popper-shadow);
  color: var(--lg-text-strong);
}
.cmdk-search-bar {
  display: flex; align-items: center; gap: 10px; padding: 14px 20px;
  border-bottom: 1px solid rgba(148, 172, 206, 0.30);
  background: rgba(255, 255, 255, 0.16);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.50);
}
.is-dark .cmdk-search-bar {
  border-bottom-color: rgba(148, 197, 255, 0.22);
  background: rgba(10, 17, 31, 0.24);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.14);
}
.cmdk-search-bar__icon { font-size: 18px; color: var(--lg-text-subtle); flex-shrink: 0; }
.cmdk-search-bar__input {
  flex: 1; min-width: 0; padding-right: 10px; border: 0; outline: none; background: transparent;
  color: var(--lg-text-strong); font-size: 14.5px; font-weight: 600; line-height: 1.4;
  text-overflow: ellipsis;
}
.cmdk-search-bar__input::placeholder { color: var(--lg-text-subtle); font-weight: 500; }
.cmdk-loading-tag { font-size: 12px; color: var(--primary, #2563eb); white-space: nowrap; }
.cmdk-clear-btn, .cmdk-link-btn {
  border: 0; background: transparent; color: var(--lg-text-subtle);
  font-size: 12px; font-weight: 600; cursor: pointer; padding: 2px 6px; border-radius: 6px;
}
.cmdk-clear-btn:hover, .cmdk-link-btn:hover {
  color: var(--primary, #2563eb); background: var(--primary-soft, rgba(37, 99, 235, 0.12));
}
.cmdk-kbd {
  font-size: 11px; font-weight: 600; padding: 2px 6px; border-radius: 6px;
  border: 1px solid rgba(148, 172, 206, 0.44); background: rgba(255, 255, 255, 0.46);
  color: var(--lg-text-body); cursor: pointer;
}
.is-dark .cmdk-kbd {
  border-color: rgba(148, 184, 255, 0.24); background: rgba(15, 23, 42, 0.52);
}
.cmdk-results {
  flex: 1; overflow-y: auto; padding: 10px 16px 14px;
  background: transparent;
}
.cmdk-section + .cmdk-section { margin-top: 10px; }
.cmdk-section__head {
  display: flex; align-items: center; justify-content: space-between;
  padding: 2px 8px 4px; font-size: 11px; font-weight: 700; letter-spacing: 0.03em;
  color: var(--lg-text-subtle);
}
.cmdk-section__items { display: flex; flex-direction: column; gap: 2px; }
@media (min-width: 640px) {
  .cmdk-section--grid .cmdk-section__items {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 4px 8px;
  }
}
.cmdk-item {
  width: 100%; display: flex; align-items: center; justify-content: space-between; gap: 8px;
  padding: 8px 10px; border: 0; border-radius: 10px; background: transparent;
  text-align: left; cursor: pointer; color: inherit;
  transition: background-color 0.14s ease, box-shadow 0.14s ease;
}
.cmdk-item:hover {
  background: rgba(255, 255, 255, 0.38);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.62);
}
.is-dark .cmdk-item:hover {
  background: rgba(46, 78, 134, 0.24);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.10);
}
.cmdk-item.is-active {
  background: linear-gradient(135deg, rgba(255, 255, 255, 0.66), rgba(226, 238, 255, 0.54));
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.85), inset 0 0 0 1px rgba(37, 99, 235, 0.28);
}
.is-dark .cmdk-item.is-active {
  background: linear-gradient(135deg, rgba(37, 68, 122, 0.48), rgba(24, 42, 78, 0.40));
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.22), inset 0 0 0 1px rgba(114, 180, 255, 0.34);
}
.cmdk-item__main { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; min-width: 0; }
.cmdk-item__badge {
  display: inline-flex; align-items: center; padding: 1px 7px; border-radius: 8px;
  font-size: 11px; font-weight: 700; background: rgba(255, 255, 255, 0.52);
  color: var(--lg-text-body); flex-shrink: 0;
}
.is-dark .cmdk-item__badge { background: rgba(30, 41, 59, 0.66); }
.cmdk-item__badge--accent {
  background: var(--primary-soft, rgba(37, 99, 235, 0.18)); color: var(--primary, #2563eb);
}
.cmdk-item__title {
  font-size: 14px; font-weight: 600; color: var(--lg-text-strong);
}
.cmdk-item__alias-hint {
  font-size: 11px; padding: 1px 6px; border-radius: 6px;
  background: rgba(245, 158, 11, 0.16); color: var(--lg-warn-fg);
}
.cmdk-item__sub {
  font-size: 12px; color: var(--lg-text-body);
  overflow: hidden; text-overflow: ellipsis; white-space: nowrap; max-width: 100%;
}
.cmdk-item__actions { display: inline-flex; align-items: center; gap: 8px; flex-shrink: 0; }
.cmdk-sub-action {
  padding: 2px 8px; border-radius: 8px; border: 1px solid rgba(148, 172, 206, 0.44);
  background: rgba(255, 255, 255, 0.48); color: var(--primary, #2563eb);
  font-size: 11px; font-weight: 600; cursor: pointer;
}
.is-dark .cmdk-sub-action {
  background: rgba(15, 23, 42, 0.52); border-color: rgba(148, 184, 255, 0.28);
}
.cmdk-sub-action:hover { background: var(--primary-soft, rgba(37, 99, 235, 0.18)); }
.cmdk-item__enter { font-size: 12px; color: var(--lg-text-subtle); flex-shrink: 0; }
.cmdk-empty { padding: 28px 16px; text-align: center; color: var(--lg-text-body); }
.cmdk-empty p { margin: 0 0 6px; font-size: 14px; font-weight: 600; color: var(--lg-text-strong); }
.cmdk-empty span { font-size: 12px; }
.cmdk-footer {
  display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 10px;
  padding: 8px 20px; border-top: 1px solid rgba(148, 172, 206, 0.28);
  background: rgba(255, 255, 255, 0.14); font-size: 11px; font-weight: 600; color: var(--lg-text-subtle);
}
.is-dark .cmdk-footer {
  border-top-color: rgba(148, 197, 255, 0.18); background: rgba(10, 17, 31, 0.22);
}
.cmdk-footer kbd {
  padding: 1px 5px; border-radius: 4px;
  border: 1px solid var(--border-subtle, rgba(148, 163, 184, 0.34)); font-family: inherit;
}
@media screen and (max-width: 1100px) {
  /* Single-layer plain rgba scrim on ::before avoids double-stacking dark backdrops and WebKit radial-gradient collapse */
  .cmdk-backdrop::before { background: rgba(10, 18, 34, 0.46); }
  .cmdk-backdrop.is-dark::before { background: rgba(2, 6, 15, 0.56); }
}
</style>
