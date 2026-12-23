<template>
  <Teleport v-if="activeType && row" to="body">
    <div
      :id="`alias-shared-popover-${activeType}-${row.id}`"
      ref="popoverEl"
      tabindex="-1"
      class="alias-shared-popover"
      :class="`alias-shared-popover--${activeType}`"
      :role="activeType === 'group' ? 'listbox' : 'menu'"
      :aria-label="
        activeType === 'group'
          ? t('aliasesSec.rows.selectGroupAria')
          : t('aliasesSec.rows.moreActionsBtn')
      "
      :style="floatingStyle"
      data-testid="alias-shared-popover"
      :data-popover-type="activeType"
      :data-alias-id="row.id"
      @keydown="handlePopoverKeydown"
    >
      <template v-if="activeType === 'group'">
        <button
          type="button"
          role="option"
          class="alias-shared-popover__item"
          :class="{ 'is-selected': currentGroupValue === '' }"
          :aria-selected="currentGroupValue === '' ? 'true' : 'false'"
          :disabled="!canManageGroups || Boolean(movingAliasIds[row.id])"
          data-group-option=""
          @click="selectGroup('')"
        >
          <span class="alias-shared-popover__label">{{ t("aliasesSec.rows.ungrouped") }}</span>
          <span v-if="currentGroupValue === ''" class="alias-shared-popover__check" aria-hidden="true">✓</span>
        </button>
        <button
          v-for="group in groups"
          :key="group.id"
          type="button"
          role="option"
          class="alias-shared-popover__item"
          :class="{ 'is-selected': currentGroupValue === String(group.id) }"
          :aria-selected="currentGroupValue === String(group.id) ? 'true' : 'false'"
          :disabled="!canManageGroups || Boolean(movingAliasIds[row.id])"
          :data-group-option="String(group.id)"
          @click="selectGroup(String(group.id))"
        >
          <span class="alias-shared-popover__label">{{ formatGroupLabel(group.name) }}</span>
          <span
            v-if="currentGroupValue === String(group.id)"
            class="alias-shared-popover__check"
            aria-hidden="true"
          >✓</span>
        </button>
      </template>

      <template v-else-if="activeType === 'more'">
        <button
          v-if="isAliasReceiveAvailable(row)"
          type="button"
          role="menuitem"
          class="alias-shared-popover__item"
          data-action="open-inbox-page"
          @click="openAliasInbox(row)"
        >
          <span class="alias-shared-popover__label">{{ t("aliasesSec.rows.openOtpPage") }}</span>
        </button>

        <button
          v-if="!isAliasConfirmationPending(row)"
          type="button"
          role="menuitem"
          class="alias-shared-popover__item"
          data-action="open-share-dialog"
          @click="triggerAction('open-share-dialog', row)"
        >
          <el-icon class="alias-shared-popover__icon"><Share /></el-icon>
          <span class="alias-shared-popover__label">{{ t("aliasesSec.rows.shareAndDirectLink") }}</span>
        </button>

        <button
          v-if="isAliasShareLinkAvailable(row)"
          type="button"
          role="menuitem"
          class="alias-shared-popover__item"
          data-action="copy-share-link"
          @click="triggerAction('copy-share-link', row)"
        >
          <span class="alias-shared-popover__label">{{ t("aliasesSec.rows.copyShareLink") }}</span>
        </button>

        <button
          v-if="isAliasExportable(row)"
          type="button"
          role="menuitem"
          class="alias-shared-popover__item"
          data-action="copy-imap"
          @click="copyAliasLine(row, ALIAS_EXPORT_IMAP)"
        >
          <span class="alias-shared-popover__label">{{ t("aliasesSec.rows.copyImapCreds") }}</span>
        </button>

        <button
          v-if="isLegacyDirectLinkAvailable(row)"
          type="button"
          role="menuitem"
          class="alias-shared-popover__item"
          data-action="copy-legacy-link"
          @click="triggerAction('copy-legacy-link', row)"
        >
          <span class="alias-shared-popover__label">{{ t("aliasesSec.rows.copyLegacyLink") }}</span>
        </button>

        <button
          v-if="canEditAliasNote(row)"
          type="button"
          role="menuitem"
          class="alias-shared-popover__item is-divided"
          data-action="edit-note"
          @click="triggerAction('edit-note', row)"
        >
          <el-icon class="alias-shared-popover__icon"><EditPen /></el-icon>
          <span class="alias-shared-popover__label">{{ t("aliasesSec.rows.actionEditNote", {}, "编辑备注") }}</span>
        </button>

        <button
          v-if="!isAliasConfirmationPending(row) && canManageAccount(row.accountId)"
          type="button"
          role="menuitem"
          class="alias-shared-popover__item"
          :class="{ 'is-divided': !canEditAliasNote(row) }"
          :disabled="Boolean(togglingAliasIds[row.id])"
          data-action="toggle-enabled"
          @click="triggerAction('toggle-enabled', row)"
        >
          <span class="alias-shared-popover__label">
            {{
              (row.configuredEnabled ?? row.enabled)
                ? t("aliasesSec.rows.actionDisable")
                : t("aliasesSec.rows.actionEnable")
            }}
          </span>
        </button>

        <button
          v-if="canManageAccount(row.accountId)"
          type="button"
          role="menuitem"
          class="alias-shared-popover__item alias-shared-popover__item--danger"
          :disabled="Boolean(deletingSingleIds[row.id])"
          data-action="delete-local"
          @click="triggerAction('delete-local', row)"
        >
          <span class="alias-shared-popover__label">{{ t("aliasesSec.rows.deleteLocalRecord") }}</span>
        </button>

        <button
          type="button"
          role="menuitem"
          class="alias-shared-popover__item is-divided"
          data-action="open-account"
          @click="triggerAction('open-account', row.accountId)"
        >
          <span class="alias-shared-popover__label">{{ t("aliasesSec.rows.manageParentAccount") }}</span>
        </button>
      </template>
    </div>
  </Teleport>
