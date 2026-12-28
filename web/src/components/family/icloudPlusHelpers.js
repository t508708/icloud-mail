import { t, tt } from "../../i18n/index.js";

export const BYTES_50GB = 50 * 1024 ** 3;

export function isZeroStoreBalance(display) {
  const text = String(display ?? "").trim();
  if (!text || text.includes("-") || text.includes("\u2212")) return false;
  const digits = text.replace(/\D/g, "");
  return /^0+$/.test(digits);
}

export function resolveStoreBalancePresentation(overview) {
  const session = overview?.storeSession;
  if (session?.status !== "authenticated") {
    return {
      state: "unauthenticated", tagType: "info", display: "", compactLabel: "",
      detailLabel: tt("连接商店后可见", "Connect Store to view"), isZero: false, observedAt: null,
    };
  }
  const display = String(overview.balanceDisplay ?? session.balanceDisplay ?? "").trim();
  const observedAt = overview.balanceObservedAt === undefined
    ? session.balanceObservedAt ?? null
    : overview.balanceObservedAt;
  if (!(overview.balanceKnown ?? session.balanceKnown) || !display) {
    return {
      state: "pending", tagType: "warning", display: "", isZero: false, observedAt,
      compactLabel: tt("余额：待同步", "Balance: Pending sync"),
      detailLabel: tt("待同步（重新连接商店获取）", "Pending sync (re-connect Store)"),
    };
  }
  const isZero = isZeroStoreBalance(display);
  return {
    state: isZero ? "zero" : "positive",
    tagType: isZero ? "info" : "success",
    display, isZero, observedAt,
    compactLabel: isZero
      ? tt("余额：{v}（无余额）", "Balance: {v} (Zero)", { v: display })
      : tt("余额：{v}", "Balance: {v}", { v: display }),
    detailLabel: isZero ? tt("{v}（无余额）", "{v} (Zero balance)", { v: display }) : display,
  };
}

const STOREFRONT_MAP = {
  143441: { zh: "美国", en: "United States", currency: "USD" },
  143465: { zh: "中国大陆", en: "China Mainland", currency: "CNY" },
  143463: { zh: "中国香港", en: "Hong Kong", currency: "HKD" },
  143470: { zh: "中国台湾", en: "Taiwan", currency: "TWD" },
  143515: { zh: "中国澳门", en: "Macao", currency: "MOP" },
  143462: { zh: "日本", en: "Japan", currency: "JPY" },
  143466: { zh: "韩国", en: "South Korea", currency: "KRW" },
  143464: { zh: "新加坡", en: "Singapore", currency: "SGD" },
  143444: { zh: "英国", en: "United Kingdom", currency: "GBP" },
  143455: { zh: "加拿大", en: "Canada", currency: "CAD" },
  143460: { zh: "澳大利亚", en: "Australia", currency: "AUD" },
  143443: { zh: "德国", en: "Germany", currency: "EUR" },
  143442: { zh: "法国", en: "France", currency: "EUR" },
  143480: { zh: "土耳其", en: "Türkiye", currency: "TRY" },
  143561: { zh: "尼日利亚", en: "Nigeria", currency: "NGN" },
  143473: { zh: "马来西亚", en: "Malaysia", currency: "MYR" },
  143475: { zh: "泰国", en: "Thailand", currency: "THB" },
  143474: { zh: "菲律宾", en: "Philippines", currency: "PHP" },
  143467: { zh: "印度", en: "India", currency: "INR" },
  143503: { zh: "巴西", en: "Brazil", currency: "BRL" },
};

const REGION_NAME_MAP = {
  US: { zh: "美国", en: "United States" },
  CN: { zh: "中国大陆", en: "China Mainland" },
  HK: { zh: "中国香港", en: "Hong Kong" },
  TW: { zh: "中国台湾", en: "Taiwan" },
  MO: { zh: "中国澳门", en: "Macao" },
  JP: { zh: "日本", en: "Japan" },
  KR: { zh: "韩国", en: "South Korea" },
  SG: { zh: "新加坡", en: "Singapore" },
  GB: { zh: "英国", en: "United Kingdom" },
  CA: { zh: "加拿大", en: "Canada" },
  AU: { zh: "澳大利亚", en: "Australia" },
  DE: { zh: "德国", en: "Germany" },
  FR: { zh: "法国", en: "France" },
  TR: { zh: "土耳其", en: "Türkiye" },
  NG: { zh: "尼日利亚", en: "Nigeria" },
  MY: { zh: "马来西亚", en: "Malaysia" },
  TH: { zh: "泰国", en: "Thailand" },
  PH: { zh: "菲律宾", en: "Philippines" },
  IN: { zh: "印度", en: "India" },
  BR: { zh: "巴西", en: "Brazil" },
};

