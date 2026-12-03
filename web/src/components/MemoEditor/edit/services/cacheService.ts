import { fromJson, type JsonValue, toJson } from "@bufbuild/protobuf";
import type { EditorMode } from "@usememos/editor";
import type { Attachment } from "@/types/proto/api/attachment_service_pb";
import { AttachmentSchema } from "@/types/proto/api/attachment_service_pb";

import { type Location, LocationSchema, Visibility } from "@/types/proto/api/memo_service_pb";
import type { EditorSelection } from "../types/editorController";

export const CACHE_DEBOUNCE_DELAY = 500;

const pendingSaves = new Map<string, number>();
// A selection's shape depends on the editor mode it was taken in, so each one keeps its mode.
const cursors = new Map<string, { selection: EditorSelection; mode: EditorMode }>();
const STRUCTURED_CACHE_ENTRY_KIND = "memos.editor-cache";
const STRUCTURED_CACHE_ENTRY_VERSION = 4;

export interface EditorDraft {
  content: string;
  attachments: Attachment[];
  space?: string;
  visibility?: Visibility;
  /** Undefined for legacy drafts; null explicitly remembers a removed location. */
  location?: Location | null;
  /**
   * Only on the draft of an edit: the memo's update time when the edit began, as an ISO
   * string. A different time on the memo later means it was saved again in between.
   */
  baseUpdateTime?: string;
}

/**
 * `active` is a draft to recover. `discarded` is a tombstone: the user gave the draft up.
 * It is kept so a tab that still holds that same text cannot write it back when it flushes.
 */
export type EditorDraftStatus = "active" | "discarded";

/** A draft as stored, with the state that decides whether it may be restored. */
export interface StoredEditorDraft extends EditorDraft {
  status: EditorDraftStatus;
  /** When this record was written. A newer record is never undone by an older flush. */
  updatedAt: number;
}

const EMPTY_DRAFT: EditorDraft = { content: "", attachments: [] };

/**
 * The latest draft this tab has read or written, per key. It tells a local edit from a
 * flush of text this tab has not changed since, which a newer record in another tab wins.
 */
const knownDrafts = new Map<string, EditorDraft>();

/** The draft fields stored on a record, whether it is active or a tombstone. */
function storedDraftOf(record: StoredEditorDraft): EditorDraft {
  return {
    content: record.content,
    attachments: record.attachments,
    ...(record.location !== undefined ? { location: record.location } : {}),
    ...(record.space !== undefined ? { space: record.space } : {}),
    ...(record.visibility !== undefined ? { visibility: record.visibility } : {}),
    ...(record.baseUpdateTime !== undefined ? { baseUpdateTime: record.baseUpdateTime } : {}),
  };
}

/** The draft a session starts from: a tombstone restores nothing. */
function draftOf(record: StoredEditorDraft): EditorDraft {
  return record.status === "discarded" ? { ...EMPTY_DRAFT } : storedDraftOf(record);
}

function serializeDraft({ content, attachments, location, space, visibility, baseUpdateTime }: EditorDraft): string {
  return JSON.stringify({
    kind: STRUCTURED_CACHE_ENTRY_KIND,
    version: STRUCTURED_CACHE_ENTRY_VERSION,
    baseUpdateTime,
    location: location ? toJson(LocationSchema, location) : null,
    space,
    visibility,
    content,
    attachments: attachments.map((attachment) => toJson(AttachmentSchema, attachment)),
  });
}

/** The fields a draft is compared by; status and write time are not part of its identity. */
function sameDraft(left: EditorDraft, right: EditorDraft): boolean {
  return serializeDraft(left) === serializeDraft(right);
}

