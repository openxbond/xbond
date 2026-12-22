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
