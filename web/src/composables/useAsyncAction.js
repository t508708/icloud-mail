import { ref } from "vue";
import { ElMessageBox } from "element-plus";

import { createActionLock } from "../utils/asyncState.js";
import { confirmationCancelled, showRequestError, successMessage } from "../utils/feedback.js";

/** 可中止单飞异步请求槽：封装 seq 代际号、AbortController 取消、loading/busy 与 AbortError 忽略。 */
export function useAbortableSlot({
  isAlive = () => true,
  errorRef = null,
  busyRef = null,
  idleValue = false,
  busyValue = true,
  rejectWhenBusy = false,
} = {}) {
  const loading = busyRef || ref(idleValue);
  const error = errorRef || ref(null);
  let seq = 0;
  let abortCtrl = null;
  let externalCleanup = null;
  const clearExternal = () => { externalCleanup?.(); externalCleanup = null; };

  function abort() {
    seq += 1;
    clearExternal();
    if (abortCtrl) {
      const prev = abortCtrl;
      abortCtrl = null;
      prev.abort();
    }
    loading.value = idleValue;
  }

  async function run(
    task,
    { busy = busyValue, clearError = true, externalSignal = null, fallbackValue = undefined, guard = null, onError = null } = {},
  ) {
    if (!isAlive() || (rejectWhenBusy && loading.value !== idleValue)) return fallbackValue;
    clearExternal();
    abortCtrl?.abort();
    const ctrl = new AbortController();
    abortCtrl = ctrl;
    if (externalSignal) {
      const forward = () => ctrl.abort();
      if (externalSignal.aborted) forward();
      else {
        externalSignal.addEventListener?.("abort", forward, { once: true });
        externalCleanup = () => externalSignal.removeEventListener?.("abort", forward);
      }
    }
    const mySeq = ++seq;
    const isCurrent = () => Boolean(isAlive() && !ctrl.signal.aborted && mySeq === seq && (!guard || guard()));
    loading.value = busy;
    if (clearError) error.value = null;
    try {
      const result = await task({ signal: ctrl.signal, isCurrent });
      return isCurrent() ? result : fallbackValue;
    } catch (err) {
      if (!isCurrent() || err?.name === "AbortError") return fallbackValue;
      if (typeof onError === "function") onError(err);
      else error.value = err;
      return fallbackValue;
    } finally {
      if (abortCtrl === ctrl) { clearExternal(); abortCtrl = null; }
      if (isAlive() && mySeq === seq) loading.value = idleValue;
    }
  }

  return { loading, error, run, abort, isBusy: () => loading.value !== idleValue };
}

/** 受保护异步动作执行器：统一封装 loading、切号代际守卫、并发锁、确认弹窗与错误/成功反馈。 */
export function useAsyncAction({
  loadingRef = null,
  errorRef = null,
  lock = null,
  lockKey = "default",
  isAlive = () => true,
  confirmBox = (message, title, options) => ElMessageBox.confirm(message, title, options),
} = {}) {
  const loading = loadingRef || ref(false);
  const error = errorRef || ref(null);
  const actionLock = lock || createActionLock();
  let generation = 0;

  function reset() {
    generation += 1;
    loading.value = false;
    if (errorRef === null) error.value = null;
  }

  async function run(
    task,
    {
      guard = null,
      key = lockKey,
      useLock = false,
      beforeRun = null,
      confirm = null,
      clearError = false,
      fallbackValue = undefined,
      successText = null,
      errorFallback = null,
      onError = null,
      onFinally = null,
    } = {},
  ) {
    if (!isAlive() || (useLock && !actionLock.acquire(key))) return fallbackValue;
    const myGen = generation;
    const isCurrent = () => Boolean(isAlive() && myGen === generation && (!guard || guard()));
    if (!isCurrent()) {
      if (useLock) actionLock.release(key);
      return fallbackValue;
    }
    beforeRun?.();
    loading.value = true;
    if (clearError) error.value = null;
    try {
      if (confirm) {
        await confirmBox(confirm.message, confirm.title, confirm.options);
        if (!isCurrent()) return fallbackValue;
      }
      const result = await task({ isCurrent });
      if (!isCurrent()) return fallbackValue;
      const msg = typeof successText === "function" ? successText(result) : successText;
      if (msg) successMessage(msg);
      return result;
    } catch (err) {
      if ((confirm && confirmationCancelled(err)) || !isCurrent()) return fallbackValue;
      if (typeof onError === "function") return await onError(err, { isCurrent });
      error.value = err;
      if (errorFallback !== null) showRequestError(err, errorFallback);
      return fallbackValue;
    } finally {
      if (useLock) actionLock.release(key);
      if (isCurrent()) loading.value = false;
      onFinally?.({ isCurrent });
    }
  }

  return { loading, error, run, reset, lock: actionLock };
}
