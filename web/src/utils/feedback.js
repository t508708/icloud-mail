import { ElMessage, ElNotification } from "element-plus";
import { tt } from "../i18n/index.js";
import { resolveActionableApiErrorMessage } from "./twoFactorCopy.js";

export function successMessage(message, duration = 2400) {
  ElMessage({ type: "success", message, duration });
}

export function formatErrorDetails(error) {
  const d = error?.details;
  if (!d || typeof d !== "object") return "";
  const parts = [];
  if (d.precondition_check) parts.push(`precondition=${d.precondition_check}`);
  if (d.stage) parts.push(`stage=${d.stage}`);
  if (d.upstream_status) parts.push(`status=${d.upstream_status}`);
  if (d.apple_error_code) parts.push(`apple_code=${d.apple_error_code}`);
  if (d.apple_message) parts.push(`apple_msg=${d.apple_message}`);
  if (d.summary) parts.push(`reason=${d.summary}`);
  if (d.originating_system) parts.push(`sys=${d.originating_system}`);
  if (d.transport) parts.push(`transport=${d.transport}`);
  return parts.join(" · ");
}

export function showRequestError(error, fallback) {
  const resolvedFallback = fallback ?? tt("请求处理失败，请稍后重试。", "Request failed. Please try again.");
  const requestId = error?.requestId || "";
  const details = formatErrorDetails(error);
  const lines = [];
  if (details) lines.push(tt("诊断：{details}", "Details: {details}", { details }));
  if (requestId) lines.push(tt("请求编号：{id}", "Request ID: {id}", { id: requestId }));
  ElNotification({
    type: "error",
    title: resolveActionableApiErrorMessage(error, resolvedFallback),
    message: lines.join(" | "),
    duration: 5000,
  });
}

export function confirmationCancelled(error) {
  return error === "cancel" || error === "close";
}
