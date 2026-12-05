# Fileserver Package

The `fileserver` package serves binary content (attachments, avatars) over plain HTTP instead of gRPC, so that HTTP range requests work — required for Safari video/audio playback ([RFC 9110 §14](https://www.rfc-editor.org/rfc/rfc9110#section-14)). Metadata stays on the gRPC API; only bytes are served here.

## Endpoints

```text
GET /file/attachments/:uid[/:filename]   # attachment binary
    ?thumbnail=true                      # JPEG thumbnail for supported image types
    ?motion=true                         # embedded motion-photo video clip
    ?share_token={uid}                   # access via a memo share link
GET /file/users/:identifier/avatar       # user avatar (by username)
GET /file/users/:identifier/export       # Memos export file of that user (administrators only; HEAD = preflight)
GET  /file/admin/export-batches           # durable batch generation history (administrators only)
POST /file/admin/export-batches          # run the resumable remaining-item batch for one user (administrators only)
GET  /file/admin/export-batches/generations/:generationID
                                         # reopen one published generation and list its records/attachments
GET  /file/admin/export-batches/generations/:generationID/download
                                         # download only a validated, atomically published generation
```

## Authentication

Handled by `server/auth` (see [authenticator.go](../auth/authenticator.go) and [token.go](../auth/token.go) for the constants and token formats). Priority: `Authorization: Bearer` header (access token or personal access token) first, then the refresh token cookie. See `getCurrentUser` in [fileserver.go](fileserver.go).

## Authorization

Attachment access follows memo visibility, evaluated by `core/access.CheckMemoReadContext`:

- Public memo: no auth required (when the instance allows anonymous access)
- Protected memo: any authenticated user
- Private memo: creator only
- Valid `share_token`: grants access to that memo's attachments
- Unlinked attachment (no memo): creator or admin only

Avatars are public on instances that allow anonymous access; private instances require authentication.

The export route requires an instance administrator and may name any user. It streams the ZIP as `core/memoexport`
writes it, admits one export at a time (a second request gets `429`), and charges the caller's `archive_user` budget.
`HEAD` runs the same checks and answers with the headers alone. The archive itself is assembled by `server/api`, which
the server injects as `MemoExporter`; without it the route answers `404`.

The durable batch routes use `core/exportbatch` under `{data_dir}/export-batches`. Each chunk is written to
`tmp/`, closed, reopened with `memoexport.Read`, and atomically renamed into `archives/` only when its actual file
list matches the checkpoint items. Failed or interrupted generations are recorded in `history.json` and their partial
containers are moved to `quarantine/`; their item keys are not acknowledged, so the next run exports the true remaining
set. The history and inspection responses use counts observed by reopening the ZIP; manifest counts remain a
cross-check and mismatch is reported as a warning. The ordinary streaming export route and its duplicate-entry
validation are unchanged.

## Serving behavior

- **Video/audio** are streamed with range-request support (`http.ServeContent` for local and database storage); S3-backed media is proxied with ranged `GetObject` requests.
- **Thumbnails** are generated at max 600px, cached in `{data_dir}/.thumbnail_cache/`, with a semaphore capping concurrent generation. Images with HDR/wide-gamut metadata are served as originals, since re-encoding would strip it.
- **Motion photos** have their embedded video extracted and cached in `{data_dir}/.motion_cache/`.
- **XSS prevention**: script-capable MIME types are rewritten to `application/octet-stream`, non-media files get `Content-Disposition: attachment`, and all responses carry `X-Content-Type-Options: nosniff` plus a restrictive `Content-Security-Policy`.
- **Caching**: public attachments get `public, no-cache`; private ones `private, no-store`; avatars and thumbnails `public, max-age=3600`.

## Testing

Unit tests live in [fileserver_test.go](fileserver_test.go), covering permission checks, streaming, thumbnails, and metadata detection. Manual checks:

```bash
curl "http://localhost:8081/file/attachments/{uid}/file.jpg"
curl -H "Range: bytes=0-999" "http://localhost:8081/file/attachments/{uid}/video.mp4"
```
