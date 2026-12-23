const sectionBasePaths = [
  ["cockpit", "/cockpit"],
  ["cockpit", "/dashboard"],
  ["approvals", "/approvals"],
  ["approvals", "/challenges"],
  ["tasks", "/tasks"],
  ["accounts", "/accounts"],
  ["devices", "/devices"],
  ["devices", "/trusted-devices"],
  ["family", "/family"],
  ["aliases", "/aliases"],
  ["pool", "/pool"],
  ["inbox", "/inbox"],
  ["records", "/records"],
  ["records", "/audit"],
  ["records", "/logs"],
  ["observability", "/observability"],
  ["observability", "/ops"],
  ["security", "/security"],
];

function matchesPath(path, basePath) {
  return path === basePath || path.startsWith(`${basePath}/`);
}

export function getActiveAdminSection(path) {
  const normalizedPath = String(path ?? "").split(/[?#]/, 1)[0];
  if (normalizedPath === "" || normalizedPath === "/") {
    return "cockpit";
  }

  return (
    sectionBasePaths.find(([, basePath]) =>
      matchesPath(normalizedPath, basePath),
    )?.[0] || ""
  );
}

export function canAccessInboxPortal(auth) {
  if (!auth) return false;
  return Boolean(auth.can?.("view") || auth.canAnyAccount?.("view"));
}

export function canAccessRealtimeInboxMail(auth) {
  if (!canAccessInboxPortal(auth)) return false;
  return Boolean(auth.can?.("manage_keys") || auth.canAnyAccount?.("manage_keys"));
}

export function resolvePermittedInboxTab(rawTab, auth) {
  if (!canAccessRealtimeInboxMail(auth)) {
    return "unattributed";
  }
  return rawTab === "unattributed" ? "unattributed" : "mail";
}
