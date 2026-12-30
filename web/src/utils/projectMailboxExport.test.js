import test from "node:test";
import assert from "node:assert/strict";
import {
  buildProjectMailboxExportText,
  buildProjectMailboxFilename,
  MAX_PROJECT_CLAIM_COUNT,
  parseSharedClaimCount,
} from "./projectMailboxExport.js";
import { buildPoolSharedMailboxesClaimPath, buildPoolSharedMailboxesPath } from "../api/pool.js";

test("parseSharedClaimCount treats empty as null (all) and validates positive integers", () => {
  assert.deepEqual(parseSharedClaimCount(""), { valid: true, count: null });
  assert.deepEqual(parseSharedClaimCount("   "), { valid: true, count: null });
  assert.deepEqual(parseSharedClaimCount(null), { valid: true, count: null });
  assert.deepEqual(parseSharedClaimCount("1"), { valid: true, count: 1 });
  assert.deepEqual(parseSharedClaimCount(" 50 "), { valid: true, count: 50 });
  assert.deepEqual(parseSharedClaimCount(String(MAX_PROJECT_CLAIM_COUNT)), {
    valid: true,
    count: MAX_PROJECT_CLAIM_COUNT,
  });

  for (const invalid of ["0", "-3", "1.5", "10a", "abc", String(MAX_PROJECT_CLAIM_COUNT + 1)]) {
    assert.equal(parseSharedClaimCount(invalid).valid, false, `expected ${invalid} to be invalid`);
  }
});

test("buildPoolSharedMailboxes paths support cross-account claim and optional account filter", () => {
  assert.equal(
    buildPoolSharedMailboxesClaimPath("proj/1"),
    "/pool/projects/proj%2F1/mailboxes/claim",
  );
  assert.equal(
    buildPoolSharedMailboxesPath("proj_1", { account_id: 0, limit: 50, offset: 0 }),
    "/pool/projects/proj_1/mailboxes?account_id=0&limit=50&offset=0",
  );
  assert.equal(
    buildPoolSharedMailboxesPath("proj_1", { account_id: "", limit: 50, offset: 0 }),
    "/pool/projects/proj_1/mailboxes?limit=50&offset=0",
  );
});

test("buildProjectMailboxFilename uses all-accounts fallback and optional claim suffix", () => {
  assert.equal(
    buildProjectMailboxFilename("ChatGPT", "", "claim-25"),
    "ChatGPT-all-accounts-claim-25.txt",
  );
  assert.equal(
    buildProjectMailboxFilename("ChatGPT", "owner@icloud.com"),
    "ChatGPT-owner@icloud.com-mailboxes.txt",
  );
});

test("buildProjectMailboxExportText formats address-----icp link lines", () => {
  const txt = buildProjectMailboxExportText(
    [
      { address: "a1@icloud.com", project_otp_url_path: "/api/v1/otp?token=icp_abc" },
      { address: "a2@icloud.com", projectOtpUrlPath: "/api/v1/otp?token=icp_def" },
    ],
    "https://mail.example.test",
  );
  assert.equal(
    txt,
    "a1@icloud.com-----https://mail.example.test/api/v1/otp?token=icp_abc\r\na2@icloud.com-----https://mail.example.test/api/v1/otp?token=icp_def",
  );
});