export function resolveFriendlyStoreRegion(ov) {
  if (!ov) return "";
  const regionCode = String(ov.storefrontRegion || "").toUpperCase();
  const sfPrefix = String(ov.storeSession?.storeFront || "").split(/[-,]/)[0].trim();
  const mappedSf = STOREFRONT_MAP[sfPrefix];
  const mappedReg = REGION_NAME_MAP[regionCode];
  const currency =
    ov.storefrontCurrency ||
    ov.storeSession?.currency ||
    ov.plans?.currency ||
    mappedSf?.currency ||
    "";
  const name = mappedReg
    ? tt(mappedReg.zh, mappedReg.en)
    : mappedSf
      ? tt(mappedSf.zh, mappedSf.en)
      : regionCode || "";
  if (name && currency) return `${name} (${currency})`;
  return name || currency || "";
}

export function formatBytes(bytes) {
  const n = Number(bytes) || 0;
  if (n <= 0) return "0 B";
  const tb = 1024 ** 4;
  const gb = 1024 ** 3;
  const mb = 1024 ** 2;
  if (n >= tb) return `${(n / tb).toFixed(n % tb === 0 ? 0 : 1)} TB`;
  if (n >= gb) return `${(n / gb).toFixed(n % gb === 0 ? 0 : 1)} GB`;
  if (n >= mb) return `${Math.round(n / mb)} MB`;
  return `${n} B`;
}

export function formatPlanPrice(plan) {
  const amount = ((Number(plan?.priceMinor) || 0) / 100).toFixed(2);
  if (plan?.currency === "CNY") return `¥${amount}`;
  if (plan?.currency === "USD") return `$${amount}`;
  if (plan?.currency === "HKD") return `HK$${amount}`;
  return `${plan?.currency || ""} ${amount}`.trim();
}

export function resolveBillingStatusDisplay({
  overview,
  hasActivePaidEntitlement = false,
  isUsingFamilySharedStorage = false,
  isScheduledDowngradeToFree = false,
} = {}) {
  const raw = String(
    overview?.subscription?.billingStatus || overview?.billingStatus || "",
  )
    .trim()
    .toLowerCase();

  if (
    isUsingFamilySharedStorage ||
    raw === "family_shared" ||
    raw === "shared" ||
    raw.includes("家庭共享") ||
    raw.includes("shared via family")
  ) {
    return {
      code: "family_shared",
      type: "success",
      label: t("accountsSec.icloudPlus.billingFamilyShared"),
    };
  }
  if (
    raw === "pending" ||
    raw === "retry" ||
    raw === "billing_retry" ||
    raw === "grace_period" ||
    raw.includes("宽限期") ||
    raw.includes("grace period")
  ) {
    return {
      code: "pending",
      type: "warning",
      label: t("accountsSec.icloudPlus.billingPending"),
    };
  }
  if (raw === "expired" || raw === "lapsed" || raw.includes("已过期")) {
    return {
      code: "expired",
      type: "danger",
      label: t("accountsSec.icloudPlus.billingExpired"),
    };
  }
  if (
    raw === "expiring" ||
    raw === "cancelled" ||
    raw === "canceled" ||
    isScheduledDowngradeToFree
  ) {
    return {
      code: "expiring",
      type: "warning",
      label: t("accountsSec.icloudPlus.billingExpiring"),
    };
  }
  if (
    raw === "active" ||
    raw.includes("正常有效") ||
    overview?.subscription?.present ||
    hasActivePaidEntitlement
  ) {
    return {
      code: "active",
      type: "success",
      label: t("accountsSec.icloudPlus.billingActive"),
    };
  }
  return {
    code: "free",
    type: "info",
    label: t("accountsSec.icloudPlus.billingFree"),
  };
}

