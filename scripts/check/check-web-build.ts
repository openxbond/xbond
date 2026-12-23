import { readdirSync, readFileSync, statSync } from "node:fs";

const entry = new URL("../../dist/web/index.html", import.meta.url);
if (statSync(entry).size === 0) throw new Error("Empty dist/web/index.html");

// Web build engine floor is Chrome 96 (see vite.config.ts): the Android
// WebView on long-tail devices never parses newer CSS, it drops the whole
// declaration or rule. Three feature families must stay at zero in the
// shipped CSS — range-syntax media queries (Chrome 104+, their loss once
// pinned the desktop sidebar onto phones), @container queries (105+) and
// :has() (105+). Rewrites live in the components (media-query variants and
// render-time child probing in packages/client-ui); this gate keeps them
// from creeping back, including via class strings hiding in comments,
// which Tailwind's content scan happily generates rules for.
const banned: Array<{ name: string; pattern: RegExp }> = [
  {
    name: "range-syntax media query (use min-/max- width instead)",
    pattern: /@media[^{]*\(\s*(?:width|height)\s*(?:>=|<=|>|<)/g,
  },
  {
    name: "range-syntax media query, value-first form",
    pattern:
      /@media[^{]*\(\s*[\d.]+[a-z%]*\s*(?:>=|<=)\s*(?:width|height)\s*\)/g,
  },
  { name: "@container query", pattern: /@container[\s(]/g },
  { name: ":has() selector", pattern: /:has\(/g },
];

const assetsDir = new URL("../../dist/web/assets/", import.meta.url);
const cssFiles = readdirSync(assetsDir).filter((file) => file.endsWith(".css"));
if (cssFiles.length === 0) throw new Error("No CSS assets in dist/web/assets");

const failures: string[] = [];
for (const file of cssFiles) {
  const css = readFileSync(new URL(file, assetsDir), "utf-8");
  for (const { name, pattern } of banned) {
    const hits = css.match(pattern)?.length ?? 0;
    if (hits > 0) failures.push(`${file}: ${hits} × ${name}`);
  }
}
if (failures.length > 0) {
  throw new Error(
    `dist/web CSS breaks the Chrome 96 floor:\n${failures.join("\n")}`,
  );
}

// color-mix fallbacks: Tailwind guards every alpha-color refinement in
// @supports (color: color-mix(...)); engines below Chrome 111 skip the
// whole guard and keep the opaque base twin, which is what made
// announcement banners and error surfaces look wrong on the Chrome 96
// floor. vite.config.ts (cssColorMixFallbacks) clones a statically
// evaluated rgb()/rgba() fallback rule with the identical selector
// immediately before each guard. This gate keeps that coverage from
// silently regressing — e.g. if the plugin stops running or a new
// component path bypasses it.
//
// Coverage rule (structural, no color math): a guarded declaration is
// covered when one of the three constructs right before its guard is a
// rule with the identical selector that declares the same property with
// an rgb()/rgba() literal value. That is the clone signature —
// Tailwind's own base twins use var() or hex, never rgb() literals, so
// a missing clone cannot hide behind the base rule.
//
// Exempt by design (statically unevaluable; the base fallback stays):
// a color-mix whose own argument list mentions currentColor, or a
// runtime custom property from the --tw-* family (set per element,
// e.g. --tw-shadow-alpha as a mix percentage). A new unevaluable form
// must extend this exemption consciously, with its reason recorded.
function blockEnd(css: string, openIdx: number): number {
  let depth = 0;
  let k = openIdx;
  while (k < css.length) {
    const c = css[k]!;
    if (c === "\\") {
      k += 2;
      continue;
    }
    if (c === '"' || c === "'") {
      k += 1;
      while (k < css.length && css[k] !== c) {
        if (css[k] === "\\") k += 1;
        k += 1;
      }
      k += 1;
      continue;
    }
    if (c === "{") depth += 1;
    else if (c === "}") {
      depth -= 1;
      if (depth === 0) return k + 1;
    }
    k += 1;
  }
  return css.length;
}

function precedingRules(
  css: string,
  pos: number,
  count: number,
): Array<{ selector: string; body: string }> {
  const rules: Array<{ selector: string; body: string }> = [];
  let end = pos;
  while (rules.length < count) {
    let j = end - 1;
    while (j >= 0 && /\s/.test(css[j]!)) j -= 1;
    if (j < 0 || css[j] !== "}") break;
    let depth = 0;
    let k = j;
    for (; k >= 0; k -= 1) {
      if (css[k] === "}") depth += 1;
      else if (css[k] === "{") {
        depth -= 1;
        if (depth === 0) break;
      }
    }
    if (k < 0) break;
    let s = k - 1;
    let nest = 0;
    while (s >= 0) {
      const c = css[s]!;
      if (c === "}") {
        if (nest === 0) break;
        nest -= 1;
      } else if (c === "{") nest += 1;
      else if (c === ";" && nest === 0) break;
      s -= 1;
    }
    rules.push({
      selector: css.slice(s + 1, k).trim(),
      body: css.slice(k + 1, j),
    });
    end = s + 1;
  }
  return rules;
}

function mixSpans(value: string): string[] {
  const spans: string[] = [];
  let i = 0;
  while (true) {
    const at = value.indexOf("color-mix(", i);
    if (at === -1) return spans;
    let depth = 0;
    let k = at + "color-mix".length;
    for (; k < value.length; k += 1) {
      if (value[k] === "(") depth += 1;
      else if (value[k] === ")") {
        depth -= 1;
        if (depth === 0) {
          k += 1;
          break;
        }
      }
    }
    spans.push(value.slice(at, k));
    i = k;
  }
}

function isExemptMixDecl(decl: string): boolean {
  const spans = mixSpans(decl.slice(decl.indexOf(":") + 1));
  return (
    spans.length > 0 &&
    spans.every((span) => /currentcolor/i.test(span) || /var\(--tw-/.test(span))
  );
}

const uncovered: string[] = [];
for (const file of cssFiles) {
  const css = readFileSync(new URL(file, assetsDir), "utf-8");
  let i = 0;
  while (true) {
    const at = css.indexOf("@supports", i);
    if (at === -1) break;
    const brace = css.indexOf("{", at);
    if (brace === -1) break;
    if (!css.slice(at, brace).includes("color-mix")) {
      i = brace + 1;
      continue;
    }
    const end = blockEnd(css, brace);
    const body = css.slice(brace + 1, end - 1);
    const innerBrace = body.indexOf("{");
    if (innerBrace !== -1) {
      const selector = body.slice(0, innerBrace).trim();
      const ruleBody = body.slice(
        innerBrace + 1,
        blockEnd(body, innerBrace) - 1,
      );
      const prev = precedingRules(css, at, 3);
      for (const decl of ruleBody.split(";")) {
        if (!decl.includes("color-mix(")) continue;
        if (isExemptMixDecl(decl)) continue;
        const prop = decl.slice(0, decl.indexOf(":")).trim();
        const covered = prev.some(
          (rule) =>
            rule.selector === selector &&
            rule.body
              .split(";")
              .some(
                (candidate) =>
                  candidate.slice(0, candidate.indexOf(":")).trim() === prop &&
                  /rgba?\(/.test(candidate),
              ),
        );
        if (!covered) {
          uncovered.push(
            `${file}: ${selector} { ${prop}: … } has no color-mix fallback`,
          );
        }
      }
    }
    i = end;
  }
}
if (uncovered.length > 0) {
  throw new Error(
    `dist/web CSS has color-mix declarations without a Chrome 96 fallback:\n${uncovered.join("\n")}`,
  );
}
