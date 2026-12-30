import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { normalizeAutoCreation } from "../api/admin/normalizers.js";

test("RC21 normalizeAutoCreation maps policy_reason and policy_recover_at", () => {
  const dto = normalizeAutoCreation({
    enabled: true,
    status: "scheduled",
    hourly_limit: 23,
    policy_tier: "conservative",
    policy_reason: "recent_cooldown",
    policy_recover_at: "2026-12-30T10:41:07Z",
  });
  assert.equal(dto.hourlyLimit, 23);
  assert.equal(dto.policyTier, "conservative");
  assert.equal(dto.policyReason, "recent_cooldown");
  assert.equal(dto.policyRecoverAt, "2026-12-30T10:41:07Z");
});

test("RC21 AccountAliasBatchBar surfaces error on paused schedules and hides warmup bar after 72h graduation", () => {
  const barPath = path.resolve(
    path.dirname(new URL(import.meta.url).pathname),
    "../components/account-detail/AccountAliasBatchBar.vue",
  );
  const src = fs.readFileSync(barPath, "utf8");

  // Error banner must remain visible even when autoCreation.enabled is false.
  assert.match(src, /v-if="autoCreation\.lastError && !isAutoCreationRateLimited\(autoCreation\)"/);
  assert.doesNotMatch(src, /v-if="autoCreation\.enabled && autoCreation\.lastError/);

  // Must distinguish error-paused and capacity-full schedules from manual pause.
  assert.match(src, /异常已暂停/);
  assert.match(src, /已达上限/);

  // Graduation must follow backend stage/stageLabel (not a hardcoded 72h threshold),
  // keeping active exemptions revocable while hiding the bar for steady accounts.
  assert.match(src, /warmupGraduated/);
  assert.doesNotMatch(src, /ageHours >= 72/);
  assert.match(src, /if \(w\.exempt \|\| w\.stageLabel === "exempt"\) return false;/);
  assert.match(src, /return w\.stageLabel === "steady" \|\| \(w\.stage !== null && w\.stage >= 2\);/);
  assert.match(src, /v-if="showWarmupActionBar"/);
  assert.match(src, /v-if="policyNoticeText"/);
});