function deserializeDraft(raw: string): StoredEditorDraft {
  try {
    const parsed = JSON.parse(raw) as {
      kind?: unknown;
      version?: unknown;
      status?: unknown;
      updatedAt?: unknown;
      content?: unknown;
      attachments?: unknown;
      location?: unknown;
      space?: unknown;
      visibility?: unknown;
      baseUpdateTime?: unknown;
    };
    if (parsed.kind === STRUCTURED_CACHE_ENTRY_KIND && parsed.version === 1 && typeof parsed.content === "string") {
      return { content: parsed.content, attachments: [], status: "active", updatedAt: 0 };
    }
    if (
      parsed.kind === STRUCTURED_CACHE_ENTRY_KIND &&
      (parsed.version === 2 || parsed.version === 3 || parsed.version === STRUCTURED_CACHE_ENTRY_VERSION) &&
      typeof parsed.content === "string"
    ) {
      const attachments = Array.isArray(parsed.attachments)
        ? parsed.attachments.flatMap((value) => {
            try {
              return [fromJson(AttachmentSchema, value as JsonValue, { ignoreUnknownFields: true })];
            } catch {
              return [];
            }
          })
        : [];
      let location: Location | null | undefined;
      if (parsed.version === 3 || parsed.version === STRUCTURED_CACHE_ENTRY_VERSION) {
        location = null;
        if (parsed.location) {
          try {
            location = fromJson(LocationSchema, parsed.location as JsonValue, { ignoreUnknownFields: true });
          } catch {
            /* Ignore malformed metadata. */
          }
        }
      }
      const space = typeof parsed.space === "string" && parsed.space.startsWith("spaces/") ? parsed.space : undefined;
      const visibility = [Visibility.PRIVATE, Visibility.PROTECTED, Visibility.PUBLIC, Visibility.SPACE].includes(
        parsed.visibility as Visibility,
      )
        ? (parsed.visibility as Visibility)
        : undefined;
      const baseUpdateTime = typeof parsed.baseUpdateTime === "string" ? parsed.baseUpdateTime : undefined;
      return {
        status: parsed.status === "discarded" ? "discarded" : "active",
        updatedAt: typeof parsed.updatedAt === "number" && Number.isFinite(parsed.updatedAt) ? parsed.updatedAt : 0,
        content: parsed.content,
        attachments,
        ...(location !== undefined ? { location } : {}),
        space,
        visibility,
        ...(baseUpdateTime !== undefined ? { baseUpdateTime } : {}),
      };
    }
  } catch {
    // Drafts have historically been stored as raw markdown strings.
  }

  return { content: raw, attachments: [], status: "active", updatedAt: 0 };
}

function serializeRecord(draft: EditorDraft, status: EditorDraftStatus, updatedAt: number): string {
  return JSON.stringify({ ...JSON.parse(serializeDraft(draft)), status, updatedAt });
}

/** The stored record under `key`, if there is one and it can be read. */
function readEntry(key: string): StoredEditorDraft | undefined {
  try {
    const raw = localStorage.getItem(key);
    return raw === null ? undefined : deserializeDraft(raw);
  } catch {
    return undefined;
  }
}

function writeEntry(key: string, draft: EditorDraft, status: EditorDraftStatus = "active"): void {
  const stored = readEntry(key);
  const known = knownDrafts.get(key);
  if (stored) {
    const storedDraft = storedDraftOf(stored);
    if (stored.status === "discarded" && sameDraft(draft, storedDraft)) {
      // Another tab gave this same text up. This tab has not changed it since, so flushing it
      // would resurrect the abandoned copy. A tab that has begun a new draft over a tombstone
      // may type the same words again on purpose.
      if (known === undefined || !sameDraft(known, EMPTY_DRAFT)) return;
    }
    if (status === "active" && stored.status === "active" && known && sameDraft(draft, known) && !sameDraft(draft, storedDraft)) {
      // Another tab wrote a newer draft while this tab made no local change. Its flush is stale.
      return;
    }
  }

  // The draft of an edit is kept even when empty: clearing a memo's text is an edit too.
  if (status === "discarded" || draft.baseUpdateTime !== undefined || draft.content.trim() || draft.attachments.length > 0 || draft.space) {
    const updatedAt = Math.max(Date.now(), (stored?.updatedAt ?? 0) + 1);
    localStorage.setItem(key, serializeRecord(draft, status, updatedAt));
    knownDrafts.set(key, draft);
  } else {
    // An emptied composer is not a draft, but the tombstone under it stays: a tab still
    // holding the saved text must not write it back as a new draft after a successful save.
    if (stored?.status === "discarded") {
      knownDrafts.set(key, EMPTY_DRAFT);
      return;
    }
    localStorage.removeItem(key);
    knownDrafts.delete(key);
  }
}

