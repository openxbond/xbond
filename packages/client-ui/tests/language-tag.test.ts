import assert from "node:assert/strict";
import test from "node:test";

import { matchLanguageTag } from "../src/i18n/language-tag.ts";

test("matchLanguageTag keys on the primary subtag only", () => {
  assert.equal(matchLanguageTag("en-HK"), "en_US");
  assert.equal(matchLanguageTag("en-RU"), "en_US");
  assert.equal(matchLanguageTag("es-US"), null);
  assert.equal(matchLanguageTag("kok"), null);
  assert.equal(matchLanguageTag("tw"), null);
  assert.equal(matchLanguageTag("zh-TW"), "zh_HK");
  assert.equal(matchLanguageTag("zh-Hant-HK"), "zh_HK");
  assert.equal(matchLanguageTag("zh-SG"), "zh_CN");
  assert.equal(matchLanguageTag("zh"), "zh_CN");
  assert.equal(matchLanguageTag("prs-AF"), "fa");
  assert.equal(matchLanguageTag("ru-RU"), "ru");
});
