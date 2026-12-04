export const NOTIFICATION_CHANGED_CHANNEL = "memos-notification-changed";

export interface NotificationChangedMessage {
  type: "notifications-changed";
  at: number;
}

let channel: BroadcastChannel | null | undefined;

function getChannel(): BroadcastChannel | null {
  if (channel !== undefined) return channel;
  try {
    channel = new BroadcastChannel(NOTIFICATION_CHANGED_CHANNEL);
  } catch {
    channel = null;
  }
  return channel;
}

/** Asks other open tabs to refetch the shared notification query after a write. */
export function publishNotificationChanged(): void {
  const target = getChannel();
  if (!target) return;
  const message: NotificationChangedMessage = { type: "notifications-changed", at: Date.now() };
  try {
    target.postMessage(message);
  } catch {
    // Cross-tab sync is a enhancement; window focus and refetch-on-mount still reconcile.
  }
}

/** Subscribes to notification writes from other tabs. Returns an unsubscribe function. */
export function subscribeNotificationChanges(listener: (message: NotificationChangedMessage) => void): () => void {
  const target = getChannel();
  if (!target) return () => {};
  const handleMessage = (event: MessageEvent<NotificationChangedMessage>) => {
    if (event.data?.type === "notifications-changed") listener(event.data);
  };
  target.addEventListener("message", handleMessage);
  return () => target.removeEventListener("message", handleMessage);
}
