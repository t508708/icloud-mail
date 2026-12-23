export function consumeSessionBootstrap(
  document = globalThis.document,
  now = Date.now(),
  navigationAge,
) {
  try {
    // Keep the native receiver explicit; optional calls in default parameters
    // can lose their binding when transformed for older browser targets.
    if (navigationAge === undefined) {
      const clock = globalThis.performance;
      navigationAge = clock && typeof clock.now === "function" ? clock.now() : Infinity;
    }
    const node = document?.getElementById?.("icloud-admin-session");
    if (!node) return null;
    node.remove?.();

    if (node.type !== "application/json") return null;
    const value = JSON.parse(node.textContent || "");
    const username = value?.admin?.username;
    const csrfToken = value?.csrf_token;
    const expiresAt = value?.expires_at;
    const expiry = Date.parse(expiresAt);
    if (
      typeof username !== "string" || !username.trim() ||
      typeof csrfToken !== "string" || !csrfToken.trim() ||
      typeof expiresAt !== "string" || !Number.isFinite(expiry) || expiry <= now ||
      !Number.isFinite(navigationAge) || navigationAge < 0 || navigationAge > 30000
    ) return null;

    const rawAccountPerms = value?.admin?.account_permissions;
    let accountPermissions = null;
    if (rawAccountPerms && typeof rawAccountPerms === "object" && !Array.isArray(rawAccountPerms)) {
      accountPermissions = {};
      for (const [k, v] of Object.entries(rawAccountPerms)) {
        if (Array.isArray(v)) accountPermissions[String(k)] = v.map(String);
      }
    }
    const adminId = Number(value?.admin?.id ?? 0);

    return {
      ...(Number.isInteger(adminId) && adminId > 0 ? { id: adminId } : {}),
      username,
      csrfToken,
      expiresAt,
      ...(typeof value?.admin?.role === "string" && value.admin.role ? { role: value.admin.role } : {}),
      ...(typeof value?.admin?.role_template === "string" && value.admin.role_template
        ? { roleTemplate: value.admin.role_template }
        : {}),
      ...(typeof value?.admin?.pool_client_id === "string" && value.admin.pool_client_id
        ? { poolClientId: value.admin.pool_client_id }
        : {}),
      ...(Array.isArray(value?.admin?.permissions) ? { permissions: value.admin.permissions.map(String) } : {}),
      ...(accountPermissions ? { accountPermissions } : {}),
    };
  } catch {
    return null;
  }
}
