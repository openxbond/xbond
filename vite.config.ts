import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { optimize } from "@tailwindcss/node";
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig, type Plugin } from "vite";
import { VitePWA } from "vite-plugin-pwa";

const pkg = JSON.parse(
  fs.readFileSync(new URL("./package.json", import.meta.url), "utf-8"),
);

// Multi-page entries: the desktop shell's splash window loads
// splashscreen.html directly (apps/dashboard/splashscreen.html) while the
// app loads index.html; both land in the build output.
const htmlInputs = {
  main: fileURLToPath(new URL("./apps/dashboard/index.html", import.meta.url)),
  splashscreen: fileURLToPath(
    new URL("./apps/dashboard/splashscreen.html", import.meta.url),
  ),
};

/**
 * Tailwind 只在 build 跑 optimize（lightningcss targets: chrome 111、
 * safari 16.4，只降級 Nesting/MediaQueries）把規則內嵌套的 @supports 拍平；
 * serve 直接輸出編譯器原樣產物，嵌套 @supports 要 Chrome 112+ 才能解析，
 * 舊 WebView（如 Waydroid 的 111）在 dev 上只吃到全色回退，alpha 工具類
 * 全不透明、藥丸文字同色不可見。dev 對 Tailwind 產物跑同一個 transform，
 * 兩端產物一致。運行在 tailwind 的 pre transform 之後、normal 階段。
 */
function tailwindDevOptimize(): Plugin {
  return {
    name: "xbond:tailwind-dev-optimize",
    apply: "serve",
    async transform(code, id) {
      const [filePath] = id.split("?");
      if (!filePath.endsWith(".css") || id.includes("/.vite/")) return null;
      // Tailwind 降級指令的標誌串：只有它的輸出帶這個 @supports 查詢。
      if (!code.includes("color-mix(in lab, red, red)")) return null;
      const result = await optimize(code, { minify: false });
      return { code: result.code, map: result.map };
    },
  };
}

/**
 * 把 CSS 裡的 @layer 整層展開成普通規則（serve 的 transform 與 build 的
 * generateBundle 各跑一次，兩端產物一致）。
 *
 * @layer 要 Chrome 99+ 才支持；更老的 Android WebView（國行 MIUI 機型常年
 * 停在 9x 版）會把 layer 內的規則整段丟棄——Tailwind v4 的產物幾乎全在
 * layer 裡，效果是界面 DOM 正常渲染但零樣式（裸列表、藍鏈接、原圖 Logo）。
 * 展開不改變級聯結果：Tailwind 按 `@layer theme, base, components,
 * utilities` 的聲明順序依次輸出各 layer 區塊，全部展開後相對順序即文件
 * 順序，與 layer 優先級一致；原本不在 layer 裡的規則（@property、
 * @font-face、keyframes）位置不動。
 */
function cssUnwrapLayers(): Plugin {
  return {
    name: "xbond:css-unwrap-layers",
    enforce: "post",
    transform(code, id) {
      const [filePath] = id.split("?");
      if (!filePath.endsWith(".css") || id.includes("/.vite/")) return null;
      if (!code.includes("@layer")) return null;
      return { code: unwrapCascadeLayers(code) };
    },
    generateBundle(_options, bundle) {
      for (const asset of Object.values(bundle)) {
        if (
          asset.type === "asset" &&
          asset.fileName.endsWith(".css") &&
          typeof asset.source === "string" &&
          asset.source.includes("@layer")
        ) {
          asset.source = unwrapCascadeLayers(asset.source);
        }
      }
    },
  };
}

/** 展開一層 @layer：順序聲明（`@layer a, b;`）整句丟棄，區塊改為其內容
 * （遞歸處理嵌套）。掃描跳過注釋與字符串，避免誤傷內容裡的字面量。 */
