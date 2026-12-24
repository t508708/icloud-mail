<template>
  <div
    ref="rootEl"
    class="virtual-data-table lg-tabular"
    :class="{
      'virtual-data-table--fill-height': fillHeight,
      'lg-surface lg-tier-2 lg-platter-card virtual-data-table--glass': glass,
    }"
    :style="containerStyle"
    :data-h-scroll="needsHorizontalScrollbar ? '1' : '0'"
    :aria-busy="loading"
  >
    <div
      v-if="showSwipeHint"
      class="virtual-data-table__swipe-hint"
      data-testid="virtual-table-swipe-hint"
    >
      {{ tt("↔ 左右滑动可查看全部列", "↔ Swipe horizontally for all columns") }}
    </div>
    <div class="virtual-data-table__resizer-host">
    <el-auto-resizer :on-resize="handleResize">
      <template #default="{ width, height: availableHeight }">
        <div
          v-if="width > 0 && availableHeight > 0"
          class="virtual-data-table__viewport lg-scroll-fade"
          :class="{
            'has-pinned-overflow': hasPinnedOverflow,
            'has-pinned-left-overflow': scrollLeftPinnedActive,
            'has-pinned-right-overflow': scrollRightPinnedActive,
          }"
          :data-scroll-top="scrollTopActive ? '1' : '0'"
          :data-scroll-bottom="scrollBottomActive ? '1' : '0'"
        >
          <el-table-v2
            fixed
            :columns="resolvedColumns"
            :data="data"
            :row-key="rowKey"
            :row-height="scaledRowHeight"
            :row-class="'virtual-table__row lg-table-row-solid'"
            :row-event-handlers="rowEventHandlers"
            :header-height="scaledHeaderHeight"
            :width="Math.max(Math.floor(width), 1)"
            :height="Math.max(Math.floor(availableHeight), 1)"
            @scroll="handleTableScroll"
          >
            <template #cell="scope">
              <div
                class="virtual-data-table__cell lg-tabular"
                :class="{
                  'is-center': scope.column.align === 'center',
                  'is-right': scope.column.align === 'right',
                }"
              >
                <slot name="cell" v-bind="scope" :row="scope.rowData">
                  {{ scope.cellData ?? "" }}
                </slot>
              </div>
            </template>

            <template #header-cell="scope">
              <div
                class="virtual-data-table__cell virtual-data-table__header-cell"
                :class="{
                  'is-center': scope.column.align === 'center',
                  'is-right': scope.column.align === 'right',
                }"
              >
                <slot
                  name="header-cell"
                  v-bind="scope"
                  :sort-by="sortBy"
                  :sort-order="sortOrder"
                  :on-sort-change="handleSortChange"
                >
                  <SortableColumnHeader
                    v-if="scope.column.sortableKey"
                    :label="scope.column.title ?? ''"
                    :sort-key="scope.column.sortableKey"
                    :sort-by="sortBy"
                    :sort-order="sortOrder"
                    :align="scope.column.align || 'left'"
                    @sort-change="handleSortChange"
                  />
                  <template v-else>{{ scope.column.title ?? "" }}</template>
                </slot>
              </div>
            </template>

            <template #empty>
              <slot name="empty">{{ t("poolSec.table.empty", {}, "暂无数据") }}</slot>
            </template>
          </el-table-v2>
        </div>
      </template>
    </el-auto-resizer>
    </div>

    <div
      v-if="loading"
      class="virtual-data-table__loading"
      role="status"
      aria-live="polite"
    >
      <el-icon class="is-loading" :size="20">
        <Loading />
      </el-icon>
      <span>{{ t("poolSec.table.loading", {}, "加载中…") }}</span>
    </div>
  </div>
</template>

<script setup>
import { Loading } from "@element-plus/icons-vue";
import { TableV2FixedDir } from "element-plus";
import { computed, nextTick, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, watch } from "vue";
import { useI18n } from "../i18n/index.js";
import { DENSITY_CHANGE_EVENT } from "../utils/densityPreference.js";
import SortableColumnHeader from "./SortableColumnHeader.vue";

