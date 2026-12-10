import { useTranslation } from "react-i18next";

import { invokeDesktop, isDesktopApp } from "@/platform/local-api-bootstrap";

/**
 * Desktop frameless-chrome titlebar (Windows/Linux): a 40px drag band whose
 * right edge carries the window controls. macOS keeps native traffic lights
 * (titleBarStyle Overlay in tauri.conf.json), so macOS only gets the drag
 * band. The shell owns minimize/close via app-defined commands;
 * close honors the close-to-tray preference like the tray close.
 *
 * `data-tauri-drag-region="deep"` makes the whole band draggable while the
 * control buttons (clickable elements) block dragging per Tauri's drag.js,
 * so no pointer-events interception is needed.
 */

/** macOS renders native traffic lights; Windows/Linux draw the controls. */
export const IS_MACOS =
  typeof navigator !== "undefined" && /Macintosh/i.test(navigator.userAgent);

/** Windows caption glyph weight: 10x10 px, 1px strokes. */
function CaptionIcon(props: { children: React.ReactNode }) {
  return (
    <svg
      width="10"
      height="10"
      viewBox="0 0 10 10"
      fill="none"
      stroke="currentColor"
      strokeWidth="1"
      aria-hidden="true"
    >
      {props.children}
    </svg>
  );
}

/** Fixed-size main window: maximized state cannot occur. */
export function useMainWindowMaximized(): boolean {
  return false;
}

export function TitleBar() {
  const { t } = useTranslation("titlebar");

  if (!isDesktopApp()) return null;

  const invoke = invokeDesktop();
  const runWindowCommand = (command: string) => () => {
    void invoke?.(command).catch(() => {});
  };

  // The main window is a fixed 960x600 surface: no maximize affordance.
  // Minimize and close keep their native behavior (close honors the
  // close-to-tray preference like the tray close).

  return (
    <header
      data-tauri-drag-region="deep"
      className="z-50 flex h-[var(--titlebar-height)] shrink-0 select-none bg-transparent max-md:hidden"
    >
      {!IS_MACOS && (
        <div className="ms-auto flex items-stretch">
          <button
            type="button"
            onClick={runWindowCommand("minimize_main_window")}
            aria-label={t("minimize")}
            className="flex w-[46px] cursor-default items-center justify-center text-muted-foreground transition-colors duration-[120ms] ease-[var(--ease-out-expo)] motion-reduce:transition-none hover:bg-foreground/[0.06] hover:text-foreground focus-visible:relative focus-visible:z-10 focus-visible:outline focus-visible:outline-1 focus-visible:-outline-offset-2 focus-visible:outline-foreground/70"
          >
            <CaptionIcon>
              <path d="M0.5 5.5h9" />
            </CaptionIcon>
          </button>
          <button
            type="button"
            onClick={runWindowCommand("close_main_window")}
            aria-label={t("close")}
            className="flex w-[46px] items-center justify-center cursor-default text-muted-foreground transition-colors duration-[120ms] ease-[var(--ease-out-expo)] motion-reduce:transition-none hover:bg-destructive hover:text-destructive-foreground focus-visible:relative focus-visible:z-10 focus-visible:outline focus-visible:outline-1 focus-visible:-outline-offset-2 focus-visible:outline-destructive-foreground/70"
          >
            <CaptionIcon>
              <path d="M1 1l8 8M9 1l-8 8" />
            </CaptionIcon>
          </button>
        </div>
      )}
    </header>
  );
}
