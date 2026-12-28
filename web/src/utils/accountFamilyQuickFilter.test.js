import assert from "node:assert/strict";
import test from "node:test";

import {
  ALIAS_FULL_THRESHOLD,
  evaluateBatchJoinTargets,
  filterAndSortInviteCandidates,
  filterAndSortTargetOrganizers,
  resolveActiveQuickPreset,
  resolveFamilySeats,
} from "./accountFamilyQuickFilter.js";

test("resolveFamilySeats calculates remaining slots accurately for organizers", () => {
  assert.deepEqual(resolveFamilySeats({ familyMembershipStatus: "organizer", familyMembersCount: 2 }), {
    status: "organizer",
    current: 2,
    max: 6,
    remaining: 4,
    isFull: false,
  });
  assert.deepEqual(resolveFamilySeats({ familyMembershipStatus: "organizer", familyMembersCount: 6 }), {
    status: "organizer",
    current: 6,
    max: 6,
    remaining: 0,
    isFull: true,
  });
  assert.deepEqual(resolveFamilySeats({ familyMembershipStatus: "not_joined", familyMembersCount: 0 }), {
    status: "not_joined",
    current: 0,
    max: 6,
    remaining: 0,
    isFull: false,
  });
});

test("resolveActiveQuickPreset matches exact preset combinations", () => {
  assert.equal(resolveActiveQuickPreset({ aliasBucket: "zero", familyStatus: "not_joined" }), "unassigned_zero");
  assert.equal(resolveActiveQuickPreset({ aliasBucket: "under_740", familyStatus: "not_joined" }), "assignable_under_740");
  assert.equal(resolveActiveQuickPreset({ aliasBucket: "all", familyStatus: "organizer_open" }), "organizer_open");
  assert.equal(resolveActiveQuickPreset({ aliasBucket: "full_740", familyStatus: "all" }), "full_740");
  assert.equal(resolveActiveQuickPreset({ aliasBucket: "zero", familyStatus: "organizer" }), "");
});

test("filterAndSortInviteCandidates hides >=740 by default and prioritizes zero-alias eligible accounts", () => {
  const raw = [
    { accountId: 1, email: "full@icloud.com", accountRole: "member", aliasCount: ALIAS_FULL_THRESHOLD, eligibleLocal: true },
    { accountId: 2, email: "mid@icloud.com", accountRole: "primary", aliasCount: 120, eligibleLocal: true },
    { accountId: 3, email: "zero-primary@icloud.com", accountRole: "primary", aliasCount: 0, eligibleLocal: true },
    { accountId: 4, email: "zero-member@icloud.com", accountRole: "member", aliasCount: 0, eligibleLocal: true },
    { accountId: 5, email: "ineligible@icloud.com", accountRole: "member", aliasCount: 0, eligibleLocal: false },
  ];

  const defaultRes = filterAndSortInviteCandidates(raw, { hideFull740: true, onlyEligible: true });
  assert.equal(defaultRes.hiddenFullCount, 1);
  assert.deepEqual(defaultRes.items.map((x) => x.accountId), [4, 3, 2]);

  const includeFullRes = filterAndSortInviteCandidates(raw, { hideFull740: false, onlyEligible: true });
  assert.equal(includeFullRes.hiddenFullCount, 0);
  assert.deepEqual(includeFullRes.items.map((x) => x.accountId), [4, 3, 2, 1]);

  const zeroOnly = filterAndSortInviteCandidates(raw, { aliasFilter: "zero", onlyEligible: true });
  assert.deepEqual(zeroOnly.items.map((x) => x.accountId), [4, 3]);
});

test("filterAndSortTargetOrganizers ranks same-market authenticated open organizers first", () => {
  const list = [
    { id: 10, email: "us-open@icloud.com", enabled: true, mailboxType: "icloud", familyMembershipStatus: "organizer", familyMembersCount: 2, marketCode: "US", nativeAuthenticated: true },
    { id: 11, email: "cn-full@icloud.com", enabled: true, mailboxType: "icloud", familyMembershipStatus: "organizer", familyMembersCount: 6, marketCode: "CN", nativeAuthenticated: true },
    { id: 12, email: "cn-open-few@icloud.com", enabled: true, mailboxType: "icloud", familyMembershipStatus: "organizer", familyMembersCount: 4, marketCode: "CN", nativeAuthenticated: true },
    { id: 13, email: "cn-open-more@icloud.com", enabled: true, mailboxType: "icloud", familyMembershipStatus: "organizer", familyMembersCount: 1, marketCode: "CN", nativeAuthenticated: true },
    { id: 14, email: "cn-unauth@icloud.com", enabled: true, mailboxType: "icloud", familyMembershipStatus: "organizer", familyMembersCount: 1, marketCode: "CN", nativeAuthenticated: false },
  ];
  const res = filterAndSortTargetOrganizers(list, {
    referenceAccount: { id: 99, marketCode: "CN" },
    onlyOpen: true,
  });
  assert.deepEqual(res.map((x) => x.id), [13, 12, 14, 10]);
  assert.equal(res[0].seats.remaining, 5);
  assert.equal(res[3].marketMismatch, true);
});

test("evaluateBatchJoinTargets detects blockers, 740+ warnings, and seat overflow", () => {
  const org = { id: 10, email: "org@icloud.com", familyMembershipStatus: "organizer", familyMembersCount: 5, marketCode: "CN", nativeAuthenticated: true };
  const selected = [
    { id: 1, email: "ok-zero@icloud.com", enabled: true, mailboxType: "icloud", familyMembershipStatus: "not_joined", marketCode: "CN", nativeAuthenticated: true, aliasCount: 0 },
    { id: 2, email: "ok-740@icloud.com", enabled: true, mailboxType: "icloud", familyMembershipStatus: "not_joined", marketCode: "CN", nativeAuthenticated: true, aliasCount: 745 },
    { id: 3, email: "bad-region@icloud.com", enabled: true, mailboxType: "icloud", familyMembershipStatus: "not_joined", marketCode: "US", nativeAuthenticated: true, aliasCount: 0 },
    { id: 4, email: "already-in@icloud.com", enabled: true, mailboxType: "icloud", familyMembershipStatus: "member", marketCode: "CN", nativeAuthenticated: true, aliasCount: 0 },
    { id: 5, email: "no-native@icloud.com", enabled: true, mailboxType: "icloud", familyMembershipStatus: "not_joined", marketCode: "CN", nativeAuthenticated: false, aliasCount: 0 },
  ];
  const report = evaluateBatchJoinTargets(selected, org);
  assert.equal(report.readyCount, 2);
  assert.equal(report.blockerCount, 3);
  assert.equal(report.full740WarnCount, 1);
  assert.equal(report.remainingSeats, 1);
  assert.equal(report.exceedsSeats, true);
  assert.deepEqual(
    report.items.map((x) => x.blockerCode),
    ["", "", "region_mismatch", "already_member", "native_login_required"],
  );
});
