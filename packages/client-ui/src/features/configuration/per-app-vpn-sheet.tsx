import type { TFunction } from "i18next";
import { Search, Smartphone } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";

import { SegmentedControl } from "@/components/segmented-control";
import { Checkbox } from "@/components/ui/checkbox";
import { Sheet, SheetContent, SheetTitle } from "@/components/ui/sheet";
import { Switch } from "@/components/ui/switch";
import { cn } from "@/lib/utils";
import {
  getSplitTunnelConfig,
  listInstalledApps,
  setSplitTunnelConfig,
  type InstalledApp,
  type SplitTunnelMode,
} from "@/platform/android-bridge";

/**
 * 分應用代理（Per-App VPN）抽屜：三檔模式（全部應用 / 繞過選中 / 僅代理選中）、
 * 應用搜索與系統應用過濾。勾選即存（防抖寫入 SharedPreferences），VPN 運行中
 * 由原生側自動平滑重建隧道，無需手動重連。僅在 Android 宿主掛載。
 */
export function PerAppVpnSheet({
  open,
  onClose,
  onSaved,
}: {
  open: boolean;
  onClose: () => void;
  onSaved?: () => void;
}) {
  return (
    <Sheet
      open={open}
      onOpenChange={(sheetOpen) => {
        if (!sheetOpen) onClose();
      }}
    >
      <SheetContent
        side="bottom"
        aria-describedby={undefined}
        className="flex h-[85dvh] flex-col rounded-t-3xl px-4 pb-[calc(env(safe-area-inset-bottom)+12px)]"
      >
        {/* 面板只在打開時掛載：橋接配置在掛載瞬間讀一次，天然是初始值。 */}
        {open && <PerAppVpnPanel onSaved={onSaved} />}
      </SheetContent>
    </Sheet>
  );
}

