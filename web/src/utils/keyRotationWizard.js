import { isEnglishLocale, tt } from "../i18n/index.js";
import { clampCoveragePct, normalizeKeyInventoryPayload, resolveKeyRotationJobCounts, summarizeInventoryTargetCounts } from "./cryptoCutover.js";

const VALID_KEY_ID_RE = /^[a-zA-Z0-9_-]{2,48}$/;
const RESERVED_KEY_IDS = new Set(["primary", "unkeyed", "corrupt"]);

const toNonNegInt = (v) => {
  const n = Number(v);
  return Number.isFinite(n) && n >= 0 ? Math.trunc(n) : 0;
};

export const {
  tableCount: DEFAULT_PROTECTED_TABLE_COUNT,
  columnCount: DEFAULT_PROTECTED_COLUMN_COUNT,
} = summarizeInventoryTargetCounts();

export const KEY_ROTATION_WIZARD_STEPS = Object.freeze([
  Object.freeze({
    step: 1,
    key: "generate",
    get title() {
      return tt(
        "添加新密钥（不影响当前加密）",
        "Add new key (current writes unchanged)",
      );
    },
    get shortLabel() {
      return tt("① 添加新密钥", "① Add New Key");
    },
  }),
  Object.freeze({
    step: 2,
    key: "activate",
    get title() {
      return tt(
        "确认加载后切换为新密钥加密",
        "Switch new writes to the new key",
      );
    },
    get shortLabel() {
      return tt("② 启用新密钥", "② Switch Key");
    },
  }),
  Object.freeze({
    step: 3,
    key: "reencrypt",
    get title() {
      return tt(
        "把旧数据全部更新为新密钥加密",
        "Update all old data to the new key",
      );
    },
    get shortLabel() {
      return tt("③ 更新旧数据", "③ Update Data");
    },
  }),
  Object.freeze({
    step: 4,
    key: "retire",
    get title() {
      return tt(
        "停用旧密钥并留好备份",
        "Retire old key and keep backup",
      );
    },
    get shortLabel() {
      return tt("④ 停用旧密钥", "④ Retire Old Key");
    },
  }),
]);

export function defaultProposedKeyId(now = new Date(), existingKeyIds = []) {
  const date = now instanceof Date && !Number.isNaN(now.getTime()) ? now : new Date();
  const year = date.getUTCFullYear();
  const quarter = Math.floor(date.getUTCMonth() / 3) + 1;
  const taken = new Set(
    (Array.isArray(existingKeyIds) ? existingKeyIds : [])
      .map((item) => String(item ?? "").trim())
      .filter(Boolean),
  );
  const quarterCandidate = `k${year}q${quarter}`;
  if (!taken.has(quarterCandidate)) {
    return quarterCandidate;
  }
  const month = String(date.getUTCMonth() + 1).padStart(2, "0");
  const day = String(date.getUTCDate()).padStart(2, "0");
  const dateBase = `k${year}${month}${day}`;
  if (!taken.has(dateBase)) {
    return dateBase;
  }
  let seq = 2;
  while (taken.has(`${dateBase}-${seq}`)) {
    seq += 1;
  }
  return `${dateBase}-${seq}`;
}

export function isValidProposedKeyId(keyId) {
  const trimmed = String(keyId ?? "").trim();
  if (!trimmed || RESERVED_KEY_IDS.has(trimmed.toLowerCase())) {
    return false;
  }
  return VALID_KEY_ID_RE.test(trimmed);
}

export function isValidLoadedKeyId(keyId) {
  const trimmed = String(keyId ?? "").trim();
  if (!trimmed) return false;
  if (trimmed.toLowerCase() === "primary") return true;
  return !RESERVED_KEY_IDS.has(trimmed.toLowerCase()) && VALID_KEY_ID_RE.test(trimmed);
}

