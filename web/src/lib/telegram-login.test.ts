import assert from "node:assert/strict";
import { test } from "node:test";
// Node runs this file as it is, so the import names the file.
import { loginSettings, notRunning, sentTo } from "./telegram-login.ts";

test("each way Telegram sends a code is said, and one the panel does not know names none", () => {
  assert.match(sentTo("app"), /Telegram app/);
  assert.match(sentTo("sms"), /SMS/);
  assert.match(sentTo("missed_call"), /last digits/);
  for (const way of ["call", "flash_call", "email", "fragment", "firebase"]) assert.notEqual(sentTo(way), sentTo());
  assert.equal(sentTo("pigeon"), "Telegram sent the code.");
  assert.equal(sentTo(undefined), "Telegram sent the code.");
});

const saved = { telegram: [{ account: "main" }, { account: "second" }], qq: [{ account: "otogi" }] };

test("the saved Telegram accounts without a running driver are not running", () => {
  assert.deepEqual(
    notRunning(saved, [
      { platform: "telegram", account: "main" },
      { platform: "telegram", account: "second" },
    ]),
    [],
  );
  assert.deepEqual(notRunning(saved, [{ platform: "telegram", account: "main" }]), ["second"]);
  assert.deepEqual(notRunning({}, []), []);
});

test("a QQ driver of the same name does not run the Telegram account", () => {
  assert.deepEqual(notRunning({ telegram: [{ account: "otogi" }] }, [{ platform: "qq", account: "otogi" }]), ["otogi"]);
});

const ref = "$" + "{HASH}"; // how settings refer to a secret

test("a login takes the account's application and session from the settings", () => {
  const settings = {
    telegram: [
      { account: "main", app_id: 7, app_hash: ref, upload_threads: 4 },
      { account: "other", app_id: 8, app_hash: ref, session: "/srv/other.json" },
    ],
  };
  assert.deepEqual(loginSettings(settings, "main"), { app_id: 7, app_hash: ref });
  assert.deepEqual(loginSettings(settings, "other"), { app_id: 8, app_hash: ref, session: "/srv/other.json" });
  assert.equal(loginSettings(settings, "nobody"), undefined);
});