const _i18n = useI18n();
const t = _i18n.t;
const tt =
  typeof _i18n.tt === "function"
    ? _i18n.tt
    : (zh, en) => (_i18n.isEnglish?.value ? en : zh);
const FIXED_LEFT = TableV2FixedDir?.LEFT || "left";
const SWIPE_HINT_HEIGHT = 24;

const props = defineProps({
  columns: { type: Array, required: true },
  data: { type: Array, required: true },
  rowKey: { type: [String, Number, Symbol], default: "id" },
  height: { type: Number, default: 480 },
  maxHeight: { type: Number, default: 560 },
  fillHeight: { type: Boolean, default: false },
  rowHeight: { type: Number, default: 48 },
  headerHeight: { type: Number, default: 40 },
  loading: { type: Boolean, default: false },
  glass: { type: Boolean, default: false },
  sortBy: { type: String, default: "" },
  sortOrder: { type: String, default: "" },
});

const emit = defineEmits(["sort-change", "row-click"]);

function handleSortChange(payload) {
  emit("sort-change", payload);
}

const rowEventHandlers = {
  onClick(params = {}) {
    const rowData = params?.rowData;
    emit("row-click", rowData, {
      rowData,
      rowIndex: params?.rowIndex,
      rowKey: params?.rowKey,
      event: params?.event,
    });
  },
};

const rootEl = ref(null);
const measuredWidth = ref(0);
const viewportWidth = ref(typeof window !== "undefined" ? Number(window.innerWidth) || 1440 : 1440);
const viewportMaxCap = ref(0);
const rootFontPx = ref(16);
const scale = computed(() => rootFontPx.value / 16);
const scaledRowHeight = computed(() => Math.round(props.rowHeight * scale.value));
const scaledHeaderHeight = computed(() => Math.round(props.headerHeight * scale.value));
const scaledHeight = computed(() => Math.round(props.height * scale.value));
let latestScrollTop = 0;
let latestScrollLeft = 0;
let lastAvailableHeight = Math.max(0, scaledHeight.value);
let hasResizerHeight = false;
let scrollRafId = 0;
let resizeRafId = 0;
let tableResizeRafId = 0;
let pendingTableResize = null;
let lastMeasuredViewportWidth = 0;
let lastMeasuredViewportHeight = 0;
const scrollTopActive = ref(false);
const scrollBottomActive = ref(false);
const scrollLeftPinnedActive = ref(false);
const scrollRightPinnedActive = ref(false);
const TABLE_SCROLLBAR_SIZE = 6;

function updateViewportMaxCap() {
  if (typeof window === "undefined") return;
  const vh = Number(window.innerHeight) || 0;
  const vw = Number(window.innerWidth) || 1440;
  const style = typeof document !== "undefined" ? getComputedStyle(document.documentElement) : null;
  const fontPx = parseFloat(style?.fontSize) || 16;
  if (vw === lastMeasuredViewportWidth && vh === lastMeasuredViewportHeight &&
      fontPx === rootFontPx.value && viewportMaxCap.value) return;
  lastMeasuredViewportWidth = vw;
  lastMeasuredViewportHeight = vh;
  rootFontPx.value = fontPx;
  if (viewportWidth.value !== vw) viewportWidth.value = vw;
  if (vh <= 0) return;
  const raw = style?.getPropertyValue("--admin-topbar-sticky-offset").trim() || "";
  const offset = raw.endsWith("rem") ? parseFloat(raw) * fontPx : parseFloat(raw);
  const stickyTop = Number.isFinite(offset) && offset > 0 ? offset : (vw <= 768 ? 58 : 68) * scale.value;
  let toolbarHeight = 64 * scale.value;
  if (typeof document !== "undefined" && rootEl.value) {
    const scope = rootEl.value.closest(".page-stack, .data-panel, .admin-content") || document;
    const toolbars = scope.querySelectorAll(".list-sticky-toolbar");
    for (const tb of toolbars) {
      const h = tb.getBoundingClientRect?.().height || 0;
      if (h > toolbarHeight) toolbarHeight = h;
    }
  }
  const paginationReserve = 96 * scale.value;
  const minFloor = Math.round((vw <= 768 ? 240 : 280) * scale.value);
  const nextCap = Math.max(
    minFloor,
    Math.floor(vh - stickyTop - toolbarHeight - paginationReserve),
  );
  if (viewportMaxCap.value !== nextCap) viewportMaxCap.value = nextCap;
}