function PerAppVpnPanel({ onSaved }: { onSaved?: () => void }) {
  const { t } = useTranslation("configuration");
  const { t: common } = useTranslation("common");
  const [mode, setMode] = useState<SplitTunnelMode>("all");
  const [packages, setPackages] = useState<Set<string>>(new Set());
  const [apps, setApps] = useState<InstalledApp[] | null>(null);
  const [query, setQuery] = useState("");
  const [showSystem, setShowSystem] = useState(false);
  const saveTimerRef = useRef<number | null>(null);
  const pendingSaveRef = useRef<{
    mode: SplitTunnelMode;
    packages: Set<string>;
  } | null>(null);
  const onSavedRef = useRef(onSaved);
  onSavedRef.current = onSaved;

  // 面板打開時掛載：橋接配置異步讀入，到達前保持「全部應用」初值。
  useEffect(() => {
    let cancelled = false;
    void getSplitTunnelConfig().then((config) => {
      if (cancelled) return;
      setMode(config.mode);
      setPackages(new Set(config.packages));
    });
    void listInstalledApps().then((list) => {
      if (!cancelled) setApps(list);
    });
    return () => {
      cancelled = true;
    };
  }, []);

  function commitSave(nextMode: SplitTunnelMode, nextPackages: Set<string>) {
    pendingSaveRef.current = null;
    flushSplitTunnelSave(
      nextMode,
      nextPackages,
      t("perAppVpn.saveFailed"),
      onSavedRef.current,
    );
  }

  // 勾選即存：防抖 800ms 合併連續點擊，一次寫盤一次隧道重建；關閉面板時立即沖刷，避免 800ms 內關窗丟失修改或讀到舊摘要。
  const failMessageRef = useRef(t("perAppVpn.saveFailed"));
  failMessageRef.current = t("perAppVpn.saveFailed");
  useEffect(() => {
    return () => {
      if (saveTimerRef.current !== null) {
        window.clearTimeout(saveTimerRef.current);
        saveTimerRef.current = null;
      }
      const pending = pendingSaveRef.current;
      if (pending) {
        pendingSaveRef.current = null;
        flushSplitTunnelSave(
          pending.mode,
          pending.packages,
          failMessageRef.current,
          onSavedRef.current,
        );
      }
    };
  }, []);

  // 定時器放 ref——存 state 會在連續點擊時讀到過期閉包，清不掉上一個定時器。
  function persist(nextMode: SplitTunnelMode, nextPackages: Set<string>) {
    if (saveTimerRef.current !== null)
      window.clearTimeout(saveTimerRef.current);
    pendingSaveRef.current = { mode: nextMode, packages: nextPackages };
    saveTimerRef.current = window.setTimeout(() => {
      saveTimerRef.current = null;
      commitSave(nextMode, nextPackages);
    }, 800);
  }

  function togglePackage(pkg: string) {
    // next 在事件處理器裡算好，persist 移出 updater：updater 必須是純函數，
    // StrictMode（dev）與並發渲染都可能二次調用它，副作用會翻倍寫盤重建。
    const next = new Set(packages);
    if (next.has(pkg)) next.delete(pkg);
    else next.add(pkg);
    setPackages(next);
    persist(mode, next);
  }

  function switchMode(nextMode: SplitTunnelMode) {
    setMode(nextMode);
    persist(nextMode, packages);
  }

  const filtered = useMemo(() => {
    if (!apps) return [];
    const q = query.trim().toLowerCase();
    return apps.filter(
      (app) =>
        (showSystem || !app.isSystem) &&
        (!q ||
          app.label.toLowerCase().includes(q) ||
          app.packageName.toLowerCase().includes(q)),
    );
  }, [apps, query, showSystem]);

  // 已選應用置頂，勾選狀態一眼可見。
  const ordered = useMemo(() => {
    const selected = filtered.filter((app) => packages.has(app.packageName));
    const rest = filtered.filter((app) => !packages.has(app.packageName));
    return [...selected, ...rest];
  }, [filtered, packages]);

  const modeSummary = perAppVpnSummary(t, mode, packages.size);

  return (
    <>
      <div className="mx-auto mb-1 h-1 w-10 shrink-0 rounded-full bg-border" />
      <SheetTitle className="text-base font-semibold text-foreground">
        {t("perAppVpn.title")}
      </SheetTitle>
      <p className="pb-2 text-xs text-muted-foreground">
        {t("perAppVpn.description")}
      </p>

      <SegmentedControl
        ariaLabel={t("perAppVpn.title")}
        value={mode}
        className="grid w-full grid-cols-3"
        onChange={(value) => switchMode(value as SplitTunnelMode)}
        options={[
          { value: "all", label: t("perAppVpn.modeAll") },
          { value: "disallow", label: t("perAppVpn.modeDisallow") },
          { value: "allow", label: t("perAppVpn.modeAllow") },
        ]}
      />
      <p className="pt-1.5 text-footnote text-muted-foreground">
        {mode === "disallow"
          ? t("perAppVpn.modeDisallowDesc")
          : mode === "allow"
            ? t("perAppVpn.modeAllowDesc")
            : t("perAppVpn.modeAllDesc")}
      </p>

      <div className="flex items-center gap-2 pt-2">
        <div className="relative min-w-0 flex-1">
          <Search
            aria-hidden="true"
            className="pointer-events-none absolute top-1/2 start-2.5 size-3.5 -translate-y-1/2 text-muted-foreground/60"
          />
          <input
            className="h-10 w-full rounded-xl border border-border/80 bg-inset/60 pe-3 ps-8 text-sm text-foreground placeholder:text-muted-foreground hover:border-brand/40 focus:border-brand focus:bg-card focus:outline-none"
            value={query}
            placeholder={t("perAppVpn.searchApps")}
            onChange={(event) => setQuery(event.target.value)}
            aria-label={t("perAppVpn.searchApps")}
          />
        </div>
        <label className="flex shrink-0 cursor-pointer items-center gap-1.5 text-xs text-muted-foreground">
          <Switch
            size="sm"
            checked={showSystem}
            onCheckedChange={setShowSystem}
            aria-label={t("perAppVpn.showSystem")}
          />
          {t("perAppVpn.showSystem")}
        </label>
      </div>

      <div className="mt-2 -mx-1 min-h-0 flex-1 overflow-y-auto">
        {apps === null ? (
          <p className="py-10 text-center text-xs text-muted-foreground">
            {common("loading")}
          </p>
        ) : ordered.length === 0 ? (
          <p className="py-10 text-center text-xs text-muted-foreground">
            {common("empty")}
          </p>
        ) : (
          <ul className="flex list-none flex-col gap-1 p-0">
            {ordered.map((app) => {
              const checked = packages.has(app.packageName);
              return (
                <li key={app.packageName}>
                  <label
                    className={cn(
                      "flex min-h-12 cursor-pointer items-center gap-3 rounded-xl border px-3 py-1.5 transition-colors",
                      checked
                        ? "border-brand/40 bg-inset/60"
                        : "border-transparent hover:bg-inset/60",
                    )}
                  >
                    <Checkbox
                      checked={checked}
                      onCheckedChange={() => togglePackage(app.packageName)}
                      aria-label={app.label}
                    />
                    <span className="grid size-8 shrink-0 place-items-center rounded-lg bg-inset text-muted-foreground">
                      <Smartphone className="size-4" />
                    </span>
                    <span className="min-w-0 flex-1">
                      <span className="block truncate text-sm font-medium text-foreground">
                        {app.label}
                      </span>
                      <span className="block truncate font-mono text-[10px] text-muted-foreground">
                        {app.packageName}
                      </span>
                    </span>
                    {app.isSystem && (
                      <span className="shrink-0 rounded bg-inset px-1.5 py-0.5 text-[10px] text-muted-foreground">
                        {t("perAppVpn.systemBadge")}
                      </span>
                    )}
                  </label>
                </li>
              );
            })}
          </ul>
        )}
      </div>

      <p className="shrink-0 pt-2 text-center text-footnote text-muted-foreground">
        {modeSummary}
      </p>
    </>
  );
}

function flushSplitTunnelSave(
  mode: SplitTunnelMode,
  packages: Set<string>,
  failMessage: string,
  onSaved?: () => void,
) {
  void setSplitTunnelConfig({
    mode,
    packages: [...packages],
  }).then((ok) => {
    if (!ok) {
      toast.error(failMessage, { duration: 6000 });
      return;
    }
    onSaved?.();
  });
}

/** 配置頁行尾的狀態摘要（全部應用 / 繞過 N 個 / 僅代理 N 個）。 */
export function perAppVpnSummary(
  t: TFunction<"configuration">,
  mode: SplitTunnelMode,
  count: number,
): string {
  switch (mode) {
    case "allow":
      return t("perAppVpn.summaryAllow", { number: count });
    case "disallow":
      return count === 0
        ? t("perAppVpn.summaryAll")
        : t("perAppVpn.summaryBypass", { number: count });
    default:
      return t("perAppVpn.summaryAll");
  }
}
