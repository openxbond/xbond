import fs from "node:fs";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

export interface I18nProblem {
  file: string;
  key?: string;
  message: string;
}

export type LocaleDict = Record<string, unknown>;

const LOCALES = [
  {
    code: "zh_HK",
    file: "packages/client-ui/src/i18n/messages/zh-hk.ts",
    isBase: true,
  },
  { code: "zh_CN", file: "packages/client-ui/src/i18n/messages/zh-cn.ts" },
  { code: "en_US", file: "packages/client-ui/src/i18n/messages/en-us.ts" },
  { code: "ko", file: "packages/client-ui/src/i18n/messages/ko.ts" },
  { code: "fa", file: "packages/client-ui/src/i18n/messages/fa.ts" },
  { code: "ru", file: "packages/client-ui/src/i18n/messages/ru.ts" },
];

const PLURAL_SUFFIX = /^(.*)_(zero|one|two|few|many|other)$/;

/** CLDR plural categories i18next needs per language (resolved by Intl). */
export function requiredPluralCategories(code: string): string[] {
  const tag = code.replace("_", "-");
  return new Intl.PluralRules(tag).resolvedOptions().pluralCategories;
}

/**
 * Plural-aware key comparison: `x_one`/`x_other` collapse into group `x`, whose
 * forms must match exactly the categories the language needs. Locales may carry
 * a plain `x` base key as well (fallback for count-less callers).
 */
export function normalizePluralKeys(
  map: Map<string, string>,
  code: string,
  file: string,
  problems: I18nProblem[],
): Set<string> {
  const groups = new Map<string, Set<string>>();
  const plain = new Set<string>();
  for (const key of map.keys()) {
    const match = key.match(PLURAL_SUFFIX);
    if (match) {
      const set = groups.get(match[1]) ?? new Set<string>();
      set.add(match[2]);
      groups.set(match[1], set);
    } else {
      plain.add(key);
    }
  }
  const required = requiredPluralCategories(code);
  for (const [base, forms] of groups) {
    for (const category of required) {
      if (!forms.has(category)) {
        problems.push({
          file,
          key: base,
          message: `Missing plural form '${base}_${category}' required by '${code}'`,
        });
      }
    }
  }
  return new Set([...plain, ...groups.keys()]);
}

/**
 * Recursively flatten a nested dictionary into dot-separated paths.
 */
export function flattenDict(obj: unknown, prefix = ""): Map<string, string> {
  const result = new Map<string, string>();
  if (!obj || typeof obj !== "object") return result;

  for (const [key, value] of Object.entries(obj as Record<string, unknown>)) {
    const fullKey = prefix ? `${prefix}.${key}` : key;
    if (typeof value === "string") {
      result.set(fullKey, value);
    } else if (typeof value === "object" && value !== null) {
      const nested = flattenDict(value, fullKey);
      for (const [k, v] of nested) {
        result.set(k, v);
      }
    }
  }
  return result;
}

/**
 * Extract interpolation variable tokens like {{var}} from a template string.
 */
export function extractInterpolationTokens(str: string): string[] {
  const matches = str.match(/\{\{\s*([a-zA-Z0-9_]+)\s*\}\}/g);
  if (!matches) return [];
  return [...new Set(matches.map((m) => m.replace(/[{}]/g, "").trim()))].sort();
}

/**
 * Check if string has broken single-brace template syntax like {variable} instead of {{variable}}.
 */
export function hasBrokenBraces(str: string): string | null {
  // Matches {word} but not {{word}}
  const broken = str.match(/(?<!\{)\{([a-zA-Z0-9_]+)\}(?!\})/);
  return broken ? broken[0] : null;
}

/**
 * Extract Go template variables like {{.name}} from a CLI message.
 */
function extractGoTokens(str: string): string[] {
  const matches = str.match(/\{\{\s*\.?([a-zA-Z0-9_]+)\s*\}\}/g);
  if (!matches) return [];
  return [
    ...new Set(matches.map((m) => m.replace(/[{}.\s]/g, "").trim())),
  ].sort();
}

