import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { copyTextToClipboard } from "@/lib/clipboard";

const legacyCopy = vi.hoisted(() => vi.fn());

vi.mock("copy-to-clipboard", () => ({ default: legacyCopy }));

const setSecureContext = (value: boolean) => {
  Object.defineProperty(window, "isSecureContext", { configurable: true, value });
};

const defineClipboard = (writeText?: Clipboard["writeText"]) => {
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: writeText === undefined ? undefined : { writeText },
  });
};

describe("copyTextToClipboard", () => {
  const originalClipboard = Object.getOwnPropertyDescriptor(navigator, "clipboard");
  const originalSecureContext = Object.getOwnPropertyDescriptor(window, "isSecureContext");

  beforeEach(() => {
    legacyCopy.mockReset();
  });

  afterEach(() => {
    if (originalClipboard) Object.defineProperty(navigator, "clipboard", originalClipboard);
    else delete (navigator as { clipboard?: Clipboard }).clipboard;
    if (originalSecureContext) Object.defineProperty(window, "isSecureContext", originalSecureContext);
  });

  it("writes the exact text through the async Clipboard API in a secure context", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    setSecureContext(true);
    defineClipboard(writeText);
    const text = "Price: $1,000 and \\$escaped, math $x + y$";

    await expect(copyTextToClipboard(text)).resolves.toBe(true);

    expect(writeText).toHaveBeenCalledOnce();
    expect(writeText).toHaveBeenCalledWith(text);
    expect(legacyCopy).not.toHaveBeenCalled();
  });

  it("falls back to the legacy path with the same text when the Clipboard API rejects", async () => {
    const writeText = vi.fn().mockRejectedValue(new DOMException("denied", "NotAllowedError"));
    setSecureContext(true);
    defineClipboard(writeText);
    legacyCopy.mockReturnValue(true);
    const text = "costs $5 and $10";

    await expect(copyTextToClipboard(text)).resolves.toBe(true);

    expect(writeText).toHaveBeenCalledWith(text);
    expect(legacyCopy).toHaveBeenCalledOnce();
    expect(legacyCopy).toHaveBeenCalledWith(text);
  });

  it("uses the legacy path outside secure contexts, where navigator.clipboard is absent", async () => {
    setSecureContext(false);
    defineClipboard(undefined);
    legacyCopy.mockReturnValue(true);
    const text = "plain $ text";

    await expect(copyTextToClipboard(text)).resolves.toBe(true);

    expect(legacyCopy).toHaveBeenCalledWith(text);
  });

  it("reports failure without transforming the text when every path fails", async () => {
    const writeText = vi.fn().mockRejectedValue(new DOMException("denied", "NotAllowedError"));
    setSecureContext(true);
    defineClipboard(writeText);
    legacyCopy.mockReturnValue(false);
    const text = "$ untouched";

    await expect(copyTextToClipboard(text)).resolves.toBe(false);

    expect(writeText).toHaveBeenCalledWith(text);
    expect(legacyCopy).toHaveBeenCalledWith(text);
  });

  it("returns false instead of throwing when the legacy path throws", async () => {
    setSecureContext(false);
    defineClipboard(undefined);
    legacyCopy.mockImplementation(() => {
      throw new Error("execCommand unavailable");
    });

    await expect(copyTextToClipboard("$x")).resolves.toBe(false);
  });
});
