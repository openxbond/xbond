import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import {
  checkCrossSurfaceLocales,
  checkHardcodedAttributes,
  checkI18n,
  checkTrayI18n,
  extractInterpolationTokens,
  flattenDict,
  hasBrokenBraces,
  normalizePluralKeys,
  requiredPluralCategories,
} from "./check-i18n.ts";

test("extractInterpolationTokens extracts tokens accurately", () => {
  assert.deepEqual(extractInterpolationTokens("Hello {{name}}!"), ["name"]);
  assert.deepEqual(
    extractInterpolationTokens("Error {{code}}: {{ message }} on {{ code }}"),
    ["code", "message"],
  );
  assert.deepEqual(extractInterpolationTokens("No variables here"), []);
});

test("hasBrokenBraces catches single brace syntax", () => {
  assert.equal(hasBrokenBraces("Invalid {variable} syntax"), "{variable}");
  assert.equal(hasBrokenBraces("Valid {{variable}} syntax"), null);
  assert.equal(hasBrokenBraces("Normal string without braces"), null);
});

test("flattenDict flattens nested objects into dot paths", () => {
  const dict = {
    common: {
      ok: "OK",
      dialog: {
        title: "Title",
      },
    },
    version: "1.0",
  };
  const flat = flattenDict(dict);
  assert.equal(flat.get("common.ok"), "OK");
  assert.equal(flat.get("common.dialog.title"), "Title");
  assert.equal(flat.get("version"), "1.0");
  assert.equal(flat.size, 3);
});

test("checkHardcodedAttributes detects hardcoded Chinese attributes", (t) => {
  const tempDir = fs.mkdtempSync(path.join(os.tmpdir(), "xbond-i18n-test-"));
  t.after(() => fs.rmSync(tempDir, { recursive: true, force: true }));

  const uiDir = path.join(tempDir, "packages/client-ui/src/components");
  fs.mkdirSync(uiDir, { recursive: true });

  fs.writeFileSync(
    path.join(uiDir, "bad-component.tsx"),
    `export function Bad() {
  return (
    <input
      aria-label="搜索节点"
      placeholder="请输入关键词"
    />
  );
}`,
  );

  fs.writeFileSync(
    path.join(uiDir, "good-component.tsx"),
    `export function Good() {
  return (
    <input
      aria-label={t("search")}
      placeholder={t("placeholder")}
    />
  );
}`,
  );

  const problems = checkHardcodedAttributes(tempDir);
  assert.equal(problems.length, 2);
  assert.match(problems[0].message, /aria-label="搜索节点"/);
  assert.match(problems[1].message, /placeholder="请输入关键词"/);
});

test("requiredPluralCategories follows CLDR for each locale", () => {
  assert.deepEqual(requiredPluralCategories("ru").sort(), [
    "few",
    "many",
    "one",
    "other",
  ]);
  assert.deepEqual(requiredPluralCategories("en_US").sort(), ["one", "other"]);
});

test("normalizePluralKeys reports missing CLDR plural forms", () => {
  const problems: Parameters<typeof normalizePluralKeys>[3] = [];
  const ruKeys = new Map([
    ["proxies.groupMembers_one", "{{count}} узел"],
    ["proxies.groupMembers_few", "{{count}} узла"],
    ["proxies.groupMembers_many", "{{count}} узлов"],
  ]);
  const normalized = normalizePluralKeys(ruKeys, "ru", "ru.ts", problems);
  assert.deepEqual([...normalized], ["proxies.groupMembers"]);
  assert.equal(problems.length, 1);
  assert.match(problems[0]!.message, /groupMembers_other/);

  const complete = new Map([
    ["subscriptions.count_one", "{{count}} подписка"],
    ["subscriptions.count_few", "{{count}} подписки"],
    ["subscriptions.count_many", "{{count}} подписок"],
    ["subscriptions.count_other", "{{count}} подписки"],
  ]);
  const noProblems: typeof problems = [];
  normalizePluralKeys(complete, "ru", "ru.ts", noProblems);
  assert.deepEqual(noProblems, []);
});

test("checkCrossSurfaceLocales compares Go CLI locale keys and templates", (t) => {
  const tempDir = fs.mkdtempSync(path.join(os.tmpdir(), "xbond-go-i18n-"));
  t.after(() => fs.rmSync(tempDir, { recursive: true, force: true }));

  const localesDir = path.join(tempDir, "internal/i18n/locales");
  fs.mkdirSync(localesDir, { recursive: true });

  const base = {
    "mode.updated": "Mode preferences updated.",
    "pkce.quota_usage": "Data used: {{.used}} GB / {{.total}} GB",
  };
  fs.writeFileSync(path.join(localesDir, "en.json"), JSON.stringify(base));
  for (const code of ["zh-CN", "zh-HK", "ko", "fa", "ru"]) {
    fs.writeFileSync(
      path.join(localesDir, `${code}.json`),
      JSON.stringify(base),
    );
  }
  fs.writeFileSync(
    path.join(localesDir, "ru.json"),
    JSON.stringify({
      "mode.updated": "Настройки режима обновлены.",
      "pkce.quota_usage": "Использовано: {{.used}} ГБ",
    }),
  );

  const problems = checkCrossSurfaceLocales(tempDir);
  assert.equal(problems.length, 1);
  assert.equal(problems[0]!.key, "pkce.quota_usage");
  assert.match(problems[0]!.message, /Template variables differ/);
});

test("checkTrayI18n catches missing tray locales", (t) => {
  const tempDir = fs.mkdtempSync(path.join(os.tmpdir(), "xbond-tray-test-"));
  t.after(() => fs.rmSync(tempDir, { recursive: true, force: true }));

  const trayDir = path.join(tempDir, "src-tauri/src");
  fs.mkdirSync(trayDir, { recursive: true });

  // Missing RU
  fs.writeFileSync(
    path.join(trayDir, "tray.rs"),
    `pub const ZH_HK: TrayI18n = TrayI18n {};
pub const ZH_CN: TrayI18n = TrayI18n {};
pub const EN_US: TrayI18n = TrayI18n {};
pub const KO: TrayI18n = TrayI18n {};
pub const FA: TrayI18n = TrayI18n {};`,
  );

  const problems = checkTrayI18n(tempDir);
  assert.equal(problems.length, 1);
  assert.match(
    problems[0].message,
    /Missing tray i18n definition for locale 'RU'/,
  );
});

test("checkI18n passes cleanly on actual xbond codebase", async () => {
  const rootDir = fileURLToPath(new URL("../..", import.meta.url));
  const problems = await checkI18n(rootDir);
  assert.deepEqual(problems, []);
});
