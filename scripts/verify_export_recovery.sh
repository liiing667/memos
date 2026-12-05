#!/usr/bin/env bash
set -euo pipefail

# Runs the deterministic export-interruption recovery drill and the HTTP/SQLite
# regression test for the admin batch history. Evidence is written under
# artifacts/export-recovery. The script uses the ambient Go toolchain/cache;
# offline sandboxes can supply GOMODCACHE/GOCACHE/GOTMPDIR as usual.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
ARTIFACT_DIR="${ROOT_DIR}/artifacts/export-recovery"
BATCH_ROOT="${ARTIFACT_DIR}/batch-root"

rm -rf "${ARTIFACT_DIR}"
mkdir -p "${ARTIFACT_DIR}"

export EXPORT_RECOVERY_ARTIFACT_DIR="${ARTIFACT_DIR}"
export EXPORT_RECOVERY_ROOT="${BATCH_ROOT}"

cd "${ROOT_DIR}"

go test -count=1 -v ./core/exportbatch \
  -run '^TestExportBatchInterruptionAndRecoveryDrill$' \
  2>&1 | tee "${ARTIFACT_DIR}/core-drill.log"

go test -count=1 -v ./server/fileserver \
  -run '^(TestWriteMemoExportOrdinaryFullArchivePathUnchanged|TestServeMemoExportBatchRunHistoryInspectAndDownload|TestServeMemoExportBatchInterruptionRecoveryPreservesRemaining)$' \
  2>&1 | tee "${ARTIFACT_DIR}/http-recovery.log"

{
  echo "# Export recovery artifact files"
  echo
  find "${BATCH_ROOT}" -type f -printf '%P\t%s bytes\n' | sort
  echo
  echo "# ZIP validation and entries"
  python3 - "${BATCH_ROOT}" <<'PY'
import pathlib, sys, zipfile
root = pathlib.Path(sys.argv[1])
for path in sorted(list((root / "archives").glob("*.zip")) + list((root / "quarantine").glob("*.zip*"))):
    print(f"\n== {path.relative_to(root)} ({path.stat().st_size} bytes)")
    try:
        with zipfile.ZipFile(path) as archive:
            bad = archive.testzip()
            print("valid_zip=", bad is None)
            for info in archive.infolist():
                print(f"  {info.filename}\t{info.file_size}")
    except Exception as exc:
        print(f"invalid_zip={type(exc).__name__}: {exc}")
PY
} > "${ARTIFACT_DIR}/file-list.txt"

echo "Evidence written to ${ARTIFACT_DIR}"