function discardEntry(key: string, draft: EditorDraft): void {
  try {
    writeEntry(key, draft, "discarded");
  } catch {
    // Storage is unavailable; removing what was there is still the useful part.
    try {
      localStorage.removeItem(key);
    } catch {
      // Nothing else can be done.
    }
    knownDrafts.delete(key);
  }
}

export const cacheService = {
  /** The storage key for a draft: the user, then the identity-derived suffix (see `draftKeyFor`). */
  key: (username: string, draftKey?: string): string => {
    return `${username}-${draftKey || ""}`;
  },

  save: (key: string, draft: EditorDraft) => {
    const pendingSave = pendingSaves.get(key);
    if (pendingSave) {
      window.clearTimeout(pendingSave);
    }

    const timeoutId = window.setTimeout(() => {
      pendingSaves.delete(key);

      writeEntry(key, draft);
    }, CACHE_DEBOUNCE_DELAY);

    pendingSaves.set(key, timeoutId);
  },

  saveNow: (key: string, draft: EditorDraft) => {
    const pendingSave = pendingSaves.get(key);
    if (pendingSave) {
      window.clearTimeout(pendingSave);
      pendingSaves.delete(key);
    }

    writeEntry(key, draft);
  },

  load(key: string): string {
    const record = readEntry(key);
    return record && record.status === "active" ? record.content : "";
  },

  /** Whether anything is stored under `key`. */
  has(key: string): boolean {
    const record = readEntry(key);
    return record !== undefined && record.status === "active";
  },

  loadDraft(key: string): EditorDraft {
    const record = readEntry(key);
    if (!record) {
      knownDrafts.set(key, EMPTY_DRAFT);
      return { ...EMPTY_DRAFT };
    }
    const draft = draftOf(record);
    // A tombstone is not a draft: this tab starts from nothing, so text the user types now
    // is a new draft rather than the abandoned one coming back.
    knownDrafts.set(key, record.status === "discarded" ? EMPTY_DRAFT : draft);
    return draft;
  },

  saveCursor(key: string, selection: EditorSelection, mode: EditorMode): void {
    cursors.set(key, { selection, mode });
  },

  /** The caret saved for `key`, unless it was taken in another editor mode. */
  loadCursor(key: string, mode: EditorMode): EditorSelection | undefined {
    const cursor = cursors.get(key);
    return cursor?.mode === mode ? cursor.selection : undefined;
  },

  clear(key: string): void {
    const pendingSave = pendingSaves.get(key);
    if (pendingSave) {
      window.clearTimeout(pendingSave);
      pendingSaves.delete(key);
    }

    const record = readEntry(key);
    if (record === undefined) {
      knownDrafts.delete(key);
      try {
        localStorage.removeItem(key);
      } catch {
        // Storage is unavailable; there is nothing to clear.
      }
    } else {
      discardEntry(key, storedDraftOf(record));
    }
    cursors.delete(key);
  },

  /** Removes a record outright, with no tombstone. Used when the draft has moved to another key. */
  remove(key: string): void {
    const pendingSave = pendingSaves.get(key);
    if (pendingSave) {
      window.clearTimeout(pendingSave);
      pendingSaves.delete(key);
    }

    try {
      localStorage.removeItem(key);
    } catch {
      // Storage is unavailable; there is nothing to remove.
    }
    knownDrafts.delete(key);
    cursors.delete(key);
  },

  /**
   * Gives up the draft under `key`, leaving a tombstone with the text that was abandoned.
   * A tab that still holds that same text cannot write it back.
   */
  discard(key: string, draft: EditorDraft): void {
    const pendingSave = pendingSaves.get(key);
    if (pendingSave) {
      window.clearTimeout(pendingSave);
      pendingSaves.delete(key);
    }

    discardEntry(key, draft);
    cursors.delete(key);
  },

  clearAll(): void {
    for (const timeoutId of pendingSaves.values()) {
      window.clearTimeout(timeoutId);
    }
    pendingSaves.clear();
    cursors.clear();
    knownDrafts.clear();
  },
};
