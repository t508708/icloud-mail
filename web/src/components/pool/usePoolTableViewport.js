import { onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, shallowRef, watch } from "vue";

const tables = new Map();
const isNarrowViewport = ref(false);
let observer = null;

function updateViewport() {
  isNarrowViewport.value = window.innerWidth <= 900;
  for (const measure of tables.values()) measure();
}

function observeTable(el, measure) {
  if (!tables.size) {
    window.addEventListener("resize", updateViewport, { passive: true });
    if (typeof ResizeObserver !== "undefined") {
      observer = new ResizeObserver((entries) => {
        for (const entry of entries) tables.get(entry.target)?.();
      });
    }
  }
  tables.set(el, measure);
  isNarrowViewport.value = window.innerWidth <= 900;
  observer?.observe(el);
  measure();
}

function unobserveTable(el) {
  if (!tables.delete(el)) return;
  observer?.unobserve(el);
  if (!tables.size) {
    window.removeEventListener("resize", updateViewport);
    observer?.disconnect();
    observer = null;
  }
}

export function usePoolTableViewport() {
  const tableScrollRef = shallowRef(null);
  const hasHorizontalOverflow = ref(false);
  let active = false;
  let observed = null;

  function measureHorizontalOverflow() {
    const el = tableScrollRef.value;
    if (!active || !el) return;
    const inner = el.querySelector(".el-scrollbar__wrap") || el.querySelector(".el-table__body-wrapper") || el;
    const width = inner.clientWidth || el.clientWidth;
    hasHorizontalOverflow.value = width > 0 &&
      (inner.scrollWidth > width + 6 || el.scrollWidth > (el.clientWidth || width) + 6);
  }

  function syncTable() {
    const next = active ? tableScrollRef.value : null;
    if (observed === next) return;
    unobserveTable(observed);
    observed = next;
    if (observed) observeTable(observed, measureHorizontalOverflow);
    else hasHorizontalOverflow.value = false;
  }

  function activate() {
    if (active || typeof window === "undefined") return;
    active = true;
    syncTable();
  }
  function deactivate() {
    active = false;
    syncTable();
  }

  watch(tableScrollRef, syncTable, { flush: "post" });
  onMounted(activate);
  onActivated(activate);
  onDeactivated(deactivate);
  onBeforeUnmount(deactivate);
  return { tableScrollRef, isNarrowViewport, hasHorizontalOverflow, measureHorizontalOverflow };
}