let resizeListenerBound = false;

function bindResizeListener() {
  if (resizeListenerBound || typeof window === "undefined") return;
  window.addEventListener("resize", scheduleViewportMaxCap, { passive: true });
  window.addEventListener(DENSITY_CHANGE_EVENT, updateViewportMaxCap);
  resizeListenerBound = true;
}

function unbindResizeListener() {
  if (!resizeListenerBound || typeof window === "undefined") return;
  window.removeEventListener("resize", scheduleViewportMaxCap);
  window.removeEventListener(DENSITY_CHANGE_EVENT, updateViewportMaxCap);
  resizeListenerBound = false;
}

function scheduleViewportMaxCap() {
  if (resizeRafId) return;
  const raf = typeof requestAnimationFrame === "function" ? requestAnimationFrame : (fn) => setTimeout(fn, 0);
  resizeRafId = raf(() => { resizeRafId = 0; updateViewportMaxCap(); });
}

onMounted(() => {
  updateViewportMaxCap();
  bindResizeListener();
  nextTick(() => flushScrollFadeState());
});

onActivated(() => {
  bindResizeListener();
  updateViewportMaxCap();
  flushScrollFadeState();
});

onDeactivated(() => {
  cancelPendingScrollRaf();
  cancelPendingTableResize();
  if (resizeRafId && typeof cancelAnimationFrame === "function") cancelAnimationFrame(resizeRafId);
  resizeRafId = 0;
  unbindResizeListener();
});

onBeforeUnmount(() => {
  cancelPendingScrollRaf();
  cancelPendingTableResize();
  if (resizeRafId && typeof cancelAnimationFrame === "function") cancelAnimationFrame(resizeRafId);
  resizeRafId = 0;
  unbindResizeListener();
});

function computeBottomScrollable(scrollTop, availableHeight) {
  const totalBodyHeight = props.data.length * scaledRowHeight.value;
  const viewportBodyHeight = Math.max(0, Math.floor(Number(availableHeight) || 0) - scaledHeaderHeight.value);
  return totalBodyHeight - viewportBodyHeight - scrollTop > 6;
}

function cancelPendingScrollRaf() {
  if (scrollRafId && typeof cancelAnimationFrame === "function") {
    cancelAnimationFrame(scrollRafId);
  }
  scrollRafId = 0;
}

function scalePx(px, s) {
  return Math.round(px * s);
}

function resolveScaledColumnBase(column, index, s) {
  const rawKey = String(column.key ?? column.dataKey ?? index);
  const rawBaseWidth = Math.max(Number(column.width) || Number(column.minWidth) || 110, 1);
  const isSelectionCol = rawKey === "selection" || rawBaseWidth <= 56;
  const width = Math.max(scalePx(rawBaseWidth, s), 1);
  const rawMinWidth = Number(column.minWidth) || 0;
  const minWidthOverride = rawMinWidth > 0 ? Math.max(scalePx(rawMinWidth, s), 1) : 0;
  return { rawKey, isSelectionCol, width, minWidthOverride };
}

function resolveColumnMinWidth(width, minWidthOverride, fixed, s) {
  const smallCap = Math.max(scalePx(64, s), 36);
  const floorMin = Math.max(scalePx(40, s), 32);
  const defaultMin =
    width <= smallCap
      ? width
      : fixed === "right"
        ? Math.max(Math.floor(width * 0.78), scalePx(132, s))
        : Math.max(Math.floor(width * 0.58), scalePx(80, s));
  return Math.min(width, Math.max(minWidthOverride || defaultMin, floorMin));
}

const baseColumnsMinWidth = computed(() => {
  const s = scale.value;
  return props.columns.reduce((sum, column, index) => {
    const { width, minWidthOverride } = resolveScaledColumnBase(column, index, s);
    return sum + resolveColumnMinWidth(width, minWidthOverride, column.fixed, s);
  }, 0);
});

