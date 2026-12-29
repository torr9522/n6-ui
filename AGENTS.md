# AGENTS.md — N6-UI Developer & AI Agent Entry Guide

## 1. Project Identity & Current Baseline
- **Project**: `N6-UI` (`https://github.com/torr9522/n6-ui`)
- **Current Formal Release**: `v0.1.5` (Go module: `github.com/torr9522/n6-ui`, Go `1.26.0`, Node `18+` for UI model tests)
- **Canonical Permanent Install Command**:
  ```bash
  bash <(curl -Ls https://raw.githubusercontent.com/torr9522/n6-ui/main/install.sh)
  ```
- **Pinned Runtime Xray Core**: `Xray 26.5.3 Custom` (Linux amd64 SHA256: `a73db60b5ba3a52629368f1f25f16717381901dc2a376a048bb736a79ed63714`)
- **Shadowsocks Scope**: Legacy Shadowsocks AEAD（`aes-256-gcm` 等）+ Shadowsocks 2022 单用户（`2022-blake3-aes-128-gcm`、`2022-blake3-aes-256-gcm`、`2022-blake3-chacha20-poly1305`；不支持 multi-user / EIH / multi-key）
- **Runtime Identity Compatibility**: Preserves `x-ui` service name (`x-ui`), binary path (`/usr/local/x-ui/x-ui`), database path (`/etc/x-ui/x-ui.db`), CLI (`x-ui`), and API prefix compatibility.

## 2. Recommended Reading Order
Read these documents in order before modifying architecture, routing, database, or release assets:
1. `docs/PROJECT_HANDOVER.md` — product evolution, goals, known limits, zero-dependency onboarding.
2. `docs/ARCHITECTURE.md` — backend/frontend/Xray merge architecture and **feature-to-file index**.
3. `docs/ROUTING_AND_EGRESS.md` — inbounds, egresses, live rule groups, `groupUid`, `syncMode`, priority & coalescing.
4. `docs/DATABASE_AND_MIGRATION.md` — SQLite schema, single-file `journal_mode=delete` contract, write lock, migration SOP.
5. `docs/XRAY_CORE_BASELINE.md` — fixed Xray core provenance, `xray-core/` source & reproducibility contract.
6. `docs/KNOWN_ISSUES_AND_FIXES.md` — verified historical bugs, root causes, and regression guards.
7. `docs/TESTING.md` & `docs/RELEASE.md` — test matrix, isolated netns/mount-ns testing, CI & release checklist.

## 3. Core Invariants (Must Preserve Unless Explicitly Re-scoped)
- **Single-File SQLite Backup Compatibility**: Keep `PRAGMA journal_mode=delete` (do NOT enable WAL) and `?_busy_timeout=10000` with `database.WithWriteLock`. Users rely on copying a single `/etc/x-ui/x-ui.db` file (with panel stopped or SQLite `.backup`) for clean reinstall/migration.
- **No Silent Auto-Direct Fallback**: Failed, disabled, deleted, or Xray-invalid egress targets must isolate to a collision-free `blackhole` outbound — never silently fall back to direct `freedom`.
- **Rule Group Identity & Snapshot Safety**: Custom rule groups use permanent `groupUid` (`uid=...`); historical `snapshot` rules must never auto-relink without explicit user confirmation.
- **Preserved Features**: Total traffic & expiry accounting, single-port Access IP logging, SOCKS/Mixed automatic UDP relay IP, Dokodemo-door/Tunnel routing priority, subscription & share-address compatibility, custom `webBasePath` support via `window.resolvePanelApiUrl`.
- **Intentionally Removed Features**: Legacy firewall IP-count limit, over-limit ban, and port/IP bandwidth rate-limiting were formally removed; removed Xray 26.5.3 transports (`kcp`, legacy `http`/H2, `quic`) are rejected on write and skipped on load.
- **Fixed Xray Core**: Panel `x-ui` and runtime `bin/xray-linux-amd64` are built separately. Do not replace the pinned Xray core SHA256 unless explicitly requested and tested.

## 4. Build & Test Commands
```bash
# Static & unit checks (from repository root)
git diff --check
go vet ./...
CGO_ENABLED=1 go test -count=1 ./...
CGO_ENABLED=1 go test -race -count=1 ./database ./web/service ./web/service/n5 ./web/service/n5/simple

# Frontend model, layout & inline <script> syntax tests
for f in scripts/test-*.js; do node "$f"; done

# Shell script syntax checks
bash -n install.sh install_en.sh x-ui.sh

# Build panel binary (Linux amd64)
CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags "-s -w -buildid=" -o x-ui .
```
- **Never run live integration scripts against host `/etc/x-ui` or `/usr/local/x-ui`**; always isolate with `unshare -m` bind mounts and a dedicated network namespace (see `docs/TESTING.md`).
