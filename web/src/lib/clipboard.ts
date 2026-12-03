import copy from "copy-to-clipboard";

/**
 * Copy plain text to the system clipboard, verbatim. The text handed in is the
 * exact string that reaches the clipboard: no Markdown re-serialization, no
 * escaping (so `$100` stays `$100`, never `\$100`), and no writes back to the
 * caller's data on any path. Returns whether the clipboard accepted the text.
 *
 * The async Clipboard API is preferred in secure contexts; browsers that omit
 * it or reject it (plain-HTTP self-hosting, denied permission, an iframe
 * without the policy) fall back to the same hidden-textarea/`execCommand`
 * path `copy-to-clipboard` provides, so the result text stays identical.
 */
export const copyTextToClipboard = async (text: string): Promise<boolean> => {
  if (window.isSecureContext && typeof navigator.clipboard?.writeText === "function") {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // Permission denied or the document lost focus: try the legacy path before giving up.
    }
  }
  try {
    return copy(text);
  } catch {
    return false;
  }
};