const resolvedColumns = computed(() => {
  const s = scale.value;
  const rawMeasured = Math.floor(measuredWidth.value) - TABLE_SCROLLBAR_SIZE;
  const isUltraCompact =
    viewportWidth.value <= 768 || (rawMeasured > 0 && rawMeasured <= 680);
  const hasOverflow =
    rawMeasured > 0 && baseColumnsMinWidth.value > rawMeasured + 4;
  const isNarrowFreeze =
    rawMeasured > 0 &&
    (isUltraCompact || viewportWidth.value <= 900 || rawMeasured <= 860 || hasOverflow);

  let pinnedPrimaryIdentity = false;
  let hasPinnedSelection = false;
  const columns = props.columns.map((column, index) => {
    const base = resolveScaledColumnBase(column, index, s);
    let fixed = column.fixed;
    let width = base.width;
    let minWidthOverride = base.minWidthOverride;

    if (isNarrowFreeze) {
      if (base.isSelectionCol) {
        fixed = FIXED_LEFT;
        hasPinnedSelection = true;
      } else if (!pinnedPrimaryIdentity && fixed !== "right") {
        pinnedPrimaryIdentity = true;
        fixed = FIXED_LEFT;
        if (isUltraCompact) {
          const capW = scalePx(hasPinnedSelection ? 138 : 152, s);
          width = Math.min(width, capW);
          minWidthOverride = Math.min(minWidthOverride || scalePx(120, s), capW - scalePx(8, s));
        } else if (viewportWidth.value <= 900) {
          width = Math.min(width, scalePx(184, s));
          minWidthOverride = Math.min(minWidthOverride || scalePx(152, s), scalePx(168, s));
        }
      } else if (fixed === "right" && isUltraCompact) {
        fixed = undefined;
      }
    }

    return {
      ...column,
      fixed,
      key: column.key ?? column.dataKey ?? index,
      width,
      _minWidth: resolveColumnMinWidth(width, minWidthOverride, fixed, s),
    };
  });

  const baseWidth = columns.reduce((total, column) => total + column.width, 0);
  if (rawMeasured <= 0) return columns;

  if (rawMeasured < baseWidth) {
    const deficit = baseWidth - rawMeasured;
    const shrinkCaps = columns.map((col) => Math.max(col.width - col._minWidth, 0));
    const totalShrinkable = shrinkCaps.reduce((sum, cap) => sum + cap, 0);
    if (totalShrinkable <= 0) return columns;

    const targetShrink = Math.min(deficit, totalShrinkable);
    let shrunkSoFar = 0;
    let remainingCols = shrinkCaps.filter((cap) => cap > 0).length;

    return columns.map((column, idx) => {
      const cap = shrinkCaps[idx];
      if (cap <= 0) return column;
      remainingCols -= 1;
      const delta =
        remainingCols === 0
          ? Math.min(cap, targetShrink - shrunkSoFar)
          : Math.min(cap, Math.floor((targetShrink * cap) / totalShrinkable));
      shrunkSoFar += delta;
      return { ...column, width: column.width - delta };
    });
  }

  const extraWidth = rawMeasured - baseWidth;
  const totalFlexGrow = columns.reduce(
    (total, column) => total + Math.max(Number(column.flexGrow) || 0, 0),
    0,
  );

  if (extraWidth <= 0 || totalFlexGrow <= 0) return columns;

  let allocatedWidth = 0;
  let remainingFlexColumns = columns.filter(
    (column) => (Number(column.flexGrow) || 0) > 0,
  ).length;

  return columns.map((column) => {
    const flexGrow = Math.max(Number(column.flexGrow) || 0, 0);
    if (!flexGrow) return column;

    remainingFlexColumns -= 1;
    const addition =
      remainingFlexColumns === 0
        ? extraWidth - allocatedWidth
        : Math.floor((extraWidth * flexGrow) / totalFlexGrow);
    allocatedWidth += addition;

    return { ...column, width: column.width + addition };
  });
});