/**
 * Check UI files for common unlocalized hardcoded text in JSX attributes.
 */
export function checkHardcodedAttributes(rootDir: string): I18nProblem[] {
  const problems: I18nProblem[] = [];
  const uiSrc = path.join(rootDir, "packages/client-ui/src");

  if (!fs.existsSync(uiSrc)) return problems;

  function walk(dir: string) {
    for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
      const full = path.join(dir, entry.name);
      if (entry.isDirectory()) {
        if (
          entry.name === "i18n" ||
          entry.name === "styles" ||
          entry.name === "icons"
        )
          continue;
        walk(full);
      } else if (
        entry.isFile() &&
        /\.(tsx)$/.test(entry.name) &&
        !entry.name.endsWith(".test.tsx")
      ) {
        const content = fs.readFileSync(full, "utf8");
        const lines = content.split("\n");

        for (let i = 0; i < lines.length; i++) {
          const line = lines[i];
          if (line.includes("i18n-ignore")) continue;

          // Check for hardcoded Chinese characters in aria-label / placeholder / title / alt
          for (const attr of ["aria-label", "placeholder", "title", "alt"]) {
            const match = line.match(
              new RegExp(`${attr}=["']([^"']*[\u4e00-\u9fff][^"']*)["']`),
            );
            if (match) {
              problems.push({
                file: path.relative(rootDir, full),
                message: `Line ${i + 1}: hardcoded non-localized text in ${attr}="${match[1]}"`,
              });
            }
          }
        }
      }
    }
  }

  walk(uiSrc);
  return problems;
}

/**
 * Verify desktop tray i18n completeness in src-tauri/src/tray.rs.
 */
export function checkTrayI18n(rootDir: string): I18nProblem[] {
  const problems: I18nProblem[] = [];
  const trayPath = path.join(rootDir, "src-tauri/src/tray.rs");

  if (!fs.existsSync(trayPath)) return problems;

  const content = fs.readFileSync(trayPath, "utf8");
  const requiredLocales = ["ZH_HK", "ZH_CN", "EN_US", "KO", "FA", "RU"];

  for (const loc of requiredLocales) {
    if (
      !content.includes(`const ${loc}: TrayI18n`) &&
      !content.includes(`static ${loc}: TrayI18n`)
    ) {
      problems.push({
        file: "src-tauri/src/tray.rs",
        message: `Missing tray i18n definition for locale '${loc}'`,
      });
    }
  }

  return problems;
}

/**
 * Verify all native, CLI, and documentation surfaces cover the 6 supported languages.
 */
