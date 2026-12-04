export type InboxFilter = "all" | "unread" | "archived";

export const INBOX_FILTERS: readonly InboxFilter[] = ["all", "unread", "archived"];

/** The inbox owns the `filter` query parameter on /inbox; other routes use it for CEL filters. */
export function parseInboxFilter(search: string): InboxFilter {
  const value = new URLSearchParams(search).get("filter");
  return value === "unread" || value === "archived" ? value : "all";
}

export function withInboxFilter(search: string, filter: InboxFilter): string {
  const params = new URLSearchParams(search);
  if (filter === "all") {
    params.delete("filter");
  } else {
    params.set("filter", filter);
  }
  const query = params.toString();
  return query ? `?${query}` : "";
}
