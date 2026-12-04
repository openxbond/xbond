import { isTauriRuntime } from "@xbond/client-ui/bootstrap";

const UPDATE_LABELS: Record<string, string> = {
  "zh-HK": "更新控制台",
  "zh-CN": "更新控制台",
  ko: "대시보드 업데이트",
  fa: "به‌روزرسانی داشبورد",
  ru: "Обновить панель",
};

async function registerDashboardWorker() {
  const registration = await navigator.serviceWorker.register("./sw.js");
  const offerUpdate = () => {
    if (
      !registration.waiting ||
      !navigator.serviceWorker.controller ||
      document.getElementById("xbond-update")
    )
      return;
    const button = document.createElement("button");
    button.id = "xbond-update";
    button.className =
      "fixed end-4 bottom-4 z-50 rounded-lg bg-foreground px-4 py-2 text-sm font-medium text-background shadow-lg";
    button.textContent =
      UPDATE_LABELS[document.documentElement.lang] ?? "Update dashboard";
    button.addEventListener(
      "click",
      () => {
        if (!registration.waiting) {
          location.reload();
          return;
        }
        navigator.serviceWorker.addEventListener(
          "controllerchange",
          () => location.reload(),
          { once: true },
        );
        registration.waiting.postMessage({ type: "SKIP_WAITING" });
      },
      { once: true },
    );
    document.body.append(button);
  };
  registration.addEventListener("updatefound", () => {
    registration.installing?.addEventListener("statechange", offerUpdate);
  });
  offerUpdate();
}

if (
  import.meta.env.PROD &&
  import.meta.env.MODE !== "tauri" &&
  !isTauriRuntime() &&
  "serviceWorker" in navigator &&
  location.protocol === "https:" &&
  !document.querySelector('meta[name="localapi-token"]') &&
  !document.querySelector('meta[name="localapi-controller"]')
) {
  void registerDashboardWorker().catch((error: unknown) =>
    console.warn("Dashboard service worker unavailable", error),
  );
}