</template>

<script>
export function computePopoverPosition(
  anchorRect,
  menuSize = { width: 180, height: 220 },
  viewport = { width: 1280, height: 800, offsetLeft: 0 },
  align = "start",
) {
  const gap = 6;
  const edgePad = 8;
  const vw = Math.max(320, Number(viewport?.width) || 1280);
  const vh = Math.max(240, Number(viewport?.height) || 800);
  const offsetLeft = Math.max(0, Number(viewport?.offsetLeft) || 0);
  const menuW = Math.max(120, Number(menuSize?.width) || 180);
  const menuH = Math.max(40, Number(menuSize?.height) || 220);

  const top0 = Number(anchorRect?.top) || 0;
  const bottom0 = Number(anchorRect?.bottom) || top0 + (Number(anchorRect?.height) || 30);
  const left0 = Number(anchorRect?.left) || 0;
  const right0 = Number(anchorRect?.right) || left0 + (Number(anchorRect?.width) || 132);

  let top = bottom0 + gap;
  const spaceBelow = vh - bottom0 - edgePad;
  const spaceAbove = top0 - edgePad;
  if (top + menuH > vh - edgePad && spaceAbove > spaceBelow) {
    top = Math.max(edgePad, top0 - menuH - gap);
  } else if (top + menuH > vh - edgePad) {
    top = Math.max(edgePad, vh - menuH - edgePad);
  }

  const localLeft0 = left0 - offsetLeft;
  const localRight0 = right0 - offsetLeft;
  let localLeft = align === "end" ? localRight0 - menuW : localLeft0;
  if (localLeft + menuW > vw - edgePad) {
    localLeft = vw - menuW - edgePad;
  }
  if (localLeft < edgePad) {
    localLeft = edgePad;
  }
  const left = localLeft + offsetLeft;

  return {
    top: Math.round(top),
    left: Math.round(left),
    minWidth: Math.max(140, Math.round(Number(anchorRect?.width) || 140)),
  };
}
</script>

<script setup>
import { EditPen, Share } from "@element-plus/icons-vue";
import { computed, nextTick, onBeforeUnmount, ref, shallowRef, toRaw, watch } from "vue";
import {
  isAliasConfirmationPending,
  isAliasExportable,
  isAliasReceiveAvailable,
  isAliasShareLinkAvailable,
  isLegacyDirectLinkAvailable,
} from "../../composables/aliases/aliasPredicates.js";
import * as i18nMod from "../../i18n/index.js";
import { ALIAS_EXPORT_IMAP } from "../../utils/aliasExport.js";

const _i18n =
  typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function"
    ? i18nMod.useI18n()
    : null;