export function buildKeyRotationCommandPreview(proposedKeyId = "k2026q4", options = {}) {
  const existingPool = Array.isArray(options?.loadedKeyIds) ? options.loadedKeyIds : [];
  const rejectedKeyIds = [];
  const validatedPool = [];
  for (const rawKid of existingPool) {
    const kid = String(rawKid ?? "").trim();
    if (!kid) continue;
    if (isValidLoadedKeyId(kid)) {
      validatedPool.push(kid);
    } else {
      rejectedKeyIds.push(kid);
    }
  }

  const currentActiveInput = String(options?.activeKeyId ?? "").trim();
  let currentActiveSafe = "primary";
  if (currentActiveInput) {
    if (isValidLoadedKeyId(currentActiveInput)) {
      currentActiveSafe = currentActiveInput;
    } else {
      rejectedKeyIds.push(currentActiveInput);
    }
  }

  const safeId = isValidProposedKeyId(proposedKeyId)
    ? String(proposedKeyId).trim()
    : defaultProposedKeyId(new Date(), [...validatedPool, currentActiveSafe]);

  const existingNamedKeys = Array.from(
    new Set(
      validatedPool
        .filter((kid) => kid && !RESERVED_KEY_IDS.has(kid.toLowerCase()) && kid !== safeId),
    ),
  );
  const previousActive =
    currentActiveSafe && currentActiveSafe !== safeId
      ? currentActiveSafe
      : existingNamedKeys[existingNamedKeys.length - 1] || "primary";

  const ringNamedKeys = [...existingNamedKeys];
  if (
    previousActive &&
    previousActive !== "primary" &&
    previousActive !== safeId &&
    !ringNamedKeys.includes(previousActive)
  ) {
    ringNamedKeys.push(previousActive);
  }

  const english = isEnglishLocale();
  const secretPlaceholder = english
    ? "<paste_generated_32_byte_base64_key>"
    : "<粘贴上方生成的32字节Base64密钥>";

  const ringInlineEntries = [
    ...ringNamedKeys.map((kid) => `${kid}:<keep_existing_${kid}_secret>`),
    `${safeId}:${secretPlaceholder}`,
  ].join(";");

  const ringFileLines = [
    ...ringNamedKeys.map((kid) => `${kid}:<keep_existing_${kid}_secret>`),
    `${safeId}:${secretPlaceholder}`,
  ];

  const primaryKeepCommentEn =
    previousActive === "primary"
      ? `# Keep existing ICLOUD_API_MASTER_KEY unchanged while active key is primary:`
      : "";
  const primaryKeepCommentZh =
    previousActive === "primary"
      ? `# 当前主密钥为 primary，请继续保留原有 ICLOUD_API_MASTER_KEY：`
      : "";

  if (english) {
    const mutualExclusionWarning =
      "Choose one: use ICLOUD_API_MASTER_KEY_RING (env) OR ICLOUD_API_MASTER_KEY_RING_FILE (file), never both. Keep all existing keys when adding.";

    const step1InlineSnippet = [
      `# [Step 1 · Env] Append the new key without removing old ones (use semicolons and single quotes):`,
      `# Do not set ICLOUD_API_MASTER_KEY_RING_FILE at the same time.`,
      ...(primaryKeepCommentEn ? [primaryKeepCommentEn] : []),
      `ICLOUD_API_MASTER_KEY_RING='${ringInlineEntries}'`,
      `# Keep current write key unchanged during Step 1:`,
      `ICLOUD_API_ACTIVE_KEY_ID="${previousActive}"`,
    ].join("\n");

    const step1FileSnippet = [
      `# [Step 1 · File] Append a line to /etc/icloud-api/master.keyring (chmod 0600); keep existing lines:`,
      `# Do not set ICLOUD_API_MASTER_KEY_RING at the same time.`,
      ...(primaryKeepCommentEn ? [primaryKeepCommentEn] : []),
      ...ringFileLines.map((line) => `#   ${line}`),
      `ICLOUD_API_MASTER_KEY_RING_FILE="/etc/icloud-api/master.keyring"`,
      `ICLOUD_API_ACTIVE_KEY_ID="${previousActive}"`,
    ].join("\n");

    const step2ActivateSnippet = [
      `# [Step 2 · Switch Key] After ${safeId} appears in the loaded list, switch and restart:`,
      `ICLOUD_API_ENABLE_V2_CRYPTO_WRITES=true`,
      `ICLOUD_API_ACTIVE_KEY_ID="${safeId}"`,
    ].join("\n");

    const commentedFileAlt = step1FileSnippet
      .split("\n")
      .map((line) => (line.startsWith("#") ? line : `# ${line}`))
      .join("\n");

    return {
      keyId: safeId,
      previousActiveKeyId: previousActive,
      existingNamedKeys: ringNamedKeys,
      rejectedKeyIds,
      hasUnsafeServerKeyIds: rejectedKeyIds.length > 0,
      generateCommand: `openssl rand -base64 32`,
      mutualExclusionWarning,
      step1InlineSnippet,
      step1FileSnippet,
      step2ActivateSnippet,
      dotenvSnippet: [
        `# Keep all existing keys when adding a new one!`,
        `# ${mutualExclusionWarning}`,
        step1InlineSnippet,
        ``,
        `# Alternative (uncomment ONLY if you remove ICLOUD_API_MASTER_KEY_RING above):`,
        commentedFileAlt,
        ``,
        step2ActivateSnippet,
      ].join("\n"),
      rollbackSnippet: [
        `# Quick rollback (safe anytime before Step 4):`,
        `# Keep both ${safeId} and the old key so all data stays readable, then point writes back:`,
        `ICLOUD_API_ACTIVE_KEY_ID="${previousActive}"`,
      ].join("\n"),
    };
  }

  const mutualExclusionWarning =
    "二选一：ICLOUD_API_MASTER_KEY_RING（环境变量）和 ICLOUD_API_MASTER_KEY_RING_FILE（文件）不能同时设置。新增时保留已有密钥。";

  const step1InlineSnippet = [
    `# [步骤 ① · 环境变量] 追加新密钥，保留旧密钥（分号 ; 分隔，加单引号防止截断）`,
    `# 注意：不能和 ICLOUD_API_MASTER_KEY_RING_FILE 同时设置`,
    ...(primaryKeepCommentZh ? [primaryKeepCommentZh] : []),
    `ICLOUD_API_MASTER_KEY_RING='${ringInlineEntries}'`,
    `# 先保持当前加密密钥不变：`,
    `ICLOUD_API_ACTIVE_KEY_ID="${previousActive}"`,
  ].join("\n");

  const step1FileSnippet = [
    `# [步骤 ① · 文件] 在文件末尾追加新行，保留旧行（权限设为 chmod 0600）`,
    `# 注意：不能和 ICLOUD_API_MASTER_KEY_RING 同时设置`,
    ...(primaryKeepCommentZh ? [primaryKeepCommentZh] : []),
    `# /etc/icloud-api/master.keyring 内容：`,
    ...ringFileLines.map((line) => `#   ${line}`),
    `ICLOUD_API_MASTER_KEY_RING_FILE="/etc/icloud-api/master.keyring"`,
    `# 先保持当前加密密钥不变：`,
    `ICLOUD_API_ACTIVE_KEY_ID="${previousActive}"`,
  ].join("\n");

  const step2ActivateSnippet = [
    `# [步骤 ② · 启用新密钥] 确认列表里已出现 ${safeId} 后，再切换并重启：`,
    `ICLOUD_API_ENABLE_V2_CRYPTO_WRITES=true`,
    `ICLOUD_API_ACTIVE_KEY_ID="${safeId}"`,
  ].join("\n");

  const commentedFileAlt = step1FileSnippet
    .split("\n")
    .map((line) => (line.startsWith("#") ? line : `# ${line}`))
    .join("\n");

  return {
    keyId: safeId,
    previousActiveKeyId: previousActive,
    existingNamedKeys: ringNamedKeys,
    rejectedKeyIds,
    hasUnsafeServerKeyIds: rejectedKeyIds.length > 0,
    generateCommand: `openssl rand -base64 32`,
    mutualExclusionWarning,
    step1InlineSnippet,
    step1FileSnippet,
    step2ActivateSnippet,
    dotenvSnippet: [
      `# ⚠️ 新增时务必保留已有密钥！`,
      `# ⚠️ ${mutualExclusionWarning}`,
      step1InlineSnippet,
      ``,
      `# 备选方案（仅在删除上方 ICLOUD_API_MASTER_KEY_RING 后取消注释）：`,
      commentedFileAlt,
      ``,
      step2ActivateSnippet,
    ].join("\n"),
    rollbackSnippet: [
      `# 快速回退（步骤 ④ 停用旧密钥前随时可做）：`,
      `# 保留 ${safeId} 和旧密钥确保数据可读，把当前加密密钥改回旧值即可：`,
      `ICLOUD_API_ACTIVE_KEY_ID="${previousActive}"`,
    ].join("\n"),
  };
}

