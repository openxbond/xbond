import type { Lang } from "@xbond/client/language";

const TRADITIONAL_SUBTAGS = new Set(["hk", "mo", "tw", "hant"]);

/** Maps one BCP-47 tag to a supported language by its primary subtag only. */
export function matchLanguageTag(tag: string): Lang | null {
  const [primary = "", ...rest] = tag.toLowerCase().split(/[-_]/);
  switch (primary) {
    case "zh":
      return rest.some((part) => TRADITIONAL_SUBTAGS.has(part))
        ? "zh_HK"
        : "zh_CN";
    case "ko":
      return "ko";
    case "fa":
    case "prs":
      return "fa";
    case "ru":
      return "ru";
    case "en":
      return "en_US";
    default:
      return null;
  }
}