export function attemptActionLabel(action) {
  if (action === "cancel_auto_renew") return t("accountsSec.icloudPlus.downgradeFreeBtn");
  if (action === "resume_auto_renew") return t("accountsSec.icloudPlus.resume50Btn");
  return tt("开通 50 GB 订阅", "Subscribe 50 GB");
}

export function attemptStateLabel(state) {
  return (
    {
      completed: tt("已完成", "Completed"),
      verification_pending: tt("核验中（请勿重复提交）", "Verifying (do not resubmit)"),
      unknown: tt("待人工核验", "Needs Manual Check"),
      pending: tt("处理中", "Processing"),
      failed: tt("失败", "Failed"),
    }[state] || state || "-"
  );
}

export function attemptTagType(state) {
  if (state === "completed") return "success";
  if (state === "verification_pending" || state === "pending" || state === "unknown") return "warning";
  if (state === "failed") return "danger";
  return "info";
}

export function resolveStorageQuotaAlert(storage, { isPoolSharedCaliber = false } = {}) {
  if (!storage || !storage.available) return null;
  const total = Number(storage.totalBytes) || 0;
  const used = Number(storage.usedBytes) || 0;
  const overQuota = Boolean(storage.overQuota) || (total > 0 && used >= total);
  if (overQuota) {
    return {
      code: "ICLOUD_STORAGE_FULL",
      type: "error",
      title: isPoolSharedCaliber
        ? tt(
            "[ICLOUD_STORAGE_FULL] 家庭共享 iCloud 存储空间已满，所有成员可能无法接收新邮件",
            "[ICLOUD_STORAGE_FULL] Family shared iCloud storage is full; members may not receive new emails",
          )
        : tt(
            "[ICLOUD_STORAGE_FULL] iCloud 存储空间已满，Apple 将拒收新邮件",
            "[ICLOUD_STORAGE_FULL] iCloud storage is full; Apple will reject incoming emails",
          ),
      description: tt(
        "请先清理 iCloud 云盘/照片/邮件空间或升级 iCloud+ 套餐后，再让发件方重发邮件。",
        "Free up iCloud Drive/Photos/Mail space or upgrade your iCloud+ plan, then ask senders to resend.",
      ),
    };
  }
  if (total > 0 && used / total >= 0.95) {
    const pct = Math.min(100, Math.round((used / total) * 100));
    return {
      code: "ICLOUD_STORAGE_NEAR_FULL",
      type: "warning",
      title: tt(
        "iCloud 存储空间即将耗尽（已用 {pct}%），满额后将导致无法接收新邮件",
        "iCloud storage is almost full ({pct}% used); incoming emails will bounce once full",
        { pct },
      ),
      description: tt(
        "建议提前清理冗余数据或升级更大容量套餐。",
        "Consider clearing space or upgrading to a larger storage tier soon.",
      ),
    };
  }
  return null;
}

export function resolveManualRefreshFeedback(res) {
  if (!res || typeof res !== "object") {
    return { type: "warning", message: tt("未收到有效刷新结果，请稍后重试", "No valid refresh payload received; please retry") };
  }
  if (res.cached) {
    if (!res.storage?.available) {
      return {
        type: "warning",
        message: tt(
          "Apple 实时容量读取超时或后台仍在同步中，当前仍为本地缓存；请数秒后再次点击刷新",
          "Live Apple storage refresh timed out or is still running in the background; showing cached data. Please retry in a few seconds.",
        ),
      };
    }
    return {
      type: "warning",
      message: tt(
        "Apple 实时刷新未在等待窗口内完成，当前展示的是本地缓存快照，后台将继续回写最新数据",
        "Live refresh did not finish within the wait window; showing cached snapshot while background refresh completes.",
      ),
    };
  }
  const partialErr = res.subscription?.error || res.storage?.error || res.plans?.error;
  if (partialErr) {
    return { type: "warning", message: String(partialErr) };
  }
  if (!res.storage?.available && !res.subscription?.checked) {
    return {
      type: "info",
      message: tt(
        "已发起刷新，但 Apple 暂未返回实时容量数据，请确认设备原生登录有效后重试",
        "Refresh finished without live quota data; verify native device sign-in and retry.",
      ),
    };
  }
  return {
    type: "success",
    message: tt("套餐与存储状态已实时刷新", "Plan and storage status refreshed live"),
  };
}