const resolvedTotalWidth = computed(() =>
  resolvedColumns.value.reduce((sum, column) => sum + column.width, 0),
);

const needsHorizontalScrollbar = computed(() => {
  const avail = Math.floor(measuredWidth.value) - TABLE_SCROLLBAR_SIZE;
  return avail > 0 && resolvedTotalWidth.value > avail + 6;
});

const showSwipeHint = computed(
  () =>
    props.data.length > 0 &&
    measuredWidth.value > 0 &&
    needsHorizontalScrollbar.value,
);

const effectiveMaxHeight = computed(() => {
  const maxHeight = Math.round(props.maxHeight * scale.value);
  if (props.fillHeight && viewportMaxCap.value > 0) {
    return Math.min(maxHeight, viewportMaxCap.value);
  }
  return maxHeight;
});

const naturalHeight = computed(() => {
  const rowCount = props.data.length;
  const cap = effectiveMaxHeight.value;
  if (rowCount === 0) {
    return Math.min(cap, scaledHeaderHeight.value + Math.round(132 * scale.value));
  }
  const hintExtra = showSwipeHint.value ? SWIPE_HINT_HEIGHT : 0;
  const chromePadding = Math.round(((needsHorizontalScrollbar.value ? 16 : 6) + hintExtra) * scale.value);
  return Math.min(cap, scaledHeaderHeight.value + rowCount * scaledRowHeight.value + chromePadding);
});

const containerStyle = computed(() => ({
  height: props.fillHeight ? "100%" : `${Math.min(scaledHeight.value, naturalHeight.value)}px`,
  "--vtable-natural-height": `${naturalHeight.value}px`,
}));

const hasPinnedOverflow = computed(() => {
  const avail = Math.floor(measuredWidth.value) - TABLE_SCROLLBAR_SIZE;
  return avail > 0 && resolvedTotalWidth.value > avail;
});

function computeMaxHorizontalScroll() {
  const mainScroller = rootEl.value?.querySelector?.(
    ".el-table-v2__main .el-table-v2__body > .el-vl__window, .el-table-v2__main .el-table-v2__body > div:first-child",
  );
  if (mainScroller && mainScroller.clientWidth > 0) {
    return Math.max(0, mainScroller.scrollWidth - mainScroller.clientWidth);
  }
  const rawW = Math.floor(measuredWidth.value);
  if (rawW <= 0) return 0;
  return Math.max(0, resolvedTotalWidth.value - rawW);
}

function flushScrollFadeState() {
  cancelPendingScrollRaf();
  const nextTopActive = latestScrollTop > 6;
  if (scrollTopActive.value !== nextTopActive) {
    scrollTopActive.value = nextTopActive;
  }
  const nextBottomActive = computeBottomScrollable(latestScrollTop, lastAvailableHeight);
  if (scrollBottomActive.value !== nextBottomActive) {
    scrollBottomActive.value = nextBottomActive;
  }
  const maxScrollLeft = computeMaxHorizontalScroll();
  if (latestScrollLeft > maxScrollLeft) {
    latestScrollLeft = maxScrollLeft;
  }
  const nextLeftPinned = maxScrollLeft > 1 && latestScrollLeft > 1;
  const nextRightPinned = maxScrollLeft > 1 && latestScrollLeft < maxScrollLeft - 2;
  if (scrollLeftPinnedActive.value !== nextLeftPinned) {
    scrollLeftPinnedActive.value = nextLeftPinned;
  }
  if (scrollRightPinnedActive.value !== nextRightPinned) {
    scrollRightPinnedActive.value = nextRightPinned;
  }
}

flushScrollFadeState();

function onScrollFrame() {
  scrollRafId = 0;
  flushScrollFadeState();
}