export function computeOldKeyRemainingCount(model) {
  if (!model || !model.inventory) return 0;
  const { inventory, activeKeyId } = model;
  const totalNonEmpty = toNonNegInt(inventory.totalNonEmpty);
  const corruptCount = toNonNegInt(inventory.corruptCount);
  const encryptableTotal = Math.max(0, totalNonEmpty - corruptCount);
  const legacyCount = toNonNegInt(inventory.legacyEnvelopeCount);
  const unkeyedCount = toNonNegInt(inventory.unkeyedCount);
  const byKeyId = inventory.byKeyId && typeof inventory.byKeyId === "object" ? inventory.byKeyId : {};
  const v2ByKeyId =
    inventory.v2ByKeyId && typeof inventory.v2ByKeyId === "object" ? inventory.v2ByKeyId : null;

  const otherNamedRemaining = Object.entries(byKeyId)
    .filter(([kid]) => kid !== activeKeyId && kid !== "primary" && kid !== "unkeyed" && kid !== "corrupt")
    .reduce((sum, [, count]) => sum + toNonNegInt(count), 0);

  if (!activeKeyId || activeKeyId === "primary") {
    const rawPrimaryMode = Math.max(legacyCount, unkeyedCount) + otherNamedRemaining;
    return totalNonEmpty > 0 ? Math.min(encryptableTotal, rawPrimaryMode) : rawPrimaryMode;
  }

  if (v2ByKeyId && totalNonEmpty > 0) {
    return Math.max(0, encryptableTotal - toNonNegInt(v2ByKeyId[activeKeyId]));
  }

  const primaryOnlyRemaining = Math.max(toNonNegInt(inventory.primaryCount), unkeyedCount);
  const disjointKeyBucketRemaining = Math.max(
    primaryOnlyRemaining + otherNamedRemaining,
    legacyCount,
    unkeyedCount,
  );

  if (totalNonEmpty > 0 && Object.prototype.hasOwnProperty.call(byKeyId, activeKeyId)) {
    const activeCount = toNonNegInt(byKeyId[activeKeyId]);
    const nonActiveCount = Math.max(0, encryptableTotal - activeCount);
    const nonV2Count =
      inventory.v2Count != null ? Math.max(0, encryptableTotal - toNonNegInt(inventory.v2Count)) : 0;
    return Math.min(
      encryptableTotal,
      Math.max(nonActiveCount, nonV2Count, disjointKeyBucketRemaining),
    );
  }

  return totalNonEmpty > 0
    ? Math.min(encryptableTotal, disjointKeyBucketRemaining)
    : disjointKeyBucketRemaining;
}