const t = _i18n
  ? _i18n.t
  : (k, p = {}, fb = "") =>
      String(fb || k).replace(/\{(\w+)\}/g, (_, m) => (p && p[m] !== undefined ? p[m] : `{${m}}`));

const props = defineProps({
  activePopover: {
    type: Object,
    default: () => null,
  },
  aliases: { type: Array, default: () => [] },
  groups: { type: Array, default: () => [] },
  canManageGroups: { type: Boolean, default: true },
  movingAliasIds: { type: Object, default: () => ({}) },
  togglingAliasIds: { type: Object, default: () => ({}) },
  deletingSingleIds: { type: Object, default: () => ({}) },
  canManageAccount: { type: Function, default: () => true },
  canWriteHmeAccount: { type: Function, default: () => true },
});

const emit = defineEmits([
  "close",
  "move-alias",
  "open-account",
  "open-inbox-page",
  "open-share-dialog",
  "copy-line",
  "copy-share-link",
  "copy-legacy-link",
  "edit-note",
  "toggle-enabled",
  "delete-local",
]);

const popoverEl = shallowRef(null);
const coords = ref({ top: 0, left: 0, minWidth: 148 });

const activeType = computed(() => {
  const raw = props.activePopover?.type;
  return raw === "group" || raw === "more" ? raw : "";
});

const row = computed(() => {
  const target = props.activePopover?.row;
  if (!target?.id) return null;
  if (Array.isArray(props.aliases) && props.aliases.length > 0) {
    const live = props.aliases.find((item) => item && item.id === target.id);
    if (live) return live;
  }
  return target;
});

const currentGroupValue = computed(() =>
  row.value?.groupId == null ? "" : String(row.value.groupId),
);

const floatingStyle = computed(() => ({
  top: `${coords.value.top}px`,
  left: `${coords.value.left}px`,
  minWidth: `${activeType.value === "more" ? 188 : coords.value.minWidth}px`,
}));

function formatGroupLabel(name) {
  const raw = String(name || "").trim();
  if (!raw) return t("aliasesSec.rows.ungrouped");
  if (raw.toLowerCase() === "default") return t("aliasesSec.rows.defaultGroup");
  return raw;
}

function canEditAliasNote(alias) {
  if (!alias?.id) return false;
  return (
    props.canManageAccount(alias.accountId) ||
    props.canWriteHmeAccount(alias.accountId)
  );
}

function resolveAnchorRect() {
  const anchorEl = props.activePopover?.anchorEl;
  if (anchorEl && typeof anchorEl.getBoundingClientRect === "function") {
    return anchorEl.getBoundingClientRect();
  }
  return (
    props.activePopover?.rect || {
      top: 0,
      bottom: 32,
      left: 0,
      right: 148,
      width: 148,
      height: 32,
    }
  );
}

function updateFloatingPosition() {
  if (!activeType.value || !row.value) return;
  const anchorRect = resolveAnchorRect();
  const vw = typeof window !== "undefined" ? Number(window.innerWidth) || 1280 : 1280;
  const vh = typeof window !== "undefined" ? Number(window.innerHeight) || 800 : 800;
  const estimatedSize =
    activeType.value === "group"
      ? {
          width: Math.max(156, Number(anchorRect.width) || 140),
          height: Math.min(280, (props.groups.length + 1) * 34 + 12),
        }
      : { width: 196, height: 268 };
  const measuredRect = popoverEl.value?.getBoundingClientRect?.();
  const menuSize =
    measuredRect && measuredRect.width > 0 && measuredRect.height > 0
      ? { width: measuredRect.width, height: measuredRect.height }
      : estimatedSize;
  const nextCoords = computePopoverPosition(
    anchorRect,
    menuSize,
    { width: vw, height: vh, offsetLeft: 0 },
    activeType.value === "more" ? "end" : "start",
  );
  if (
    coords.value.top !== nextCoords.top ||
    coords.value.left !== nextCoords.left ||
    coords.value.minWidth !== nextCoords.minWidth
  ) {
    coords.value = nextCoords;
  }
}

let lastAnchorEl = null;

function focusElementSafely(el) {
  const target = el ? toRaw(el) : null;
  if (!target || typeof target.focus !== "function") return false;
  try {
    target.focus({ preventScroll: true });
  } catch {
    target.focus();
  }
  return true;
}

