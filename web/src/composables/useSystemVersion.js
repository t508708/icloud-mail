import { computed, inject, onScopeDispose, provide, ref, shallowRef, watch } from "vue";

import {
  SYSTEM_VERSION_PATH,
  checkSystemVersion,
  getSystemVersion,
  performSystemVersionUpdate,
  rollbackSystemVersionUpdate,
  updateSystemVersionConfig,
} from "../api/admin/systemVersion.js";
import { onSwrRevalidate } from "../api/client.js";
import { t } from "../i18n/index.js";
import { useAuth } from "../stores/auth.js";

const versionKey = Symbol("systemVersion");

export function useSystemVersion() {
  return inject(versionKey);
}

export function provideSystemVersion() {
  const auth = useAuth();
  const globalGrant = (permission) => auth.canAccount(0, permission)
    && Object.keys(auth.state.accountPermissions || {}).every((id) => auth.canAccount(id, permission));
  const visible = computed(() => globalGrant("view"));
  const dialogOpen = ref(false);
  const session = ref(0);
  const version = shallowRef(null);
  const busy = ref("");
  const error = shallowRef(null);
  const notice = ref("");
  let controller;

  const canConfigure = computed(() =>
    visible.value && globalGrant("manage_keys") && version.value?.can_configure === true,
  );
  const canManage = computed(() =>
    canConfigure.value && version.value?.can_manage === true
    && version.value.build_mode === "binary",
  );
  const canUpdate = computed(() =>
    canManage.value && version.value.can_self_update && version.value.has_update
    && !version.value.need_restart && !!version.value.latest_version && !!version.value.remote_url,
  );
  const canRollback = computed(() => canManage.value && version.value.has_rollback);

  async function run(action, request, successKey = "") {
    if (!visible.value || busy.value) return;
    const current = new AbortController();
    controller = current;
    busy.value = action;
    error.value = null;
    notice.value = "";
    try {
      const result = await request(auth.state.csrfToken, current.signal);
      if (current.signal.aborted) return;
      if (!result?.current_version) throw new Error(t("errors.invalidResponse"));
      version.value = result;
      notice.value = successKey;
    } catch (err) {
      if (current.signal.aborted) return;
      if (err.status === 401 || err.status === 403) version.value = null;
      error.value = err;
    } finally {
      if (!current.signal.aborted) {
        busy.value = "";
        controller = null;
      }
    }
  }

  function load() {
    return run("load", (_, signal) => getSystemVersion({ signal }));
  }

  function check() {
    return run("check", checkSystemVersion);
  }

  function save(remoteUrl) {
    if (!canConfigure.value) return;
    return run("save", (token, signal) => updateSystemVersionConfig(remoteUrl, token, signal),
      remoteUrl.trim() ? "systemVersion.saved" : "systemVersion.restored");
  }

  function install(action, confirmed) {
    if (confirmed !== version.value) return;
    if (action === "update" && canUpdate.value) {
      return run(action, (token, signal) => performSystemVersionUpdate(confirmed, token, signal));
    }
    if (action === "rollback" && canRollback.value) {
      return run(action, rollbackSystemVersionUpdate);
    }
  }

  function openDialog() {
    if (!visible.value) return;
    dialogOpen.value = true;
    void load();
  }

  // Clear the old identity synchronously. Fetch only after applySession has set all fields.
  watch([
    () => auth.state.id, () => auth.state.username, () => auth.state.csrfToken,
    () => auth.state.role, () => auth.state.roleTemplate, () => auth.state.permissions, visible,
  ], () => {
    controller?.abort();
    busy.value = "";
    version.value = null;
    dialogOpen.value = false;
    error.value = null;
    notice.value = "";
    session.value++;
  }, { flush: "sync" });
  watch(session, load, { immediate: true });

  const unsubscribe = onSwrRevalidate(({ path, data }) => {
    if (path !== SYSTEM_VERSION_PATH || !visible.value || busy.value || !data?.current_version) return;
    version.value = data;
  });
  onScopeDispose(() => {
    controller?.abort();
    unsubscribe();
  });

  const state = {
    visible, dialogOpen, session, version, busy, error, notice,
    canConfigure, canUpdate, canRollback, load, check, save, install, openDialog,
  };
  provide(versionKey, state);
  return state;
}