export function summarizeProtectedTargets(rawInventory = {}) {
  const rawTargets = rawInventory?.inventory?.targets;
  if (Array.isArray(rawTargets) && rawTargets.length > 0) {
    const tables = new Set();
    let columnCount = 0;
    for (const item of rawTargets) {
      if (!item || typeof item !== "object") continue;
      const table = String(item.table || item.name || "").trim();
      if (table) tables.add(table);
      columnCount += 1;
    }
    if (columnCount > 0 && tables.size > 0) {
      return {
        protectedTableCount: tables.size,
        protectedColumnCount: columnCount,
      };
    }
  }
  return {
    protectedTableCount: DEFAULT_PROTECTED_TABLE_COUNT,
    protectedColumnCount: DEFAULT_PROTECTED_COLUMN_COUNT,
  };
}

export function computeReencryptProgressPct(model, remainingOldKeyCount) {
  if (!model || !model.inventory) return 0;
  const job = model.job;
  if (model.jobBusy && job) {
    const { total, processed } = resolveKeyRotationJobCounts(job);
    if (total > 0) {
      return remainingOldKeyCount > 0 ? Math.min(99.99, clampCoveragePct(processed, total)) : 100;
    }
  }
  const totalNonEmpty = toNonNegInt(model.inventory.totalNonEmpty);
  if (totalNonEmpty <= 0) {
    return remainingOldKeyCount === 0 ? 100 : 0;
  }
  const migrated = Math.max(0, totalNonEmpty - toNonNegInt(remainingOldKeyCount));
  if (remainingOldKeyCount > 0 && migrated >= totalNonEmpty) {
    return 99.99;
  }
  return clampCoveragePct(migrated, totalNonEmpty);
}