function handleTableScroll(payload) {
  const rawTop = Number(payload?.scrollTop);
  const nextTop = Number.isFinite(rawTop) && rawTop > 0 ? rawTop : 0;
  const hasLeft = payload && Object.prototype.hasOwnProperty.call(payload, "scrollLeft");
  const rawLeft = Number(payload?.scrollLeft);
  const nextLeft = hasLeft ? (Number.isFinite(rawLeft) && rawLeft > 0 ? rawLeft : 0) : latestScrollLeft;
  if (nextTop === latestScrollTop && nextLeft === latestScrollLeft) return;
  latestScrollTop = nextTop;
  latestScrollLeft = nextLeft;
  if (typeof requestAnimationFrame === "function") {
    if (!scrollRafId) {
      scrollRafId = requestAnimationFrame(onScrollFrame);
    }
  } else {
    flushScrollFadeState();
  }
}

watch(
  () => [props.data.length, scaledRowHeight.value, scaledHeaderHeight.value, scaledHeight.value, resolvedTotalWidth.value, measuredWidth.value],
  ([len, , , nextHeight]) => {
    if (len === 0) {
      latestScrollTop = 0;
      latestScrollLeft = 0;
    }
    if (!hasResizerHeight && Number(nextHeight) > 0) {
      lastAvailableHeight = Number(nextHeight);
    }
    flushScrollFadeState();
  },
  { flush: "post" },
);

function cancelPendingTableResize() {
  if (tableResizeRafId && typeof cancelAnimationFrame === "function") {
    cancelAnimationFrame(tableResizeRafId);
  }
  tableResizeRafId = 0;
  pendingTableResize = null;
}

function flushTableResize() {
  tableResizeRafId = 0;
  const payload = pendingTableResize;
  pendingTableResize = null;
  if (!payload) return;
  let changed = false;
  const nextWidth = Number(payload.width);
  if (
    Number.isFinite(nextWidth) &&
    (measuredWidth.value === 0 ? nextWidth > 0 : Math.abs(nextWidth - measuredWidth.value) >= 1)
  ) {
    measuredWidth.value = nextWidth;
    changed = true;
  }
  const nextHeight = Number(payload.height);
  if (
    Number.isFinite(nextHeight) &&
    nextHeight > 0 &&
    (!hasResizerHeight || Math.abs(nextHeight - lastAvailableHeight) >= 1)
  ) {
    hasResizerHeight = true;
    lastAvailableHeight = nextHeight;
    changed = true;
  }
  if (!changed) return;
  updateViewportMaxCap();
  flushScrollFadeState();
  nextTick(() => flushScrollFadeState());
}

function handleResize({ width, height } = {}) {
  pendingTableResize = { width, height };
  if (typeof requestAnimationFrame === "function") {
    if (!tableResizeRafId) {
      tableResizeRafId = requestAnimationFrame(flushTableResize);
    }
  } else {
    flushTableResize();
  }
}
</script>

<style scoped>
.virtual-data-table {
  position: relative;
  display: flex;
  flex-direction: column;
  width: 100%;
  min-width: 0;
  overflow: hidden;
  font-size: 13px;
  font-variant-numeric: tabular-nums lining-nums;
}

.virtual-data-table__swipe-hint {
  flex: 0 0 auto;
  padding: 3px 12px;
  font-size: 11.5px;
  line-height: 18px;
  color: var(--lg-text-subtle, var(--text-muted, var(--text-secondary)));
  background: var(--lg-table-head-bg, var(--table-header));
  border-bottom: 1px dashed var(--lg-row-border, var(--border));
}

.virtual-data-table__resizer-host {
  flex: 1 1 0;
  min-height: 0;
  width: 100%;
}

.virtual-data-table--glass {
  border-radius: var(--lg-radius-md, 16px);
}

.virtual-data-table--fill-height {
  height: var(--vtable-natural-height) !important;
  min-height: 0;
}

.virtual-data-table__viewport {
  width: 100%;
  height: 100%;
}

/* Disable scroll-fade alpha mask on data tables so the 40px sticky header and bottom row are never faded or clipped */
.virtual-data-table__viewport.lg-scroll-fade {
  --_top-stop: 0px;
  --_bot-stop: 0px;
  -webkit-mask-image: none;
  mask-image: none;
}

.virtual-data-table__cell {
  display: flex;
  width: 100%;
  min-width: 0;
  align-items: center;
  font-variant-numeric: tabular-nums lining-nums;
}

.virtual-data-table__cell.is-center {
  justify-content: center;
}