export function checkCrossSurfaceLocales(rootDir: string): I18nProblem[] {
  const problems: I18nProblem[] = [];

  const nsisConf = path.join(rootDir, "src-tauri/tauri.windows.conf.json");
  if (fs.existsSync(nsisConf)) {
    const conf = JSON.parse(fs.readFileSync(nsisConf, "utf8")) as {
      bundle?: { windows?: { nsis?: { languages?: string[] } } };
    };
    const langs = conf.bundle?.windows?.nsis?.languages ?? [];
    for (const req of [
      "English",
      "SimpChinese",
      "TradChinese",
      "Korean",
      "Farsi",
      "Russian",
    ]) {
      if (!langs.includes(req)) {
        problems.push({
          file: "src-tauri/tauri.windows.conf.json",
          message: `Missing NSIS installer language '${req}'`,
        });
      }
    }
  }

  const androidRes = path.join(rootDir, "plugins/xbond/android/src/main/res");
  if (fs.existsSync(androidRes)) {
    const dirs = [
      "values",
      "values-zh-rCN",
      "values-zh-rHK",
      "values-ko",
      "values-fa",
      "values-ru",
    ];
    for (const dir of dirs) {
      for (const file of ["vpn_strings.xml", "update_strings.xml"]) {
        const p = path.join(androidRes, dir, file);
        if (!fs.existsSync(p)) {
          problems.push({
            file: `plugins/xbond/android/src/main/res/${dir}/${file}`,
            message: `Missing Android localization resource '${dir}/${file}'`,
          });
        }
      }
    }
  }

  const iosPlist = path.join(
    rootDir,
    "src-tauri/gen/apple/xbond-app_iOS/Info.plist",
  );
  if (fs.existsSync(iosPlist)) {
    const plist = fs.readFileSync(iosPlist, "utf8");
    for (const code of ["zh-HK", "zh-Hans", "en", "ko", "fa", "ru"]) {
      if (!plist.includes(`<string>${code}</string>`)) {
        problems.push({
          file: "src-tauri/gen/apple/xbond-app_iOS/Info.plist",
          message: `Missing CFBundleLocalizations entry '${code}'`,
        });
      }
    }
  }

  const goLocalesDir = path.join(rootDir, "internal/i18n/locales");
  if (fs.existsSync(goLocalesDir)) {
    const goFiles = ["en", "zh-CN", "zh-HK", "ko", "fa", "ru"];
    for (const code of goFiles) {
      const p = path.join(goLocalesDir, `${code}.json`);
      if (!fs.existsSync(p)) {
        problems.push({
          file: `internal/i18n/locales/${code}.json`,
          message: `Missing Go CLI locale file '${code}.json'`,
        });
      }
    }
    const goBasePath = path.join(goLocalesDir, "en.json");
    if (fs.existsSync(goBasePath)) {
      const goBase = JSON.parse(fs.readFileSync(goBasePath, "utf8")) as Record<
        string,
        string
      >;
      for (const code of goFiles.filter((file) => file !== "en")) {
        const p = path.join(goLocalesDir, `${code}.json`);
        if (!fs.existsSync(p)) continue;
        const dict = JSON.parse(fs.readFileSync(p, "utf8")) as Record<
          string,
          string
        >;
        for (const key of Object.keys(goBase)) {
          if (!(key in dict)) {
            problems.push({
              file: `internal/i18n/locales/${code}.json`,
              key,
              message: `Missing Go CLI message key '${key}'`,
            });
            continue;
          }
          const baseTokens = extractGoTokens(goBase[key] ?? "");
          const locTokens = extractGoTokens(dict[key] ?? "");
          if (baseTokens.join(",") !== locTokens.join(",")) {
            problems.push({
              file: `internal/i18n/locales/${code}.json`,
              key,
              message: `Template variables differ from en.json (${baseTokens.join(", ") || "none"} vs ${locTokens.join(", ") || "none"})`,
            });
          }
        }
        for (const key of Object.keys(dict)) {
          if (!(key in goBase)) {
            problems.push({
              file: `internal/i18n/locales/${code}.json`,
              key,
              message: `Orphaned Go CLI message key not present in en.json: '${key}'`,
            });
          }
        }
      }
    }
  }

  if (fs.existsSync(path.join(rootDir, "README.md"))) {
    for (const name of [
      "README.md",
      "README.zh-HK.md",
      "README.zh-CN.md",
      "README.ko.md",
      "README.fa.md",
      "README.ru.md",
    ]) {
      if (!fs.existsSync(path.join(rootDir, name))) {
        problems.push({
          file: name,
          message: `Missing translated README '${name}'`,
        });
      }
    }
  }

  return problems;
}

/**
 * Main i18n checker runner.
 */
