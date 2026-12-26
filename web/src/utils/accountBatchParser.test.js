import assert from "node:assert/strict";
import test from "node:test";

import {
  buildBatchCreatePayload,
  detectBatchLineDelimiter,
  isProxyEndpointToken,
  isRegionToken,
  isValidBatchEmail,
  parseAccountBatchText,
  validateBatchRows,
} from "./accountBatchParser.js";

test("detectBatchLineDelimiter enforces single primary delimiter priority: ---- > tab > | > ,", () => {
  assert.equal(detectBatchLineDelimiter("a@icloud.com----p,a|s\ts----note"), "----");
  assert.equal(detectBatchLineDelimiter("a@icloud.com\tp,a|ss\tnote"), "\t");
  assert.equal(detectBatchLineDelimiter("a@icloud.com|p,ass|note"), "|");
  assert.equal(detectBatchLineDelimiter("a@icloud.com,pass,note"), ",");
  assert.equal(detectBatchLineDelimiter("a@icloud.com"), "");
});

test("parseAccountBatchText protects passwords containing commas, pipes, and tabs under higher-priority delimiters", () => {
  const input = [
    "u1@icloud.com----P@ss,with|pipe\tand,commas----US Primary----global----socks5://127.0.0.1:1080",
    "u2@icloud.com\tP@ss,with|pipe\tCN Member\tcn\thttp://user:pw@proxy.local:8080",
    "u3@icloud.com|P@ss,with,comma|Pipe Note|cn",
  ].join("\n");

  const rows = parseAccountBatchText(input, { accountRole: "primary", enabled: true });
  assert.equal(rows.length, 3);

  assert.equal(rows[0].email, "u1@icloud.com");
  assert.equal(rows[0].password, "P@ss,with|pipe\tand,commas");
  assert.equal(rows[0].name, "US Primary");
  assert.equal(rows[0].region, "global");
  assert.equal(rows[0].proxyEndpoint, "socks5://127.0.0.1:1080");
  assert.equal(rows[0].clientError, "");

  assert.equal(rows[1].email, "u2@icloud.com");
  assert.equal(rows[1].password, "P@ss,with|pipe");
  assert.equal(rows[1].name, "CN Member");
  assert.equal(rows[1].region, "cn");
  assert.equal(rows[1].proxyEndpoint, "http://user:pw@proxy.local:8080");
  assert.equal(rows[1].clientError, "");

  assert.equal(rows[2].email, "u3@icloud.com");
  assert.equal(rows[2].password, "P@ss,with,comma");
  assert.equal(rows[2].name, "Pipe Note");
  assert.equal(rows[2].region, "cn");
  assert.equal(rows[2].clientError, "");
});

test("parseAccountBatchText ignores blank lines and # or // comments while preserving line numbers", () => {
  const input = [
    "",
    "   ",
    "# hash comment",
    "  # indented hash comment",
    "// slash comment",
    "  // indented slash comment",
    "first@icloud.com",
    "",
    "second@icloud.com,secret123",
  ].join("\n");

  const rows = parseAccountBatchText(input);
  assert.equal(rows.length, 2);
  assert.equal(rows[0].lineNo, 7);
  assert.equal(rows[0].email, "first@icloud.com");
  assert.equal(rows[0].password, "");
  assert.equal(rows[1].lineNo, 9);
  assert.equal(rows[1].email, "second@icloud.com");
  assert.equal(rows[1].password, "secret123");
});

test("parseAccountBatchText supports 1 to 5 columns with smart column 3 and column 4 detection", () => {
  const input = [
    "one@icloud.com",
    "two@icloud.com----pass2",
    "three-region@icloud.com----pass3----cn",
    "three-proxy@icloud.com----pass3----socks5h://10.0.0.1:1080",
    "three-name@icloud.com----pass3----Family Alpha",
    "four-region@icloud.com----pass4----Family Beta----global",
    "four-proxy@icloud.com----pass4----Family Gamma----https://proxy.example.com:8443",
    "five-all@icloud.com----pass5----Family Delta----cn----http://10.0.0.2:8080",
  ].join("\n");

  const rows = parseAccountBatchText(input, {
    accountRole: "member",
    enabled: false,
    region: "global",
    receiveMode: "none",
  });

  assert.equal(rows.length, 8);

  // 1 col
  assert.equal(rows[0].email, "one@icloud.com");
  assert.equal(rows[0].password, "");
  assert.equal(rows[0].accountRole, "member");
  assert.equal(rows[0].enabled, false);
  assert.equal(rows[0].receiveMode, "none");

  // 2 col
  assert.equal(rows[1].email, "two@icloud.com");
  assert.equal(rows[1].password, "pass2");

  // 3 col -> region
  assert.equal(rows[2].region, "cn");
  assert.equal(rows[2].name, "");
  assert.equal(rows[2].proxyEndpoint, "");

  // 3 col -> proxy
  assert.equal(rows[3].proxyEndpoint, "socks5h://10.0.0.1:1080");
  assert.equal(rows[3].name, "");
  assert.equal(rows[3].region, "global");

  // 3 col -> name
  assert.equal(rows[4].name, "Family Alpha");
  assert.equal(rows[4].region, "global");
  assert.equal(rows[4].proxyEndpoint, "");

  // 4 col -> name + region
  assert.equal(rows[5].name, "Family Beta");
  assert.equal(rows[5].region, "global");
  assert.equal(rows[5].proxyEndpoint, "");

  // 4 col -> name + proxy
  assert.equal(rows[6].name, "Family Gamma");
  assert.equal(rows[6].proxyEndpoint, "https://proxy.example.com:8443");
  assert.equal(rows[6].region, "global");

  // 5 col -> all fields
  assert.equal(rows[7].name, "Family Delta");
  assert.equal(rows[7].region, "cn");
  assert.equal(rows[7].proxyEndpoint, "http://10.0.0.2:8080");
  assert.ok(rows.every((row) => row.clientError === "" && row.duplicateInBatch === false));
});