.virtual-data-table__cell.is-right {
  justify-content: flex-end;
}

.virtual-data-table__header-cell {
  height: 100%;
  font: inherit;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.virtual-data-table__loading {
  position: absolute;
  inset: 0;
  z-index: 3;
  display: flex;
  align-items: center;
  justify-content: center;
  flex-direction: column;
  gap: 6px;
  color: var(--lg-text-body, var(--text-secondary));
  font-size: 12px;
  background: var(--loading-mask);
}

:deep(.el-table-v2) {
  --el-bg-color: transparent;
  --el-table-bg-color: transparent;
  --el-table-tr-bg-color: transparent;
  --el-table-header-bg-color: var(--lg-table-head-bg, var(--table-header));
  --el-table-row-hover-bg-color: var(--lg-table-row-hover-bg, var(--lg-row-hover-bg, var(--row-hover)));
  --el-table-border-color: var(--lg-row-border, var(--border));
  background: transparent !important;
  font-size: 13px;
  font-variant-numeric: tabular-nums lining-nums;
}

:deep(.el-table-v2__root),
:deep(.el-table-v2__main),
:deep(.el-table-v2__body),
:deep(.el-table-v2__empty) {
  background: transparent !important;
}

:deep(.el-table-v2__header-wrapper) {
  position: relative;
  z-index: 4;
  background: var(--lg-table-head-bg, var(--table-header)) !important;
}

:deep(.el-table-v2__header),
:deep(.el-table-v2__header-row) {
  background: var(--lg-table-head-bg, var(--table-header)) !important;
  border-bottom: 1px solid var(--lg-row-border, var(--border));
}

:deep(.el-table-v2__row),
:deep(.virtual-table__row) {
  background-color: var(--lg-table-row-bg, var(--lg-row-bg));
  border-bottom: 1px solid var(--lg-row-border, var(--border));
  -webkit-backdrop-filter: none !important;
  backdrop-filter: none !important;
}

:deep(.el-table-v2__row:nth-child(even)) {
  background-color: var(--lg-table-row-stripe-bg, var(--lg-table-row-bg, var(--lg-row-bg)));
}

:deep(.el-table-v2__row-cell) {
  background-color: transparent;
  -webkit-backdrop-filter: none !important;
  backdrop-filter: none !important;
}

:deep(.el-table-v2__row:hover) {
  background-color: var(--lg-table-row-hover-bg, var(--lg-row-hover-bg)) !important;
}

:deep(.el-table-v2__right),
:deep(.el-table-v2__left) {
  background: var(--lg-table-fixed-glass-bg, var(--lg-table-fixed-cell-bg));
}

:deep(.el-table-v2__right .el-table-v2__row),
:deep(.el-table-v2__left .el-table-v2__row) {
  background: transparent !important;
}

:deep(.el-table-v2__right .el-table-v2__row:hover),
:deep(.el-table-v2__left .el-table-v2__row:hover) {
  background: var(--lg-table-fixed-glass-hover-bg, var(--lg-table-row-hover-bg)) !important;
}

:deep(.el-table-v2__right) {
  z-index: 3;
  box-shadow: -6px 0 14px -6px rgb(15 23 42 / 14%);
}

:deep(.el-table-v2__left) {
  z-index: 3;
  box-shadow: 6px 0 14px -6px rgb(15 23 42 / 14%);
}

:deep(.el-table-v2__header-cell) {
  background: transparent !important;
  color: var(--lg-text-body, var(--text-secondary));
  font-size: 12px;
  font-weight: 650;
  padding: 0 12px;
}

:deep(.el-table-v2__row-cell) {
  padding: 6px 12px;
  overflow: hidden;
}

:deep(.el-table-v2__left .el-table-v2__row-cell),
:deep(.el-table-v2__left .el-table-v2__header-cell) {
  padding-left: 8px;
  padding-right: 8px;
  overflow: visible;
}

:deep(.el-table-v2__right .el-table-v2__row-cell:last-child),
:deep(.el-table-v2__right .el-table-v2__header-cell:last-child) {
  padding-right: 16px;
}
</style>