export async function checkI18n(rootDir: string): Promise<I18nProblem[]> {
  const problems: I18nProblem[] = [];

  // 1. Load base locale (zh_HK)
  const baseDef = LOCALES.find((l) => l.isBase)!;
  const basePath = path.join(rootDir, baseDef.file);

  if (!fs.existsSync(basePath)) {
    problems.push({
      file: baseDef.file,
      message: "Base locale file not found",
    });
    return problems;
  }

  const baseModule = await import(pathToFileURL(basePath).href);
  const baseDict = (baseModule.default ?? baseModule) as LocaleDict;
  const baseMap = flattenDict(baseDict);
  const baseNormalized = normalizePluralKeys(
    baseMap,
    baseDef.code,
    baseDef.file,
    problems,
  );

  // 2. Validate all target locales against base
  for (const loc of LOCALES) {
    const locPath = path.join(rootDir, loc.file);
    if (!fs.existsSync(locPath)) {
      problems.push({
        file: loc.file,
        message: `Locale file for '${loc.code}' not found`,
      });
      continue;
    }

    const locModule = await import(pathToFileURL(locPath).href);
    const locDict = (locModule.default ?? locModule) as LocaleDict;
    const locMap = flattenDict(locDict);

    const locFile = loc.file;
    const baseKeys = baseNormalized;
    const locKeys = normalizePluralKeys(locMap, loc.code, locFile, problems);
    for (const key of baseKeys) {
      if (!locKeys.has(key)) {
        problems.push({
          file: loc.file,
          key,
          message: `Missing translation key: '${key}'`,
        });
      }
    }
    for (const key of locKeys) {
      if (!baseKeys.has(key)) {
        problems.push({
          file: loc.file,
          key,
          message: `Orphaned/extra translation key not present in ${baseDef.code}: '${key}'`,
        });
      }
    }

    // Value checks run per concrete key present in both locales.
    for (const [key, val] of locMap) {
      const trimmed = val.trim();
      if (!trimmed) {
        problems.push({
          file: loc.file,
          key,
          message: `Translation string is empty for key: '${key}'`,
        });
        continue;
      }
      const broken = hasBrokenBraces(trimmed);
      if (broken) {
        problems.push({
          file: loc.file,
          key,
          message: `Invalid single-brace interpolation '${broken}' (must be '{{...}}') in key: '${key}'`,
        });
      }
      const baseVal =
        baseMap.get(key) ?? baseMap.get(key.replace(PLURAL_SUFFIX, "$1_other"));
      if (baseVal === undefined) continue;
      const baseTokens = extractInterpolationTokens(baseVal);
      const locTokens = extractInterpolationTokens(trimmed);
      for (const token of baseTokens) {
        if (!locTokens.includes(token)) {
          problems.push({
            file: loc.file,
            key,
            message: `Missing required interpolation token '{{${token}}}' in key: '${key}'`,
          });
        }
      }
      for (const token of locTokens) {
        if (!baseTokens.includes(token)) {
          problems.push({
            file: loc.file,
            key,
            message: `Unexpected interpolation token '{{${token}}}' in key: '${key}'`,
          });
        }
      }
    }
  }

  // 3. Check for hardcoded attributes in UI
  const attrProblems = checkHardcodedAttributes(rootDir);
  problems.push(...attrProblems);

  // 4. Check desktop tray i18n
  const trayProblems = checkTrayI18n(rootDir);
  problems.push(...trayProblems);

  // 5. Check cross-surface native / CLI / README completeness
  const surfaceProblems = checkCrossSurfaceLocales(rootDir);
  problems.push(...surfaceProblems);

  return problems;
}

if (
  process.argv[1] &&
  path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)
) {
  const rootDir = fileURLToPath(new URL("../..", import.meta.url));
  const problems = await checkI18n(rootDir);

  if (problems.length > 0) {
    console.error(
      `\n❌ i18n gate check failed with ${problems.length} problem(s):\n`,
    );
    for (const p of problems) {
      const keyInfo = p.key ? ` [${p.key}]` : "";
      console.error(`  - ${p.file}${keyInfo}: ${p.message}`);
    }
    console.error("");
    process.exitCode = 1;
  } else {
    console.log(
      `✔ i18n check passed: ${LOCALES.length} locales verified across all message keys, tokens, and UI attributes.`,
    );
  }
}
