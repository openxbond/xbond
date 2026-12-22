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
