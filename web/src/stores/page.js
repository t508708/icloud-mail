import { reactive } from "vue";
import { locale, tt } from "../i18n/index.js";

const page = reactive({ title: "", subtitle: "" });
const rawHeader = {
  zhTitle: "",
  zhSubtitle: "",
  enTitle: "",
  enSubtitle: "",
  hasEn: false,
};

function applyLocalizedHeader() {
  const isEn = locale.value === "en-US";
  page.title = isEn && rawHeader.hasEn ? rawHeader.enTitle : rawHeader.zhTitle;
  page.subtitle = isEn && rawHeader.hasEn ? rawHeader.enSubtitle : rawHeader.zhSubtitle;
  if (typeof document !== "undefined") {
    const suffix = tt("iCloud 隐私邮箱", "iCloud Hide My Email");
    document.title = `${page.title ? `${page.title} - ` : ""}${suffix}`;
  }
}

export function setPageHeader(title, subtitle = "", options = null) {
  rawHeader.zhTitle = title || "";
  rawHeader.zhSubtitle = subtitle || "";
  if (options && typeof options === "object" && (options.titleEn !== undefined || options.subtitleEn !== undefined)) {
    rawHeader.hasEn = true;
    rawHeader.enTitle = options.titleEn ?? rawHeader.zhTitle;
    rawHeader.enSubtitle = options.subtitleEn ?? "";
  } else {
    rawHeader.hasEn = false;
    rawHeader.enTitle = rawHeader.zhTitle;
    rawHeader.enSubtitle = rawHeader.zhSubtitle;
  }
  applyLocalizedHeader();
}

if (typeof window !== "undefined" && typeof window.addEventListener === "function") {
  window.addEventListener("icloud:locale-change", () => {
    applyLocalizedHeader();
  });
}

export function usePageHeader() {
  return page;
}