function collectFocusableItems(container) {
  if (!container) return [];
  if (typeof container.querySelectorAll === "function") {
    return Array.from(
      container.querySelectorAll("button.alias-shared-popover__item:not(:disabled)"),
    );
  }
  const items = [];
  const visit = (node) => {
    if (!node) return;
    if (
      node.tag === "button" &&
      String(node.props?.class || "").includes("alias-shared-popover__item") &&
      !node.props?.disabled
    ) {
      items.push(node);
    }
    for (const child of node.children || []) visit(child);
  };
  visit(container);
  return items;
}

function isSelectedItemNode(node) {
  if (!node) return false;
  if (typeof node.getAttribute === "function") {
    return node.getAttribute("aria-selected") === "true" || node.classList?.contains?.("is-selected");
  }
  return (
    node.props?.["aria-selected"] === "true" ||
    String(node.props?.class || "").split(/\s+/).includes("is-selected")
  );
}

function focusInitialPopoverItem() {
  const container = popoverEl.value;
  if (!container) return;
  const items = collectFocusableItems(container);
  if (items.length === 0) {
    focusElementSafely(container);
    return;
  }
  const preferred =
    activeType.value === "group" ? items.find((item) => isSelectedItemNode(item)) || items[0] : items[0];
  focusElementSafely(preferred);
}

function closePopover({ restoreFocus = false } = {}) {
  const anchorToFocus = restoreFocus ? props.activePopover?.anchorEl || lastAnchorEl : null;
  if (activeType.value) emit("close");
  if (anchorToFocus) {
    void nextTick(() => {
      focusElementSafely(anchorToFocus);
    });
  }
}

function selectGroup(nextValue) {
  const target = row.value;
  closePopover({ restoreFocus: true });
  if (!target || !props.canManageGroups || props.movingAliasIds[target.id]) return;
  const current = target.groupId == null ? "" : String(target.groupId);
  if (current === nextValue) return;
  emit("move-alias", target, nextValue);
}

function openAliasInbox(target) {
  closePopover({ restoreFocus: false });
  if (target) emit("open-inbox-page", target);
}

function copyAliasLine(target, format) {
  closePopover({ restoreFocus: true });
  if (target) emit("copy-line", target, format);
}

function triggerAction(eventName, payload) {
  const opensDialogOrNavigates =
    eventName === "open-share-dialog" ||
    eventName === "edit-note" ||
    eventName === "open-account" ||
    eventName === "open-inbox-page";
  closePopover({ restoreFocus: !opensDialogOrNavigates });
  emit(eventName, payload);
}

function handleOutsidePointerDown(event) {
  const target = event?.target;
  if (!target) return;
  if (popoverEl.value?.contains?.(target)) return;
  if (props.activePopover?.anchorEl?.contains?.(target)) return;
  closePopover({ restoreFocus: false });
}

function handlePopoverKeydown(event) {
  const key = event?.key;
  if (!key || !activeType.value) return;
  if (key === "Escape") {
    event.preventDefault?.();
    event.stopPropagation?.();
    closePopover({ restoreFocus: true });
    return;
  }
  if (key === "Tab") {
    event.preventDefault?.();
    closePopover({ restoreFocus: true });
    return;
  }
  if (key !== "ArrowDown" && key !== "ArrowUp" && key !== "Home" && key !== "End") {
    return;
  }
  const items = collectFocusableItems(popoverEl.value);
  if (items.length === 0) return;
  event.preventDefault?.();
  event.stopPropagation?.();
  const rawActiveEl = toRaw(
    (typeof document !== "undefined" && document?.activeElement) || event?.target || null,
  );
  const curIdx = items.findIndex((item) => toRaw(item) === rawActiveEl);
  let nextIdx = 0;
  if (key === "Home") {
    nextIdx = 0;
  } else if (key === "End") {
    nextIdx = items.length - 1;
  } else if (key === "ArrowDown") {
    nextIdx = curIdx < 0 ? 0 : (curIdx + 1) % items.length;
  } else if (key === "ArrowUp") {
    nextIdx = curIdx <= 0 ? items.length - 1 : curIdx - 1;
  }
  focusElementSafely(items[nextIdx]);
}

