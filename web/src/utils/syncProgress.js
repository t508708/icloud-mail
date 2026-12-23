import { tt } from "../i18n/index.js";

const SOURCE_LABELS = Object.freeze({
  manual: ["手动同步", "Manual sync"],
  automatic: ["自动同步", "Auto sync"],
  notification: ["来信通知同步", "Push sync"],
});

const STAGE_LABELS = Object.freeze({
  queued: ["等待开始", "Queued"],
  waiting: ["等待资源", "Waiting"],
  preparing: ["准备中", "Preparing"],
  connecting: ["连接邮箱中", "Connecting"],
  authenticating: ["验证账户中", "Authenticating"],
  scanning: ["扫描邮件中", "Scanning"],
  fetching: ["拉取邮件中", "Fetching"],
  reading: ["读取邮件中", "Reading"],
  validating: ["核对状态中", "Verifying"],
  saving: ["保存结果中", "Saving"],
});

const INACTIVE_PRESENTATION = Object.freeze({
  active: false,
  label: "",
  stageLabel: "",
  percentage: null,
  indeterminate: false,
});

function normalizedToken(value) {
  return String(value ?? "")
    .trim()
    .toLowerCase()
    .replaceAll("-", "_");
}

function normalizedSource(value) {
  const source = normalizedToken(value);
  if (["automatic", "auto", "scheduled", "background"].includes(source)) {
    return "automatic";
  }
  if (source === "manual") {
    return "manual";
  }
  if (source === "notification") return "notification";
  return "";
}

export function syncProgressSourceLabel(value) {
  const pair = SOURCE_LABELS[normalizedSource(value)];
  return pair ? tt(pair[0], pair[1]) : tt("邮件同步", "Mail sync");
}

export function syncProgressStageLabel(value) {
  const pair = STAGE_LABELS[normalizedToken(value)];
  return pair ? tt(pair[0], pair[1]) : tt("同步中", "Syncing");
}

export function normalizeSyncPercentage(value) {
  if (
    value === null ||
    value === undefined ||
    value === "" ||
    typeof value === "boolean"
  ) {
    return null;
  }
  const percentage = Number(value);
  if (!Number.isFinite(percentage)) {
    return null;
  }
  return Math.min(100, Math.max(0, percentage));
}

export function syncProgressPresentation(progress) {
  if (!progress || progress.active !== true) {
    return INACTIVE_PRESENTATION;
  }

  const source = normalizedSource(progress.source);
  const stage = normalizedToken(progress.stage);
  const stageLabel = syncProgressStageLabel(stage);
  const percentage = normalizeSyncPercentage(progress.percentage);

  return {
    active: true,
    label: syncProgressSourceLabel(source),
    stageLabel,
    percentage,
    indeterminate: percentage === null,
  };
}

export function isDeviceOnlyNoReceiveAccount(item) {
  if (!item || typeof item !== "object" || Boolean(item.address)) {
    return false;
  }
  const mailboxType = String(item.mailboxType || "icloud").trim().toLowerCase();
  const receiveMode = String(item.receiveMode || "imap").trim().toLowerCase();
  return mailboxType !== "custom" && receiveMode === "none" && !item.receiverId;
}

export function isOnDemandReceiveAccount(item) {
  if (!item || typeof item !== "object" || Boolean(item.address)) {
    return false;
  }
  const mailboxType = String(item.mailboxType || "icloud").trim().toLowerCase();
  const receiveMode = String(item.receiveMode || "imap").trim().toLowerCase();
  return (
    mailboxType !== "custom" &&
    (receiveMode === "apple_native" || receiveMode === "webmail") &&
    !item.receiverId
  );
}

export function isDeviceOnlyNoReceiveAlias(item) {
  if (!item || typeof item !== "object" || !item.address) {
    return false;
  }
  const receiveMode = String(item.accountReceiveMode || "imap").trim().toLowerCase();
  return receiveMode === "none" && !item.accountReceiverId;
}

export function isOnDemandReceiveAlias(item) {
  if (!item || typeof item !== "object" || !item.address) {
    return false;
  }
  const receiveMode = String(item.accountReceiveMode || "imap").trim().toLowerCase();
  return (
    (receiveMode === "apple_native" || receiveMode === "webmail") &&
    !item.accountReceiverId
  );
}

export function effectiveItemSyncedAt(item) {
  return item?.lastSyncedAt || item?.hmeDirectorySyncedAt || null;
}

export function resolveSyncItemStatus(item, progress) {
  if (!item?.enabled) {
    return { label: tt("已停用", "Disabled"), type: "info" };
  }
  if (progress?.active) {
    const stage = String(item.syncProgress?.stage || "").toLowerCase();
    return {
      label: progress.label,
      type: stage === "queued" || stage === "waiting" ? "warning" : "primary",
    };
  }
  if (item.lastSyncStatus === "error") {
    return { label: tt("同步异常", "Sync error"), type: "danger" };
  }
  if (item.lastSyncStatus === "ok") {
    return { label: tt("正常", "Healthy"), type: "success" };
  }
  if (isDeviceOnlyNoReceiveAccount(item)) {
    if (item.hmeDirectorySynced || Number(item.aliasCount) > 0) {
      return { label: tt("已同步", "Synced"), type: "success" };
    }
    return { label: tt("待同步", "Pending"), type: "warning" };
  }
  if (isOnDemandReceiveAccount(item)) {
    if (item.hmeDirectorySynced || Number(item.aliasCount) > 0) {
      return { label: tt("已就绪", "Ready"), type: "success" };
    }
    return { label: tt("待同步", "Pending"), type: "warning" };
  }
  if (isDeviceOnlyNoReceiveAlias(item)) {
    return { label: tt("已同步", "Synced"), type: "success" };
  }
  if (isOnDemandReceiveAlias(item)) {
    return { label: tt("已就绪", "Ready"), type: "success" };
  }
  return { label: tt("待同步", "Pending"), type: "warning" };
}
