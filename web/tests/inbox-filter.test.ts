import { describe, expect, it } from "vitest";
import { parseInboxFilter, withInboxFilter } from "@/lib/inbox-filter";

describe("inbox filter URL state", () => {
  it("restores only the supported inbox tabs and defaults unknown values to all", () => {
    expect(parseInboxFilter("")).toBe("all");
    expect(parseInboxFilter("?filter=unread")).toBe("unread");
    expect(parseInboxFilter("?filter=archived")).toBe("archived");
    expect(parseInboxFilter("?filter=displayTime%3A2026-01-01")).toBe("all");
    expect(parseInboxFilter("?filter=UNREAD")).toBe("all");
  });

  it("adds, replaces, and removes the filter query while preserving other params", () => {
    expect(withInboxFilter("", "unread")).toBe("?filter=unread");
    expect(withInboxFilter("?foo=bar", "archived")).toBe("?foo=bar&filter=archived");
    expect(withInboxFilter("?filter=unread&foo=bar", "archived")).toBe("?filter=archived&foo=bar");
    expect(withInboxFilter("?filter=unread&foo=bar", "all")).toBe("?foo=bar");
  });
});