function unwrapCascadeLayers(css: string): string {
  const n = css.length;
  let out = "";
  let i = 0;
  const skipString = (from: number): number => {
    const quote = css[from];
    let k = from + 1;
    while (k < n) {
      if (css[k] === "\\") k += 2;
      else if (css[k] === quote) return k + 1;
      else k += 1;
    }
    return n;
  };
  const skipComment = (from: number): number => {
    const end = css.indexOf("*/", from + 2);
    return end === -1 ? n : end + 2;
  };
  while (i < n) {
    if (css.startsWith("/*", i)) {
      const stop = skipComment(i);
      out += css.slice(i, stop);
      i = stop;
      continue;
    }
    const ch = css[i]!;
    if (ch === '"' || ch === "'") {
      const stop = skipString(i);
      out += css.slice(i, stop);
      i = stop;
      continue;
    }
    if (css.startsWith("@layer", i) && /[\s{;]/.test(css[i + 6] ?? " ")) {
      let j = i + 6;
      while (j < n && css[j] !== "{" && css[j] !== ";") j += 1;
      if (j >= n) {
        out += css.slice(i);
        break;
      }
      if (css[j] === ";") {
        i = j + 1;
        continue;
      }
      let depth = 0;
      let k = j;
      while (k < n) {
        if (css.startsWith("/*", k)) {
          k = skipComment(k);
          continue;
        }
        const c = css[k]!;
        if (c === '"' || c === "'") {
          k = skipString(k);
          continue;
        }
        if (c === "{") depth += 1;
        else if (c === "}") {
          depth -= 1;
          if (depth === 0) {
            k += 1;
            break;
          }
        }
        k += 1;
      }
      out += unwrapCascadeLayers(css.slice(j + 1, k - 1));
      i = k;
      continue;
    }
    out += ch;
    i += 1;
  }
  return out;
}

/**
 * 為動態視口單位（dvh/dvw 等）補一條經典單位（vh/vw）的回退聲明，插在
 * 原聲明之前：支持 dvh 的引擎照樣用後面的原聲明，不支持的（Chrome 108
 * 以前，含 96 地板的目標 WebView）整條丟棄原聲明、落到回退值。Lightning
 * CSS 的 targets 不處理視口單位（實測 1.33 原樣保留），故在 bundle 階段
 * 補。只處理最內層規則塊（聲明所在處），跳過字符串與注釋。
 */
function cssViewportUnitFallbacks(): Plugin {
  return {
    name: "xbond:css-viewport-unit-fallbacks",
    enforce: "post",
    apply: "build",
    generateBundle(_options, bundle) {
      for (const asset of Object.values(bundle)) {
        if (
          asset.type === "asset" &&
          asset.fileName.endsWith(".css") &&
          typeof asset.source === "string" &&
          /[dsl]v[hw]/.test(asset.source)
        ) {
          asset.source = addViewportUnitFallbacks(asset.source);
        }
      }
    },
  };
}

function addViewportUnitFallbacks(css: string): string {
  const n = css.length;
  let out = "";
  let i = 0;
  // 括號棧：記錄每個 { 的位置與其內是否出現過嵌套 {
  const stack: { start: number; nested: boolean }[] = [];
  const skipString = (from: number): number => {
    const quote = css[from];
    let k = from + 1;
    while (k < n) {
      if (css[k] === "\\") k += 2;
      else if (css[k] === quote) return k + 1;
      else k += 1;
    }
    return n;
  };
  const skipComment = (from: number): number => {
    const end = css.indexOf("*/", from + 2);
    return end === -1 ? n : end + 2;
  };
  while (i < n) {
    if (css.startsWith("/*", i)) {
      const stop = skipComment(i);
      out += css.slice(i, stop);
      i = stop;
      continue;
    }
    const ch = css[i]!;
    if (ch === '"' || ch === "'") {
      const stop = skipString(i);
      out += css.slice(i, stop);
      i = stop;
      continue;
    }
    if (ch === "{") {
      if (stack.length > 0) stack[stack.length - 1]!.nested = true;
      stack.push({ start: out.length, nested: false });
      out += ch;
      i += 1;
      continue;
    }
    if (ch === "}" && stack.length > 0) {
      const frame = stack.pop()!;
      if (!frame.nested) {
        const body = out.slice(frame.start + 1);
        out = out.slice(0, frame.start + 1) + withUnitFallbacks(body);
      }
      out += ch;
      i += 1;
      continue;
    }
    out += ch;
    i += 1;
  }
  return out;
}

/**
 * 為 color-mix 聲明補靜態求值的回退（只在 build 的 generateBundle 跑，
 * 與視口單位回退同位置）。
 *
 * Tailwind 對帶 alpha 的顏色一律輸出「無守衛的粗回退 + @supports
 * (color: color-mix(...)) 守衛內的 color-mix 精修」：不支持 color-mix
 * 的引擎（Chrome 111 以前，含 96 地板）整段跳過守衛，只剩粗回退——多
 * 數是不透明原色，公告橫幅、錯誤提示這類靠半透明底色與邊框著色的組件
 * 因此發怪。本插件對守衛內的每條 color-mix 聲明，按其作用域把變量靜
 * 態求值成 rgba()，克隆一條同選擇器的規則插在守衛之前：舊引擎跳過守
 * 衛、落到克隆值；新引擎照樣被守衛內的原聲明覆蓋，行為不變。未被守
 * 衛包裹的 color-mix 聲明則在同一規則內把回退聲明插在原聲明之前。
 *
 * 作用域口徑：自定義屬性從 :root（亮色）與 .dark（暗色）兩套定義收
 * 集；暗色求值結果不同時另發一條暗色作用域的克隆（普通選擇器前綴
 * :where(.dark, .dark *)，:root/html 目標改用 :root:where(.dark)，
 * 與 .dark 的繼承方式一致）。選擇器本身已限定暗色的規則（dark: 變體
 * 的 :where(.dark, .dark *)）只按暗色求值發一條。currentColor 與運
 * 行期變量（如逐元素設置的 --tw-shadow-alpha）參與的聲明無法靜態求
 * 值，不補、保留粗回退。
 */
function cssColorMixFallbacks(): Plugin {
  return {
    name: "xbond:css-color-mix-fallbacks",
    enforce: "post",
    apply: "build",
    generateBundle(_options, bundle) {
      for (const asset of Object.values(bundle)) {
        if (
          asset.type === "asset" &&
          asset.fileName.endsWith(".css") &&
          typeof asset.source === "string" &&
          asset.source.includes("color-mix(")
        ) {
          asset.source = addColorMixFallbacks(asset.source);
        }
      }
    },
  };
}

type CssNode =
  | { kind: "raw"; text: string }
  | { kind: "block"; prelude: string; body: string; text: string };

/** 把一塊 CSS 切成頂層構造序列（以 ; 結尾的語句與 prelude { body } 塊），
 * 掃描跳過注釋、字符串與反斜槓轉義（如類名裡的 \' 不是字符串起點）、
 * 括號深度內的 ; 與 { 不算邊界。節點 text 拼回去與原文一致，未處理的
 * 構造原樣保留。 */
function scanCssNodes(css: string): CssNode[] {
  const n = css.length;
  const skipString = (from: number): number => {
    const quote = css[from];
    let k = from + 1;
    while (k < n) {
      if (css[k] === "\\") k += 2;
      else if (css[k] === quote) return k + 1;
      else k += 1;
    }
    return n;
  };
  const skipComment = (from: number): number => {
    const end = css.indexOf("*/", from + 2);
    return end === -1 ? n : end + 2;
  };
  const findBlockEnd = (openIdx: number): number => {
    let depth = 0;
    let k = openIdx;
    while (k < n) {
      if (css.startsWith("/*", k)) {
        k = skipComment(k);
        continue;
      }
      const c = css[k]!;
      if (c === "\\") {
        k += 2;
        continue;
      }
      if (c === '"' || c === "'") {
        k = skipString(k);
        continue;
      }
      if (c === "{") depth += 1;
      else if (c === "}") {
        depth -= 1;
        if (depth === 0) return k + 1;
      }
      k += 1;
    }
    return n;
  };
  const nodes: CssNode[] = [];
  let i = 0;
  let start = 0;
  let parens = 0;
  while (i < n) {
    if (css.startsWith("/*", i)) {
      i = skipComment(i);
      continue;
    }
    const ch = css[i]!;
    if (ch === "\\") {
      i += 2;
      continue;
    }
    if (ch === '"' || ch === "'") {
      i = skipString(i);
      continue;
    }
    if (ch === "(") parens += 1;
    else if (ch === ")") parens -= 1;
    else if (ch === "{" && parens === 0) {
      const end = findBlockEnd(i);
      nodes.push({
        kind: "block",
        prelude: css.slice(start, i).trim(),
        body: css.slice(i + 1, end - 1),
        text: css.slice(start, end),
      });
      i = end;
      start = end;
      continue;
    } else if (ch === ";" && parens === 0) {
      nodes.push({ kind: "raw", text: css.slice(start, i + 1) });
      i += 1;
      start = i;
      continue;
    }
    i += 1;
  }
  if (start < n) nodes.push({ kind: "raw", text: css.slice(start) });
  return nodes;
}

/** 按頂層分隔符切分（括號深度 0 處才算），用於選擇器列表、聲明列表與
 * color-mix 的逗號參數。 */
function splitCssTopLevel(text: string, separator: string): string[] {
  const parts: string[] = [];
  let depth = 0;
  let current = "";
  let i = 0;
  while (i < text.length) {
    const ch = text[i]!;
    if (ch === "\\") {
      current += text.slice(i, i + 2);
      i += 2;
      continue;
    }
    if (ch === '"' || ch === "'") {
      let k = i + 1;
      while (k < text.length) {
        if (text[k] === "\\") k += 2;
        else if (text[k] === ch) {
          k += 1;
          break;
        } else k += 1;
      }
      current += text.slice(i, k);
      i = k;
      continue;
    }
    if (ch === "(") depth += 1;
    else if (ch === ")") depth -= 1;
    if (ch === separator && depth === 0) {
      parts.push(current);
      current = "";
    } else current += ch;
    i += 1;
  }
  parts.push(current);
  return parts;
}

function splitCssDeclarations(body: string): string[] {
  return splitCssTopLevel(body, ";")
    .map((decl) => decl.trim())
    .filter((decl) => decl.length > 0);
}

interface ColorMixScopes {
  light: Map<string, string>;
  dark: Map<string, string>;
}

/** 收集 :root（亮色）與 .dark（暗色）兩套自定義屬性定義；暗色圖 =
 * 亮色圖被 .dark 定義覆蓋（與構建產物裡 :root 在前、.dark 在後的級聯
 * 一致）。任意嵌套層級的定義規則都算（:root 也可能落在守衛或媒體查詢
 * 內）。 */
function collectColorMixScopes(css: string): ColorMixScopes {
  const light = new Map<string, string>();
  const darkOverrides = new Map<string, string>();
  const visit = (fragment: string) => {
    for (const node of scanCssNodes(fragment)) {
      if (node.kind !== "block") continue;
      if (node.prelude.startsWith("@")) {
        visit(node.body);
        continue;
      }
      const selectors = splitCssTopLevel(node.prelude, ",").map((s) =>
        s.trim(),
      );
      const target = selectors.every((s) => s === ":root" || s === ":host")
        ? light
        : selectors.every((s) => s === ".dark")
          ? darkOverrides
          : null;
      if (!target) continue;
      for (const decl of splitCssDeclarations(node.body)) {
        const colon = decl.indexOf(":");
        if (colon === -1) continue;
        const prop = decl.slice(0, colon).trim();
        if (prop.startsWith("--")) {
          target.set(prop, decl.slice(colon + 1).trim());
        }
      }
    }
  };
  visit(css);
  const dark = new Map(light);
  for (const [name, value] of darkOverrides) dark.set(name, value);
  return { light, dark };
}

/** 把文本里的 var() 全部按給定作用域遞歸展開；任一變量無定義且無回退
 * 值、或出現循環引用，整體返回 null（不可靜態求值）。 */
function substituteCssVars(
  text: string,
  scope: Map<string, string>,
  seen: Set<string>,
): string | null {
  let out = "";
  let i = 0;
  while (i < text.length) {
    const at = text.indexOf("var(", i);
    if (at === -1) {
      out += text.slice(i);
      break;
    }
    out += text.slice(i, at);
    let depth = 0;
    let k = at + 3;
    for (; k < text.length; k += 1) {
      if (text[k] === "\\") {
        k += 1;
        continue;
      }
      if (text[k] === "(") depth += 1;
      else if (text[k] === ")") {
        depth -= 1;
        if (depth === 0) {
          k += 1;
          break;
        }
      }
    }
    if (depth !== 0) return null;
    const inner = text.slice(at + 4, k - 1);
    const args = splitCssTopLevel(inner, ",");
    const name = (args[0] ?? "").trim();
    if (!name.startsWith("--") || seen.has(name)) return null;
    let resolved: string | null = null;
    const defined = scope.get(name);
    if (defined !== undefined) {
      const nextSeen = new Set(seen);
      nextSeen.add(name);
      resolved = substituteCssVars(defined, scope, nextSeen);
    }
    if (resolved === null && args.length > 1) {
      resolved = substituteCssVars(args.slice(1).join(","), scope, seen);
    }
    if (resolved === null) return null;
    out += resolved;
    i = k;
  }
  return out;
}

interface SrgbColor {
  r: number;
  g: number;
  b: number;
  a: number;
}

const NAMED_COLORS: Record<string, [number, number, number]> = {
  black: [0, 0, 0],
  white: [255, 255, 255],
  red: [255, 0, 0],
  green: [0, 128, 0],
  blue: [0, 0, 255],
  yellow: [255, 255, 0],
  gray: [128, 128, 128],
  grey: [128, 128, 128],
  silver: [192, 192, 192],
  maroon: [128, 0, 0],
  purple: [128, 0, 128],
  fuchsia: [255, 0, 255],
  lime: [0, 255, 0],
  olive: [128, 128, 0],
  navy: [0, 0, 128],
  teal: [0, 128, 128],
  aqua: [0, 255, 255],
  orange: [255, 165, 0],
};

/** sRGB（gamma 通道 0..1）→ Oklab，Ottosson 的標準矩陣。 */
function srgbToOklab(r: number, g: number, b: number) {
  const lin = (c: number) =>
    c <= 0.04045 ? c / 12.92 : Math.pow((c + 0.055) / 1.055, 2.4);
  const R = lin(r);
  const G = lin(g);
  const B = lin(b);
  const l = Math.cbrt(0.4122214708 * R + 0.5363325363 * G + 0.0514459929 * B);
  const m = Math.cbrt(0.2119034982 * R + 0.6806995451 * G + 0.1073969566 * B);
  const s = Math.cbrt(0.0883024619 * R + 0.2817188376 * G + 0.6299787005 * B);
  return {
    l: 0.2104542553 * l + 0.793617785 * m - 0.0040720468 * s,
    a: 1.9779984951 * l - 2.428592205 * m + 0.4505937099 * s,
    b: 0.0259040371 * l + 0.7827717662 * m - 0.808675766 * s,
  };
}

function oklabToSrgb(L: number, A: number, B: number) {
  const l = L + 0.3963377774 * A + 0.2158037573 * B;
  const m = L - 0.1055613458 * A - 0.0638541728 * B;
  const s = L - 0.0894841775 * A - 1.291485548 * B;
  const R =
    4.0767416621 * l ** 3 - 3.3077115913 * m ** 3 + 0.2309699292 * s ** 3;
  const G =
    -1.2684380046 * l ** 3 + 2.6097574011 * m ** 3 - 0.3413193965 * s ** 3;
  const Bl =
    -0.0041960863 * l ** 3 - 0.7034186147 * m ** 3 + 1.707614701 * s ** 3;
  const gam = (c: number) =>
    c <= 0.0031308 ? 12.92 * c : 1.055 * Math.pow(c, 1 / 2.4) - 0.055;
  return { r: gam(R), g: gam(G), b: gam(Bl) };
}

function serializeSrgb({ r, g, b, a }: SrgbColor): string {
  const clamp01 = (v: number) => Math.min(1, Math.max(0, v));
  const R = Math.round(clamp01(r) * 255);
  const G = Math.round(clamp01(g) * 255);
  const B = Math.round(clamp01(b) * 255);
  const A = Math.round(clamp01(a) * 10000) / 10000;
  if (A >= 1) return `rgb(${R}, ${G}, ${B})`;
  return `rgba(${R}, ${G}, ${B}, ${A})`;
}

function parseCssNumber(token: string): number | null {
  const value = Number.parseFloat(token);
  return Number.isFinite(value) ? value : null;
}

/** 通道值：數字（0..255 或 0..1 依函數而定由調用方處理）或百分比。 */
function parseChannel(token: string, scale: number): number | null {
  const t = token.trim();
  if (t.endsWith("%")) {
    const v = parseCssNumber(t.slice(0, -1));
    return v === null ? null : (v / 100) * scale;
  }
  return parseCssNumber(t);
}

function parseAlpha(token: string | undefined): number | null {
  if (token === undefined) return 1;
  return parseChannel(token.trim(), 1);
}

/** CIE Lab（D50）→ sRGB：經 XYZ 與 Bradford 適配到 D65。設計令牌的
 * oklch 定義被 Lightning CSS 降級成 lab() 後落在 :root/.dark 裡，靜態
 * 求值必須能讀。 */
function labToSrgb(L: number, A: number, B: number) {
  const fy = (L * 100 + 16) / 116;
  const fx = fy + A / 500;
  const fz = fy - B / 200;
  const delta = 6 / 29;
  const finv = (t: number) =>
    t > delta ? t ** 3 : 3 * delta ** 2 * (t - 4 / 29);
  const X = 0.9642 * finv(fx);
  const Y = finv(fy);
  const Z = 0.8251 * finv(fz);
  const x65 = 0.9555766 * X - 0.0230393 * Y + 0.0631636 * Z;
  const y65 = -0.0282895 * X + 1.0099416 * Y + 0.0210077 * Z;
  const z65 = 0.0122982 * X - 0.020483 * Y + 1.3299098 * Z;
  const gam = (c: number) =>
    c <= 0.0031308 ? 12.92 * c : 1.055 * Math.pow(c, 1 / 2.4) - 0.055;
  return {
    r: gam(3.2404542 * x65 - 1.5371385 * y65 - 0.4985314 * z65),
    g: gam(-0.969266 * x65 + 1.8760108 * y65 + 0.041556 * z65),
    b: gam(0.0556434 * x65 - 0.2040259 * y65 + 1.0572252 * z65),
  };
}

/** 解析一個顏色字面量為 sRGB（通道不鉗制，混色後再鉗）。支持 hex、
 * rgb()/rgba()（逗號與空格兩種語法）、hsl()/hsla()、命名色、
 * oklab()/oklch()、lab()/lch()；其餘（currentColor 等）返回 null。 */
function parseCssColor(raw: string): SrgbColor | null {
  const text = raw.trim().toLowerCase();
  if (text === "transparent") return { r: 0, g: 0, b: 0, a: 0 };
  const named = NAMED_COLORS[text];
  if (named) {
    return { r: named[0] / 255, g: named[1] / 255, b: named[2] / 255, a: 1 };
  }
  const hex = /^#([0-9a-f]{3,8})$/.exec(text);
  if (hex) {
    const h = hex[1]!;
    if (h.length === 3 || h.length === 4) {
      return {
        r: Number.parseInt(h[0]! + h[0]!, 16) / 255,
        g: Number.parseInt(h[1]! + h[1]!, 16) / 255,
        b: Number.parseInt(h[2]! + h[2]!, 16) / 255,
        a: h.length === 4 ? Number.parseInt(h[3]! + h[3]!, 16) / 255 : 1,
      };
    }
    if (h.length === 6 || h.length === 8) {
      return {
        r: Number.parseInt(h.slice(0, 2), 16) / 255,
        g: Number.parseInt(h.slice(2, 4), 16) / 255,
        b: Number.parseInt(h.slice(4, 6), 16) / 255,
        a: h.length === 8 ? Number.parseInt(h.slice(6, 8), 16) / 255 : 1,
      };
    }
    return null;
  }
  const fn = /^([a-z]+)\((.*)\)$/s.exec(text);
  if (!fn) return null;
  const name = fn[1]!;
  const inner = fn[2]!;
  if (name === "rgb" || name === "rgba") {
    let channels: string[];
    let alpha: string | undefined;
    if (inner.includes(",")) {
      const parts = inner.split(",").map((p) => p.trim());
      if (parts.length !== 3 && parts.length !== 4) return null;
      channels = parts.slice(0, 3);
      alpha = parts[3];
    } else {
      const [main, a] = inner.split("/").map((p) => p.trim());
      channels = (main ?? "").split(/\s+/).filter(Boolean);
      if (channels.length !== 3) return null;
      alpha = a;
    }
    const r = parseChannel(channels[0]!, 1);
    const g = parseChannel(channels[1]!, 1);
    const b = parseChannel(channels[2]!, 1);
    const a = parseAlpha(alpha);
    if (r === null || g === null || b === null || a === null) return null;
    // 逗號語法的數字通道是 0..255，百分比通道已按 1 縮放；以是否帶 %
    // 區分太脆弱，改按數值域判斷：任一通道 > 1 視為 0..255 制。
    const scale = channels.some(
      (c) => !c.includes("%") && (parseCssNumber(c) ?? 0) > 1,
    )
      ? 255
      : 1;
    return { r: r / scale, g: g / scale, b: b / scale, a };
  }
  if (name === "hsl" || name === "hsla") {
    let channels: string[];
    let alpha: string | undefined;
    if (inner.includes(",")) {
      const parts = inner.split(",").map((p) => p.trim());
      if (parts.length !== 3 && parts.length !== 4) return null;
      channels = parts.slice(0, 3);
      alpha = parts[3];
    } else {
      const [main, a] = inner.split("/").map((p) => p.trim());
      channels = (main ?? "").split(/\s+/).filter(Boolean);
      if (channels.length !== 3) return null;
      alpha = a;
    }
    let hue = parseCssNumber(channels[0]!.replace(/(deg|rad|turn|grad)$/, ""));
    if (hue === null) return null;
    if (channels[0]!.endsWith("turn")) hue *= 360;
    else if (channels[0]!.endsWith("rad")) hue *= 180 / Math.PI;
    else if (channels[0]!.endsWith("grad")) hue *= 0.9;
    const sat = parseChannel(channels[1]!, 1);
    const lig = parseChannel(channels[2]!, 1);
    const a = parseAlpha(alpha);
    if (sat === null || lig === null || a === null) return null;
    const c = (1 - Math.abs(2 * lig - 1)) * sat;
    const x = c * (1 - Math.abs(((hue / 60) % 2) - 1));
    const m = lig - c / 2;
    const seg = ((hue % 360) + 360) % 360;
    const [r, g, b] =
      seg < 60
        ? [c, x, 0]
        : seg < 120
          ? [x, c, 0]
          : seg < 180
            ? [0, c, x]
            : seg < 240
              ? [0, x, c]
              : seg < 300
                ? [x, 0, c]
                : [c, 0, x];
    return { r: r + m, g: g + m, b: b + m, a };
  }
  if (name === "oklab" || name === "oklch") {
    const [main, alphaPart] = inner.split("/").map((p) => p.trim());
    const parts = (main ?? "").split(/\s+/).filter(Boolean);
    if (parts.length !== 3) return null;
    const L = parseChannel(parts[0]!, 1);
    const a = parseAlpha(alphaPart);
    if (L === null || a === null) return null;
    let lab: { l: number; a: number; b: number };
    if (name === "oklab") {
      const A = parseChannel(parts[1]!, 0.4);
      const B = parseChannel(parts[2]!, 0.4);
      if (A === null || B === null) return null;
      lab = { l: L, a: A, b: B };
    } else {
      const C = parseChannel(parts[1]!, 0.4);
      let hue = parseCssNumber(parts[2]!.replace(/(deg|rad|turn|grad)$/, ""));
      if (C === null || hue === null) return null;
      if (parts[2]!.endsWith("turn")) hue *= 360;
      else if (parts[2]!.endsWith("rad")) hue *= 180 / Math.PI;
      else if (parts[2]!.endsWith("grad")) hue *= 0.9;
      const rad = (hue * Math.PI) / 180;
      lab = { l: L, a: C * Math.cos(rad), b: C * Math.sin(rad) };
    }
    const rgb = oklabToSrgb(lab.l, lab.a, lab.b);
    return { ...rgb, a };
  }
  if (name === "lab" || name === "lch") {
    const [main, alphaPart] = inner.split("/").map((p) => p.trim());
    const parts = (main ?? "").split(/\s+/).filter(Boolean);
    if (parts.length !== 3) return null;
    const L = parseChannel(parts[0]!, 1);
    const a = parseAlpha(alphaPart);
    if (L === null || a === null) return null;
    let A: number | null;
    let B: number | null;
    if (name === "lab") {
      A = parseChannel(parts[1]!, 125);
      B = parseChannel(parts[2]!, 125);
    } else {
      const C = parseChannel(parts[1]!, 150);
      let hue = parseCssNumber(parts[2]!.replace(/(deg|rad|turn|grad)$/, ""));
      if (C === null || hue === null) return null;
      if (parts[2]!.endsWith("turn")) hue *= 360;
      else if (parts[2]!.endsWith("rad")) hue *= 180 / Math.PI;
      else if (parts[2]!.endsWith("grad")) hue *= 0.9;
      const rad = (hue * Math.PI) / 180;
      A = C * Math.cos(rad);
      B = C * Math.sin(rad);
    }
    if (A === null || B === null) return null;
    const rgb = labToSrgb(L, A, B);
    return { ...rgb, a };
  }
  return null;
}

/** 按 CSS Color 4 的 color-mix 語義混色（預乘 alpha 插值）：百分比缺
 * 省補足 100，總和不足 100 時結果 alpha 再按總和縮放。混色空間支持
 * srgb、oklab、oklch（oklch 先按短弧對齊色相再轉 oklab 混）。 */
function mixCssColors(
  space: string,
  c1: SrgbColor,
  p1: number | null,
  c2: SrgbColor,
  p2: number | null,
): string | null {
  const pct1 = p1 ?? (p2 === null ? 50 : 100 - p2);
  const pct2 = p2 ?? (p1 === null ? 50 : 100 - p1);
  const sum = pct1 + pct2;
  if (sum <= 0) return "rgba(0, 0, 0, 0)";
  const n1 = pct1 / sum;
  const n2 = pct2 / sum;
  const alphaScale = sum < 100 ? sum / 100 : 1;
  const denom = c1.a * n1 + c2.a * n2;
  if (denom === 0) return "rgba(0, 0, 0, 0)";
  // 一方全透明時結果就是另一方的顏色（色相在 alpha 0 時無意義），只
  // 縮放 alpha，與混色空間無關。
  if (c1.a === 0 || c2.a === 0) {
    const other = c1.a === 0 ? c2 : c1;
    return serializeSrgb({ ...other, a: denom * alphaScale });
  }
  let m1: [number, number, number];
  let m2: [number, number, number];
  let back: (v: [number, number, number]) => {
    r: number;
    g: number;
    b: number;
  };
  if (space === "srgb") {
    m1 = [c1.r, c1.g, c1.b];
    m2 = [c2.r, c2.g, c2.b];
    back = (v) => ({ r: v[0], g: v[1], b: v[2] });
  } else if (space === "oklab" || space === "oklch") {
    const o1 = srgbToOklab(c1.r, c1.g, c1.b);
    const o2 = srgbToOklab(c2.r, c2.g, c2.b);
    if (space === "oklch") {
      const chroma1 = Math.hypot(o1.a, o1.b);
      const chroma2 = Math.hypot(o2.a, o2.b);
      if (chroma1 > 1e-4 && chroma2 > 1e-4) {
        const h1 = Math.atan2(o1.b, o1.a);
        const dh = Math.atan2(
          Math.sin(Math.atan2(o2.b, o2.a) - h1),
          Math.cos(Math.atan2(o2.b, o2.a) - h1),
        );
        const target = h1 + dh;
        o2.a = chroma2 * Math.cos(target);
        o2.b = chroma2 * Math.sin(target);
      }
    }
    m1 = [o1.l, o1.a, o1.b];
    m2 = [o2.l, o2.a, o2.b];
    back = (v) => oklabToSrgb(v[0], v[1], v[2]);
  } else {
    return null;
  }
  const mixed: [number, number, number] = [
    (m1[0] * c1.a * n1 + m2[0] * c2.a * n2) / denom,
    (m1[1] * c1.a * n1 + m2[1] * c2.a * n2) / denom,
    (m1[2] * c1.a * n1 + m2[2] * c2.a * n2) / denom,
  ];
  const rgb = back(mixed);
  return serializeSrgb({ ...rgb, a: denom * alphaScale });
}

/** 求值單個 color-mix(...) 表達式（含內部 var 展開）；不可求值返回
 * null。色標本身又是 color-mix 時先遞歸求值内層。 */
function evaluateColorMix(
  expr: string,
  scope: Map<string, string>,
): string | null {
  const inner = expr.slice("color-mix(".length, -1);
  const substituted = substituteCssVars(inner, scope, new Set());
  if (substituted === null) return null;
  const parts = splitCssTopLevel(substituted, ",").map((p) => p.trim());
  if (parts.length !== 3) return null;
  const spaceMatch = /^in\s+([a-z-]+)$/i.exec(parts[0]!);
  if (!spaceMatch) return null;
  const space = spaceMatch[1]!.toLowerCase();
  const stops: Array<{ color: SrgbColor; pct: number | null }> = [];
  for (const part of parts.slice(1)) {
    let colorText = part;
    let pct: number | null = null;
    const pctMatch = /^(.*?)\s+(-?[\d.]+)%$/s.exec(part);
    if (pctMatch) {
      colorText = pctMatch[1]!.trim();
      pct = Number.parseFloat(pctMatch[2]!);
    }
    if (colorText.includes("color-mix(")) {
      const nested = evaluateColorMixValue(colorText, scope);
      if (nested === null) return null;
      colorText = nested;
    }
    const color = parseCssColor(colorText);
    if (color === null) return null;
    stops.push({ color, pct });
  }
  return mixCssColors(
    space,
    stops[0]!.color,
    stops[0]!.pct,
    stops[1]!.color,
    stops[1]!.pct,
  );
}

/** 把一個聲明值裡的 color-mix 逐個（由內向外）靜態求值；任一不可求
 * 值整體返回 null。 */
function evaluateColorMixValue(
  value: string,
  scope: Map<string, string>,
): string | null {
  let current = value;
  for (let guard = 0; guard < 32; guard += 1) {
    const at = current.lastIndexOf("color-mix(");
    if (at === -1) return current;
    let depth = 0;
    let k = at + "color-mix".length;
    for (; k < current.length; k += 1) {
      if (current[k] === "\\") {
        k += 1;
        continue;
      }
      if (current[k] === "(") depth += 1;
      else if (current[k] === ")") {
        depth -= 1;
        if (depth === 0) {
          k += 1;
          break;
        }
      }
    }
    if (depth !== 0) return null;
    const evaluated = evaluateColorMix(current.slice(at, k), scope);
    if (evaluated === null) return null;
    current = current.slice(0, at) + evaluated + current.slice(k);
  }
  return null;
}

/** 暗色作用域下的選擇器改寫：與 .dark 自定義屬性的繼承方式對齊。 */
function darkScopedSelector(selector: string): string {
  return splitCssTopLevel(selector, ",")
    .map((part) => {
      const t = part.trim();
      if (t.startsWith(":root")) return `:root:where(.dark)${t.slice(5)}`;
      if (t.startsWith("html")) return `html:where(.dark)${t.slice(4)}`;
      return `:where(.dark, .dark *) ${t}`;
    })
    .join(",");
}

/** 對守衛內的一條規則生成回退克隆（亮色 + 視情況暗色各一條）；無法
 * 求值的聲明跳過（保留原粗回退），整條都不可求值時返回空串。 */
function buildGuardRuleFallbacks(
  selector: string,
  body: string,
  scopes: ColorMixScopes,
): string {
  const mixDecls = splitCssDeclarations(body).filter((d) =>
    d.includes("color-mix("),
  );
  if (mixDecls.length === 0) return "";
  const darkScoped =
    /:where\(\s*\.dark[\s,)]/.test(selector) ||
    /(^|,)\s*\.dark\s/.test(selector);
  const evaluateAll = (scope: Map<string, string>) => {
    const out = new Map<string, string | null>();
    for (const decl of mixDecls) {
      const colon = decl.indexOf(":");
      if (colon === -1) continue;
      const prop = decl.slice(0, colon).trim();
      out.set(prop, evaluateColorMixValue(decl.slice(colon + 1).trim(), scope));
    }
    return out;
  };
  const light = darkScoped
    ? new Map<string, string | null>()
    : evaluateAll(scopes.light);
  const dark = evaluateAll(scopes.dark);
  const lightDecls: string[] = [];
  const darkDecls: string[] = [];
  for (const decl of mixDecls) {
    const colon = decl.indexOf(":");
    if (colon === -1) continue;
    const prop = decl.slice(0, colon).trim();
    const lightValue = light.get(prop) ?? null;
    const darkValue = dark.get(prop) ?? null;
    if (darkScoped) {
      if (darkValue !== null) darkDecls.push(`${prop}:${darkValue}`);
      continue;
    }
    if (lightValue !== null) lightDecls.push(`${prop}:${lightValue}`);
    if (darkValue !== null && darkValue !== lightValue) {
      darkDecls.push(`${prop}:${darkValue}`);
    }
  }
  let out = "";
  if (darkScoped) {
    if (darkDecls.length > 0) out += `${selector}{${darkDecls.join(";")}}`;
    return out;
  }
  if (lightDecls.length > 0) out += `${selector}{${lightDecls.join(";")}}`;
  if (darkDecls.length > 0) {
    out += `${darkScopedSelector(selector)}{${darkDecls.join(";")}}`;
  }
  return out;
}

function addColorMixFallbacks(css: string): string {
  const scopes = collectColorMixScopes(css);
  const processFragment = (fragment: string): string => {
    let out = "";
    for (const node of scanCssNodes(fragment)) {
      if (node.kind !== "block") {
        out += node.text;
        continue;
      }
      if (
        node.prelude.startsWith("@supports") &&
        node.prelude.includes("color-mix(")
      ) {
        for (const inner of scanCssNodes(node.body)) {
          if (inner.kind === "block" && !inner.prelude.startsWith("@")) {
            out += buildGuardRuleFallbacks(inner.prelude, inner.body, scopes);
          }
        }
        out += node.text;
        continue;
      }
      if (node.prelude.startsWith("@")) {
        out += `${node.prelude}{${processFragment(node.body)}}`;
        continue;
      }
      if (node.body.includes("color-mix(")) {
        // 未被守衛包裹的 color-mix：在同一規則內把回退聲明插在原聲明
        // 之前（亮暗兩值不同時回退取亮色值，暗色差異由守衛路徑負責，
        // 此形態目前產物中不存在，僅作兜底）。
        const decls = splitCssDeclarations(node.body);
        const rebuilt: string[] = [];
        for (const decl of decls) {
          if (decl.includes("color-mix(")) {
            const colon = decl.indexOf(":");
            if (colon !== -1) {
              const prop = decl.slice(0, colon).trim();
              const value = evaluateColorMixValue(
                decl.slice(colon + 1).trim(),
                scopes.light,
              );
              if (value !== null) rebuilt.push(`${prop}:${value}`);
            }
          }
          rebuilt.push(decl);
        }
        out += `${node.prelude}{${rebuilt.join(";")}}`;
        continue;
      }
      out += node.text;
    }
    return out;
  };
  return processFragment(css);
}

/** 把一塊聲明文本裡帶 dvh/dvw/svh/svw/lvh/lvw 的聲明各複製一份單位換成
 * vh/vw 的回退，排在原聲明之前。 */
function withUnitFallbacks(body: string): string {
  if (!/[dsl]v[hw]/.test(body)) return body;
  return body
    .split(";")
    .map((decl) => {
      const colon = decl.indexOf(":");
      if (colon === -1) return decl;
      const prop = decl.slice(0, colon);
      const value = decl.slice(colon + 1);
      if (!/^[a-zA-Z-][a-zA-Z0-9-]*$/.test(prop.trim())) return decl;
      if (!/[dsl]v[hw]/.test(value)) return decl;
      const fallbackValue = value.replace(/(\d)([dsl])v([hw])/g, "$1v$3");
      if (fallbackValue === value) return decl;
      return `${prop}:${fallbackValue};${decl}`;
    })
    .join(";");
}

export default defineConfig((env) => ({
  root: "apps/dashboard",
  define: {
    __APP_VERSION__: JSON.stringify(process.env.XBOND_VERSION || pkg.version),
  },
  // Web 建置（dist/web，Android 殼與 PWA 共用）的引擎地板釘在 Chrome 96：
  // 國行 Android 機型的系統 WebView 常年停在 9x 版，範圍媒體查詢要
  // Chrome 104、dvh 要 108、oklch/color-mix 要 111，96 上整段失效——
  // 媒體查詢全滅時桌面側邊欄常駐手機、內容列被擠成逐字豎排（#44 只補了
  // @layer）。build 時以 Lightning CSS targets 把 CSS 降級到 chrome 96
  // （範圍查詢改寫成經典 min/max、dvh 與現代色函數帶回退），JS target
  // 同步釘住。桌面（tauri 模式）沿用自己的地板，不走這條；serve 不套用，
  // dev 的 Tailwind 產物一致性由 tailwindDevOptimize 另外負責。
  ...(env.command === "build" && env.mode !== "tauri"
    ? {
        css: {
          transformer: "lightningcss" as const,
          lightningcss: { targets: { chrome: 96 << 16 } },
        },
      }
    : {}),
  plugins: [
    // jotai 3 dropped its babel plugin packages; dev-only debug labels are
    // not worth a separate jotai-babel setup.
    env.command === "serve" && react(),
    tailwindcss(),
    tailwindDevOptimize(),
    cssUnwrapLayers(),
    // 視口單位回退只給 web 建置（見上方 css 地板註解）；桌面有自己的地板。
    env.mode !== "tauri" && cssViewportUnitFallbacks(),
    // color-mix 回退同上，只給 web 建置。
    env.mode !== "tauri" && cssColorMixFallbacks(),
    env.mode !== "tauri" &&
      VitePWA({
        injectRegister: false,
        workbox: {
          sourcemap: false,
          navigateFallbackDenylist: [/\/download(?:\/|$)/],
          // The emoji face is Windows-only and 2 MB; precaching it would make
          // every macOS, iOS and Android visitor download it without ever
          // using it. `unicode-range` in styles/emoji-font.css already makes
          // the browser fetch it on first emoji, and the hashed file stays in
          // the HTTP cache afterwards.
          globIgnores: ["**/*.woff2"],
        },
        manifest: {
          icons: [
            {
              src: "./icons/icon-192.png",
              sizes: "192x192",
              type: "image/png",
            },
            {
              src: "./icons/icon-512.png",
              sizes: "512x512",
              type: "image/png",
            },
          ],
          start_url: "./",
          scope: "./",
          short_name: "XBond",
          name: "XBond Dashboard",
          description: "XBond proxy dashboard",
          // Light --background token; the PWA manifest has no dark variant.
          theme_color: "#eff1f8",
          background_color: "#eff1f8",
          display: "standalone",
        },
      }),
  ],
  server: {
    host:
      process.env.TAURI_ENV_PLATFORM === "android"
        ? "0.0.0.0"
        : (process.env.TAURI_DEV_HOST ?? "127.0.0.1"),
    ws:
      process.env.TAURI_ENV_PLATFORM === "android"
        ? { host: "127.0.0.1", clientPort: 1421 }
        : undefined,
    port: env.mode === "tauri" ? 1420 : 3000,
    strictPort: env.mode === "tauri",
    watch: { ignored: ["**/src-tauri/**"] },
  },
  clearScreen: false,
  base: "./",
  // vite 8 resolves the tsconfig alias map natively; the
  // vite-tsconfig-paths plugin is no longer needed.
  resolve: {
    tsconfigPaths: true,
  },
  build: {
    outDir: path.resolve(env.mode === "tauri" ? "dist/desktop" : "dist/web"),
    emptyOutDir: true,
    target:
      env.mode === "tauri"
        ? ["windows", "win32"].includes(
            process.env.TAURI_ENV_PLATFORM ?? process.platform,
          )
          ? "chrome105"
          : // 與 dev 的 tailwindDevOptimize 同一地板（chrome111／safari16.4）。
            // safari13 會讓 lightningcss 把 inset 邏輯屬性降級成「物理屬性 +
            // :lang() RTL 守衛」，但它生成的 :not(:lang(list))／:where(, …)
            // 首項為空——任何引擎都解析不了，整條規則被丟棄（首頁綢帶的
            // end-0 右錨定因此失效）。safari16.4 起邏輯屬性與 :dir() 原生
            // 支持，無需降級，產物與 dev 一致。
            "safari16.4"
        : // Web 地板（見上方 css 註解）：JS 語法同釘 chrome96，防預設值
          // 日後上移把 9x WebView 擋在解析階段。
          "chrome96",
    sourcemap: false,
    reportCompressedSize: false,
    rollupOptions: {
      input: htmlInputs,
      // react-router/jotai/sonner/lucide ship "use client" for RSC frameworks;
      // every module here is client code, so Rolldown dropping the directive
      // is harmless. https://rolldown.rs/in-depth/directives
      checks: { moduleLevelDirective: false },
      output: {
        // keep the vendor bundle split for long-term caching. CodeMirror is
        // excluded: it rides the dynamic import of the raw-source editor, so
        // first paint does not pay for an editor most sessions never open.
        manualChunks(id) {
          if (/@codemirror|@lezer|crelt|style-mod|w3c-keyname/.test(id))
            return undefined;
          if (id.includes("node_modules")) return "vendor";
        },
      },
    },
  },
}));