export function evaluateKeyRotationWizard(rawInventory = {}, rawStatus = null, options = {}) {
  const mergedRaw =
    rawStatus && typeof rawStatus === "object"
      ? {
          ...rawInventory,
          job: rawInventory?.job ?? rawStatus?.job ?? (rawStatus?.status ? rawStatus : null),
        }
      : rawInventory || {};

  const model = normalizeKeyInventoryPayload(mergedRaw);
  const { inventory, activeKeyId, loadedKeyIds, v2WriteEnabled, rejectUnkeyedTokens, jobBusy } = model;
  const corruptCount = toNonNegInt(inventory.corruptCount);

  const namedLoadedKeys = loadedKeyIds.filter(
    (kid) => kid && kid !== "primary" && kid !== "unkeyed" && kid !== "corrupt",
  );
  const activeIsNamed = Boolean(activeKeyId && activeKeyId !== "primary");
  const rawProposed = options.proposedKeyId != null ? String(options.proposedKeyId).trim() : "";
  const explicitProposedKeyId = isValidProposedKeyId(rawProposed) ? rawProposed : "";
  const hasInvalidProposedKeyId = Boolean(rawProposed && !explicitProposedKeyId);
  const baselineIds = Array.isArray(options.baselineLoadedKeyIds)
    ? options.baselineLoadedKeyIds.map((k) => String(k ?? "").trim()).filter(Boolean)
    : null;
  const reusingExistingKeyId = Boolean(
    explicitProposedKeyId &&
      ((baselineIds && baselineIds.includes(explicitProposedKeyId)) ||
        (options.forbidLoadedKeyReuse && loadedKeyIds.includes(explicitProposedKeyId))),
  );
  const keyIdConflictReason = reusingExistingKeyId
    ? tt(
        `密钥名称 "${explicitProposedKeyId}" 已在用，不能覆盖。请换一个新名称。`,
        `Key ID "${explicitProposedKeyId}" is already in use. Choose a new name.`,
      )
    : "";
  const { protectedTableCount, protectedColumnCount } = summarizeProtectedTargets(mergedRaw);

  const targetKeyId = explicitProposedKeyId
    ? explicitProposedKeyId
    : activeIsNamed
      ? activeKeyId
      : namedLoadedKeys[0] || "";
  const hasNewTargetKey = Boolean(explicitProposedKeyId && explicitProposedKeyId !== activeKeyId);
  const targetLoadedInRing = Boolean(
    (targetKeyId && loadedKeyIds.includes(targetKeyId)) ||
      (explicitProposedKeyId && loadedKeyIds.includes(explicitProposedKeyId)),
  );
  const canGenerateKeyMaterial = Boolean(
    corruptCount === 0 && !reusingExistingKeyId && !hasInvalidProposedKeyId && !targetLoadedInRing,
  );

  const keyLoadedInRing = reusingExistingKeyId
    ? false
    : hasNewTargetKey
      ? loadedKeyIds.includes(explicitProposedKeyId)
      : Boolean(
          activeIsNamed ||
            (targetKeyId && loadedKeyIds.includes(targetKeyId)) ||
            (!targetKeyId && namedLoadedKeys.length > 0),
        );
  const step1Passed = corruptCount === 0 && !reusingExistingKeyId && keyLoadedInRing;
  const step2Passed =
    step1Passed &&
    v2WriteEnabled &&
    activeIsNamed &&
    (!explicitProposedKeyId || activeKeyId === explicitProposedKeyId);

  const remainingOldKeyCount = computeOldKeyRemainingCount(model);
  const progressPct = computeReencryptProgressPct(model, remainingOldKeyCount);
  const step3Passed = step2Passed && !jobBusy && remainingOldKeyCount === 0 && corruptCount === 0;
  const isCompleted =
    step3Passed &&
    (model.cutoverStage === "stage4_primary_retired" ||
      (rejectUnkeyedTokens &&
        activeIsNamed &&
        Boolean(inventory.boundKeyId) &&
        inventory.boundKeyId !== "primary"));

  let currentStep = 1;
  if (corruptCount > 0 || !step1Passed) {
    currentStep = 1;
  } else if (!step2Passed) {
    currentStep = 2;
  } else if (!step3Passed) {
    currentStep = 3;
  } else {
    currentStep = 4;
  }

  const steps = KEY_ROTATION_WIZARD_STEPS.map((meta) => {
    let status = "pending";
    if (corruptCount > 0 && meta.step === 1) {
      status = "blocked";
    } else if (isCompleted || meta.step < currentStep) {
      status = "done";
    } else if (meta.step === currentStep) {
      status = "active";
    }
    return {
      step: meta.step,
      key: meta.key,
      title: meta.title,
      shortLabel: meta.shortLabel,
      status,
    };
  });

  const canStartReencrypt = Boolean(
    corruptCount === 0 && v2WriteEnabled && !jobBusy && model.gates?.canStartReencrypt,
  );
  const canEnableStrictTokens = Boolean(
    corruptCount === 0 && !rejectUnkeyedTokens && model.gates?.canRejectUnkeyedTokens,
  );
  const canRetireOldKey = Boolean(
    !isCompleted &&
      step3Passed &&
      rejectUnkeyedTokens &&
      model.gates?.canRetirePrimary &&
      model.cutoverStage !== "stage4_primary_retired",
  );

  return {
    model,
    currentStep,
    isCompleted,
    steps,
    activeKeyId,
    targetKeyId,
    reusingExistingKeyId,
    keyIdConflictReason,
    targetLoadedInRing,
    canGenerateKeyMaterial,
    protectedTableCount,
    protectedColumnCount,
    keyLoadedInRing,
    step1Passed,
    step2Passed,
    loadedKeyIds,
    namedLoadedKeys,
    activeIsNamed,
    v2WriteEnabled,
    rejectUnkeyedTokens,
    corruptCount,
    remainingOldKeyCount,
    progressPct,
    jobBusy,
    canStartReencrypt,
    canEnableStrictTokens,
    canRetireOldKey,
    rollbackGuidance: {
      beforeRetire: tt(
        "停用旧密钥前随时可回退：保留新旧密钥，将 ICLOUD_API_ACTIVE_KEY_ID 改回旧值并重启即可。",
        "Safe to roll back before Step 4: keep both keys, set ICLOUD_API_ACTIVE_KEY_ID back, and restart.",
      ),
      afterRetire: tt(
        "停用后将固定使用新密钥。请确认重启正常后再删旧密钥，并留好离线备份。",
        "After retirement, the new key is permanent. Check restart health before deleting the old key, and keep an offline backup.",
      ),
    },
  };
}
