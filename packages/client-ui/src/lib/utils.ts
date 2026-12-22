import { clsx, type ClassValue } from "clsx";
import * as React from "react";
import { extendTailwindMerge } from "tailwind-merge";

// The @theme type scale is font-size only (no paired line-height), so it gets
// its own class group: it must beat built-in text-sm/text-xs when both are
// present, but it must never evict leading-* the way Tailwind's own font-size
// utilities do (they carry a line-height).
const twMerge = extendTailwindMerge<"custom-font-size">({
  extend: {
    classGroups: {
      "custom-font-size": [
        {
          text: [
            "caption",
            "label",
            "body",
            "subtitle",
            "title",
            "metric",
            "headline",
            "display",
          ],
        },
      ],
    },
    conflictingClassGroups: {
      "font-size": ["custom-font-size"],
      "custom-font-size": ["font-size"],
    },
  },
});

export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs));
}

/**
 * 直接子元素探測：Chrome 96 地板不支援 :has()，原先用 has-[>…] 依子元素
 * 構成切換的樣式，改由父元件渲染時探測直接子元素、掛條件 class。只認
 * 直接子元素，與原 :has(>…) 的子組合器範圍一致。
 */
export function someDirectChild(
  children: React.ReactNode,
  test: (element: React.ReactElement) => boolean,
): boolean {
  let found = false;
  React.Children.forEach(children, (child) => {
    if (!found && React.isValidElement(child) && test(child)) found = true;
  });
  return found;
}

/** 直接子元素是否為指定元件，或帶指定 data-slot 屬性。 */
export function hasDirectChild(
  children: React.ReactNode,
  type: React.ElementType | null,
  slot: string,
): boolean {
  return someDirectChild(
    children,
    (element) =>
      (type !== null && element.type === type) ||
      (element.props as Record<string, unknown>)["data-slot"] === slot,
  );
}

/**
 * 直接子元素是否含 svg 圖標（原 has-[>svg]）：原生 <svg>，或 lucide 圖標
 * （帶 displayName 的 forwardRef 元件）。本地 iconfont 渲染的是 <i>、不是
 * svg，與原選擇器一致不算在內。
 */
export function hasIconChild(children: React.ReactNode): boolean {
  return someDirectChild(children, (element) => {
    if (element.type === "svg") return true;
    return (
      typeof element.type === "object" &&
      typeof (element.type as { displayName?: unknown }).displayName ===
        "string"
    );
  });
}