test("parseAccountBatchText flags case-insensitive duplicate emails and validation errors", () => {
  const input = [
    "DupUser@iCloud.com----pass1",
    "dupuser@icloud.com----pass2",
    "not-an-email----pass3",
    "bad4@icloud.com----pass4----note----invalid-token",
    "bad5@icloud.com----pass5----note----us----not-a-proxy",
    "too-many@icloud.com,p,n,cn,http://1.1.1.1:80,extra",
  ].join("\n");

  const rows = parseAccountBatchText(input);
  assert.equal(rows.length, 6);

  assert.equal(rows[0].duplicateInBatch, false);
  assert.equal(rows[0].clientError, "");

  assert.equal(rows[1].duplicateInBatch, true);
  assert.equal(rows[1].clientError, "");

  assert.equal(rows[2].clientError, "invalid_email");
  assert.equal(rows[3].clientError, "invalid_fourth_column");
  assert.equal(rows[4].clientError, "invalid_region");
  assert.equal(rows[5].clientError, "too_many_columns");

  // Removing the first duplicate row recalculates duplicateInBatch cleanly
  const afterRemove = validateBatchRows(rows.slice(1));
  assert.equal(afterRemove[0].duplicateInBatch, false);
});

test("buildBatchCreatePayload maps defaults, encrypted password without auto-login, and per-row overrides", () => {
  const rows = parseAccountBatchText(
    [
      "a@icloud.com----Secret1----Note A",
      "b@icloud.com----Secret2----Note B----cn----socks5://10.0.0.9:1080",
      "c@icloud.com",
    ].join("\n"),
    { accountRole: "member", enabled: false, region: "global", receiveMode: "none" },
  );

  const payload = buildBatchCreatePayload({
    rows,
    defaults: {
      accountRole: "member",
      enabled: false,
      region: "global",
      receiveMode: "none",
      autoLoginEnabled: false,
      proxyEndpoint: "socks5://shared.proxy:1080",
      proxyUpstream: "http://upstream.proxy:8080",
    },
    onDuplicate: "skip",
    dryRun: true,
  });

  assert.equal(payload.dry_run, true);
  assert.equal(payload.on_duplicate, "skip");
  assert.deepEqual(payload.defaults, {
    account_role: "member",
    mailbox_type: "icloud",
    receive_mode: "none",
    enabled: false,
    region: "global",
    auto_login_enabled: false,
    proxy: {
      enabled: true,
      endpoint: "socks5://shared.proxy:1080",
      upstream: "http://upstream.proxy:8080",
    },
  });

  assert.equal(payload.items.length, 3);
  assert.deepEqual(payload.items[0].auto_login, {
    enabled: false,
    region: "global",
    code_source: "trusted_device_local",
    password: "Secret1",
  });
  assert.equal(payload.items[0].proxy, undefined);

  assert.deepEqual(payload.items[1].proxy, {
    enabled: true,
    endpoint: "socks5://10.0.0.9:1080",
    upstream: "http://upstream.proxy:8080",
  });
  assert.deepEqual(payload.items[1].auto_login, {
    enabled: false,
    region: "cn",
    code_source: "trusted_device_local",
    password: "Secret2",
  });

  // No password + default region + autoLogin disabled => omits auto_login
  assert.equal(payload.items[2].auto_login, undefined);
});

test("token helper predicates validate email, region, and proxy schemes", () => {
  assert.equal(isValidBatchEmail("user.name+tag@icloud.com"), true);
  assert.equal(isValidBatchEmail("bad..email@icloud.com"), false);
  assert.equal(isValidBatchEmail("missing-domain@"), false);
  assert.equal(isRegionToken("GLOBAL"), true);
  assert.equal(isRegionToken("cn"), true);
  assert.equal(isRegionToken("us"), false);
  assert.equal(isProxyEndpointToken("socks5://127.0.0.1:1080"), true);
  assert.equal(isProxyEndpointToken("socks5h://proxy.internal:1080"), true);
  assert.equal(isProxyEndpointToken("ftp://proxy.internal:21"), false);
});
