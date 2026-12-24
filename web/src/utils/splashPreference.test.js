import assert from "node:assert/strict";
import test from "node:test";

import {
  SPLASH_ADMIN_READY_EVENT,
  SPLASH_CANCEL_EVENT,
  SPLASH_LOGIN_READY_EVENT,
  SPLASH_LOGOUT_MIN_DURATION_MS,
  SPLASH_MAX_DURATION_MS,
  SPLASH_MIN_DURATION_MS,
  SPLASH_TRIGGER_EVENT,
  cancelTransitionSplash,
  consumePendingLoginSplash,
  consumePendingTransitionSplash,
  getActiveTransitionSplash,
  notifyAdminReadyForSplash,
  notifyLoginReadyForSplash,
  triggerLoginTransitionSplash,
  triggerLogoutTransitionSplash,
} from "./splashPreference.js";

function withMockWindow(fn) {
  const dispatched = [];
  const prevWindow = globalThis.window;
  const prevCustomEvent = globalThis.CustomEvent;

  globalThis.CustomEvent = class MockCustomEvent {
    constructor(type, init = {}) {
      this.type = type;
      this.detail = init.detail;
    }
  };
  globalThis.window = {
    dispatchEvent(event) {
      dispatched.push(event);
      return true;
    },
  };

  try {
    return fn(dispatched);
  } finally {
    consumePendingTransitionSplash();
    globalThis.window = prevWindow;
    globalThis.CustomEvent = prevCustomEvent;
  }
}

test("splash constants preserve backward compatibility and define logout/cancel events", () => {
  assert.equal(SPLASH_TRIGGER_EVENT, "icloud:login-transition-splash");
  assert.equal(SPLASH_ADMIN_READY_EVENT, "icloud:admin-ready-for-splash");
  assert.equal(SPLASH_LOGIN_READY_EVENT, "icloud:login-ready-for-splash");
  assert.equal(SPLASH_CANCEL_EVENT, "icloud:cancel-transition-splash");
  assert.equal(SPLASH_MIN_DURATION_MS, 950);
  assert.equal(SPLASH_LOGOUT_MIN_DURATION_MS, 750);
  assert.equal(SPLASH_MAX_DURATION_MS, 3200);
});

test("triggerLoginTransitionSplash and triggerLogoutTransitionSplash assign mode, monotonic tokens, and minDurationMs", () => {
  withMockWindow((dispatched) => {
    const loginPayload = triggerLoginTransitionSplash({ username: "admin" });
    assert.equal(loginPayload.mode, "login");
    assert.equal(loginPayload.username, "admin");
    assert.equal(loginPayload.minDurationMs, SPLASH_MIN_DURATION_MS);
    assert.equal(typeof loginPayload.token, "number");
    assert.ok(loginPayload.token > 0);
    assert.equal(typeof loginPayload.triggeredAt, "number");

    const logoutPayload = triggerLogoutTransitionSplash({ source: "sidebar" });
    assert.equal(logoutPayload.mode, "logout");
    assert.equal(logoutPayload.source, "sidebar");
    assert.equal(logoutPayload.minDurationMs, SPLASH_LOGOUT_MIN_DURATION_MS);
    assert.equal(logoutPayload.token, loginPayload.token + 1);
    assert.equal(typeof logoutPayload.triggeredAt, "number");

    assert.equal(dispatched.length, 2);
    assert.equal(dispatched[0].type, SPLASH_TRIGGER_EVENT);
    assert.deepEqual(dispatched[0].detail, loginPayload);
    assert.equal(dispatched[1].type, SPLASH_TRIGGER_EVENT);
    assert.deepEqual(dispatched[1].detail, logoutPayload);
  });
});

test("consumePendingLoginSplash consumes pending payload once and clears it", () => {
  withMockWindow(() => {
    const triggered = triggerLoginTransitionSplash({ username: "operator" });
    const first = consumePendingLoginSplash();
    assert.deepEqual(first, triggered);

    const second = consumePendingLoginSplash();
    assert.equal(second, null);

    const third = consumePendingTransitionSplash();
    assert.equal(third, null);
  });
});

test("cancelTransitionSplash clears unconsumed pendingSplash and dispatches cancel event", () => {
  withMockWindow((dispatched) => {
    triggerLogoutTransitionSplash({ source: "sidebar" });
    const cancelPayload = cancelTransitionSplash("logout-failed");

    assert.equal(cancelPayload.reason, "logout-failed");
    assert.equal(typeof cancelPayload.cancelledAt, "number");
    assert.equal(consumePendingTransitionSplash(), null);

    const cancelEvent = dispatched.find((event) => event.type === SPLASH_CANCEL_EVENT);
    assert.ok(cancelEvent);
    assert.deepEqual(cancelEvent.detail, cancelPayload);
  });
});

test("notifyAdminReadyForSplash and notifyLoginReadyForSplash dispatch ready events with matching mode", () => {
  withMockWindow((dispatched) => {
    const adminPayload = notifyAdminReadyForSplash({ token: 7, route: "cockpit" });
    const loginPayload = notifyLoginReadyForSplash({ token: 8, route: "login" });

    assert.equal(adminPayload.mode, "login");
    assert.equal(adminPayload.token, 7);
    assert.equal(adminPayload.route, "cockpit");
    assert.equal(typeof adminPayload.readyAt, "number");

    assert.equal(loginPayload.mode, "logout");
    assert.equal(loginPayload.token, 8);
    assert.equal(loginPayload.route, "login");
    assert.equal(typeof loginPayload.readyAt, "number");

    assert.equal(dispatched.length, 2);
    assert.equal(dispatched[0].type, SPLASH_ADMIN_READY_EVENT);
    assert.deepEqual(dispatched[0].detail, adminPayload);
    assert.equal(dispatched[1].type, SPLASH_LOGIN_READY_EVENT);
    assert.deepEqual(dispatched[1].detail, loginPayload);
  });
});

test("cancelTransitionSplash ignores stale token and only cancels matching active splash", () => {
  withMockWindow((dispatched) => {
    const first = triggerLogoutTransitionSplash({ source: "sidebar" });
    const second = triggerLogoutTransitionSplash({ source: "revoke-current-session" });

    const ignored = cancelTransitionSplash("logout-failed", { token: first.token });
    assert.equal(ignored, null);
    assert.deepEqual(getActiveTransitionSplash(), second);
    assert.equal(
      dispatched.filter((event) => event.type === SPLASH_CANCEL_EVENT).length,
      0,
    );

    const cancelled = cancelTransitionSplash("revoke-failed", { token: second.token });
    assert.ok(cancelled);
    assert.equal(cancelled.token, second.token);
    assert.equal(getActiveTransitionSplash(), null);
    assert.equal(consumePendingTransitionSplash(), null);

    const cancelEvent = dispatched.find((event) => event.type === SPLASH_CANCEL_EVENT);
    assert.ok(cancelEvent);
    assert.equal(cancelEvent.detail.token, second.token);
  });
});