function handleEscapeKey(event) {
  if (!activeType.value) return;
  if (event?.key === "Escape") {
    event.preventDefault?.();
    closePopover({ restoreFocus: true });
    return;
  }
  if (
    (event?.key === "ArrowDown" || event?.key === "ArrowUp") &&
    popoverEl.value &&
    typeof document !== "undefined" &&
    !popoverEl.value.contains?.(document.activeElement)
  ) {
    handlePopoverKeydown(event);
  }
}

function handleWindowScroll(event) {
  const target = event?.target;
  if (target && popoverEl.value && (target === popoverEl.value || popoverEl.value.contains?.(target))) {
    return;
  }
  closePopover({ restoreFocus: false });
}

function handleWindowResize() {
  closePopover({ restoreFocus: false });
}

let listenersAttached = false;
function attachGlobalListeners() {
  if (listenersAttached || typeof window === "undefined") return;
  listenersAttached = true;
  if (typeof document !== "undefined") {
    document.addEventListener("pointerdown", handleOutsidePointerDown, true);
  }
  window.addEventListener("keydown", handleEscapeKey);
  window.addEventListener("resize", handleWindowResize, { passive: true });
  window.addEventListener("scroll", handleWindowScroll, { capture: true, passive: true });
}

function detachGlobalListeners() {
  if (!listenersAttached || typeof window === "undefined") return;
  listenersAttached = false;
  if (typeof document !== "undefined") {
    document.removeEventListener("pointerdown", handleOutsidePointerDown, true);
  }
  window.removeEventListener("keydown", handleEscapeKey);
  window.removeEventListener("resize", handleWindowResize);
  window.removeEventListener("scroll", handleWindowScroll, true);
}

watch(
  () => [activeType.value, row.value?.id, props.activePopover?.anchorEl, props.activePopover?.rect],
  async ([type, id, anchorEl]) => {
    if (type && id) {
      lastAnchorEl = anchorEl || lastAnchorEl;
      updateFloatingPosition();
      attachGlobalListeners();
      await nextTick();
      updateFloatingPosition();
      focusInitialPopoverItem();
    } else {
      lastAnchorEl = null;
      detachGlobalListeners();
    }
  },
  { immediate: true },
);

onBeforeUnmount(() => {
  detachGlobalListeners();
});
</script>

<style scoped>
.alias-shared-popover {
  position: fixed;
  z-index: 2600;
  display: flex;
  flex-direction: column;
  gap: 2px;
  max-width: 260px;
  max-height: 288px;
  overflow-y: auto;
  padding: 6px;
  border-radius: 12px;
  border: 1px solid var(--lg-carrier-border, var(--lg-popper-rim, var(--border)));
  background: var(--lg-popper-bg, var(--lg-static-overlay, var(--surface)));
  -webkit-backdrop-filter: none;
  backdrop-filter: none;
  box-shadow: var(--lg-popper-shadow, 0 14px 34px rgba(15, 23, 42, 0.14));
  color: var(--lg-text-strong, var(--text));
}

.alias-shared-popover__item {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  padding: 7px 10px;
  border: 0;
  border-radius: 8px;
  background: transparent;
  color: var(--lg-text-strong, var(--text));
  font-family: inherit;
  font-size: 13px;
  line-height: 1.35;
  text-align: left;
  cursor: pointer;
}

.alias-shared-popover__item.is-divided {
  margin-top: 4px;
  position: relative;
}

.alias-shared-popover__item.is-divided::before {
  content: "";
  position: absolute;
  top: -3px;
  left: 6px;
  right: 6px;
  border-top: 1px solid var(--lg-row-border, var(--border));
}

.alias-shared-popover__item:hover:not(:disabled),
.alias-shared-popover__item:focus-visible:not(:disabled) {
  background: var(--lg-row-hover-bg, var(--lg-table-row-hover-bg, var(--row-hover)));
  color: var(--lg-text-strong, var(--text));
  outline: none;
}

.alias-shared-popover__item.is-selected {
  color: var(--primary);
  background: var(--primary-soft);
  font-weight: 600;
}

.alias-shared-popover__item--danger:not(:disabled) {
  color: var(--danger);
}

.alias-shared-popover__item:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}

.alias-shared-popover__icon {
  flex: 0 0 auto;
  font-size: 14px;
}

.alias-shared-popover__label {
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.alias-shared-popover__check {
  flex: 0 0 auto;
  font-size: 12px;
  color: var(--primary);
}
</style>
