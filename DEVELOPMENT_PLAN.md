# Development Plan — VLX PathFlow

> **Part of the VLX Stream Flow ecosystem — Geospatial & Telemetry tier.**
> Concrete engineering roadmap from repository bootstrap to full 4-service ecosystem integration.

---

## Overview & Effort Summary

| Phase | Milestones | Target Deliverable | Estimated Effort |
| :--- | :--- | :--- | :--- |
| **Phase 0** | M0 (Complete) | Repository scaffold, contracts, architecture, API spec, design memorial | Done |
| **Phase 1 — Core Service & Overlays** | M1 – M4 | Working backend, OsmAnd ingest, exclusion zones, toggleable HUD & Map overlays, Control API | ~15–22 hours (2–3 days) |
| **Phase 2 — Private GUI & Deployment** | M5 – M6 | Svelte 5 Private Ops Map & Admin GUI, visual exclusion-zone editor, systemd installer | ~10–14 hours (1.5–2 days) |
| **Phase 3 — Ecosystem Migration** | M7 | `VLX_FrameFlow` OsmAnd rework, GPS removal from `VLX_ChatBridge`, lockstep contract docs across all 4 repos | ~6–10 hours (1 day) |
| **Phase 4 — Post-1.0 Enhancements** | M8 (Optional) | GPX race routes, checkpoints, reverse-geocoding cache, ChatBridge quick commands | ~15–20 hours (2–3 days) |

**Total to production-ready v1.0 (M1–M7):** ~31–46 hours (**~4–6 focused days**).

---

## Milestone 0 — Repository Bootstrap & Documentation ✅

- [x] Initialize `VLX_PathFlow` Git repository on `main` with GPL v3.0 license and unified VLX Stream Flow conventions.
- [x] Define canonical ports (`8010` ingest/overlays, `127.0.0.1:8780` Control API, `8092` Svelte GUI) and 4-service ecosystem contracts.
- [x] Author [`README.md`](README.md), [`ARCHITECTURE.md`](ARCHITECTURE.md), [`API.md`](API.md), [`MEMORIALE.md`](MEMORIALE.md), and [`DEVELOPMENT_PLAN.md`](DEVELOPMENT_PLAN.md).
- [x] Scaffold `cmd/`, `internal/`, `config/*.template`, `build.sh`, `clean.sh`, `.gitignore`, and `.github/workflows/ci.yml`.

---

## Milestone 1 — Core Configuration, SQLite Storage & Privacy Engine ✅

**Goal:** Establish the persistent foundation and guarantee the server-side privacy invariant before any network endpoints exist.

### Tasks
- **Config (`internal/config`):**
  - Implement YAML loader for `pathflow.settings` (`gopkg.in/yaml.v3`) with `${ENV_VAR}` expansion, tolerant boolean unmarshaling (`true`/`false` canonical, accepting `yes`/`no`), and comment-preserving node-tree writeback (matching `VLX_ChatBridge`).
  - Implement canonical `ResolveConfigPath` priority matching `VLX_ChatBridge` (`-config` flag/arg → `CONFIG_PATH` env → `config/pathflow.settings` → `/opt/VLX_PathFlow/etc/pathflow.settings` → `config/pathflow.settings.template`).
  - Add `fsnotify` watcher for live hot-reloading of module flags and stealth settings.
- **Database (`internal/db`):**
  - Open SQLite (`github.com/mattn/go-sqlite3`) with `WAL`, `foreign_keys(ON)`, and `busy_timeout(5000)`.
  - Implement idempotent schema migrations for `devices`, `privacy_zones`, `teams`, `team_members`, and `positions`.
  - Implement background retention pruner for `positions` (`history_retention_hours`).
- **Privacy Engine (`internal/privacy`):**
  - Implement Haversine distance calculation in kilometers.
  - Implement deterministic/persisted center-offset jitter generator (`zone_center_jitter`, `max_jitter_ratio`) ensuring the user-specified center always stays inside the effective exclusion radius.
  - Implement `Evaluate(device, fix)` gate checking `global_stealth`, `device.stealth`, and all enabled `privacy_zones`.

### Definition of Done
- Unit test suite (`go test ./internal/config ./internal/db ./internal/privacy`) covering edge cases: antimeridian/pole Haversine accuracy, zone boundary + jitter coverage guarantee, cascade deletes, and guaranteed zero leakage when excluded.

---

## Milestone 2 — Unified OsmAnd / Traccar HTTP Ingest & Fleet Wiring ✅

**Goal:** Accept real-time positions from both Android/iOS standard apps and MLVPN-connected `VLX_FrameFlow` SBCs through one unified standard protocol.

### Tasks
- **Ingest Handler (`internal/ingest`):**
  - Implement `GET` and `POST /api/v1/ingest/osmand` auto-detecting all three official Traccar OsmAnd wire formats:
    1. Classic OsmAnd query/form (`id`/`deviceid`, `lat`, `lon`, `speed` in knots by default + `speed_unit` override, `bearing`/`heading`, `altitude`, `accuracy`, `hdop`, `batt` 0..100, `charge`, `valid`, `timestamp`).
    2. Modern **Traccar Client v9+ nested JSON** (`device_id` + `location.coords` single object or batched array; `speed` in `m/s`, `battery.level` `0..1` → `0..100%`, `-1` sentinels → `nil`).
    3. Flat OsmAnd JSON (single object or array).
  - Implement optional secondary **OwnTracks HTTP** endpoint (`POST /api/v1/ingest/owntracks`, `_type: "location"`, `vel` km/h → `m/s`).
  - Normalize all wire formats into one canonical `Fix` struct (`m/s`, meters, UTC, `0..360` bearing, `0..100` battery), validate bounds (`NaN`/`Inf`/range) and `valid=false`, and guard live-state updates against out-of-order buffered fixes (`fix.RecordedAt >= current.RecordedAt`).
  - Support both **external send-only token auth** (constant-time hash lookup on `id` or `token`/`X-PathFlow-Token`) and **MLVPN trusted CIDR fast-lane** (`10.1.0.0/16` matching registered `frameflow` device `slug`).
  - Add per-device token-bucket rate limiter (`golang.org/x/time/rate`) and `modules.ingest_enabled` gate.
  - Always return `200 OK` on valid authenticated fixes masked by privacy zones (no oracle leakage to send-only clients).
- **Fleet Sync (`internal/ingest` / `internal/db`):**
  - Implement read-only parser for `VLX_FrameFlow_SRV`'s `/opt/VLX_FrameFlow/etc/peers.yaml` to auto-upsert `frameflow` devices with derived `10.1.<10+slot>.2` tunnel IPs.

### Definition of Done
- Integration tests simulating *Traccar Client* (Android), *GPSLogger*, and `VLX_FrameFlow` MLVPN pushes.
- Verified rejection of invalid tokens, disabled devices, and malformed coordinates; verified silent masking inside exclusion zones.

---

## Milestone 3 — Scoped WebSocket Hub & Modular VisionBridge Overlays ✅

**Goal:** Deliver both independently toggleable broadcast layers (HUD 1:1 replacement + Live Map) ready to drop into `VLX_VisionBridge` Chromium Z-layers.

### Tasks
- **WebSocket Hub (`internal/ws`):**
  - Implement scoped subscription channels (`mode=hud|map|ops`, filtered by `device`, `team`, or `scope=all` with `include_in_all` enforcement).
  - Implement stale-device watchdog (`stale_timeout_seconds`) emitting `device_stale` transitions.
  - Implement configurable broadcast throttling (`broadcast_interval_ms`) for map clients while keeping HUD updates crisp.
  - Enforce live module toggles: disabling `hud_overlay` or `map_overlay` immediately stops broadcasts to that class and disconnects/blanks active overlay views to free Chromium resources.
- **Overlay 1 — Telemetry HUD (`static/hud_overlay.html`, `static/hud_overlay.js`):**
  - Replicate legacy `VLX_ChatBridge` `static/gps_overlay.html` / `gps_overlay.js` 1:1 (`?device=<slug>&speed=1&alt=1&pos=1&unit=kmh`, transparent background, neon monospace HUD styling, auto-reconnect).
  - Handle `privacy_hidden: true` gracefully (clear coordinates / show subtle masked state rather than freezing the last unmasked fix).
- **Overlay 2 — Live Map (`static/map_overlay.html`, `static/map_overlay.js`):**
  - Render live map via **MapLibre GL JS** (or Leaflet) using configurable `overlays.map.style_url` (default OpenFreeMap).
  - Support single device (smooth follow + heading arrow), team view (colored markers + auto `fitBounds`), and `scope=all` (opt-in devices only).
  - Support optional sanitized breadcrumb polyline (`&trail=1`), labels (`&labels=1`), and clean handling when a device enters an exclusion zone (marker smoothly removed/hidden with optional badge).
- **Overlay Server (`internal/overlays`):**
  - Enforce secret `server.path_prefix` on all overlay and WebSocket routes (no public map routes).
  - Serve blank transparent HTML when the corresponding module (`hud_overlay_enabled` / `map_overlay_enabled`) is disabled.

### Definition of Done
- End-to-end test loading both `/overlay/hud` and `/overlay/map` in Chromium / `VLX_VisionBridge` Z-layers with simulated moving devices entering and exiting circular exclusion zones.

---

## Milestone 4 — Always-On Control API (`127.0.0.1:8780`) ✅

**Goal:** Expose the full authenticated management REST API matching `VLX_ChatBridge` (`8760`) and `VLX_VisionBridge` (`8770`).

### Tasks
- Implement Basic-Auth middleware (constant-time credential check) + unauthenticated `GET /health`.
- Implement all endpoints specified in [`API.md → Section 3`](API.md#3-control-api-rest-surface-1270018780):
  - Status, live module toggles (`POST /api/module`), global & per-device stealth (`POST /api/stealth`).
  - Devices CRUD, one-time token issuance & rotation, FrameFlow `peers.yaml` fleet sync.
  - Per-device circular Exclusion Zones CRUD (`center_lat`, `center_lon`, `radius_km`, `enabled`).
  - Teams CRUD & membership replacement.
  - Live sanitized positions snapshot & VisionBridge overlay URL builder (`GET /api/overlays/urls`).
  - Graceful `POST /api/shutdown`.

### Definition of Done
- HTTP handler tests covering authentication, validation, persistence round-trips, and live state updates.

---

## Milestone 5 — Private Operations Map & Admin GUI (`VLX_PathFlow_frontend`) ✅

**Goal:** Deliver a single-operator Svelte 5 web application embedded into `VLX_PathFlow_frontend` (port `8092`), visually consistent with `VLX_ChatBridge_frontend` and `VLX_VisionBridge_frontend`.

### Tasks
- Initialize `frontend_app/` with Vite + Svelte 5 (matching sibling `frontend_app/package.json` conventions) and reverse-proxy binary in `cmd/frontend/main.go` (Basic Auth via `frontend.settings`).
- **Tab 1 — Live Operations Map (Private):**
  - Real-time map of all fleet and external devices (filterable by All / Team / Single), showing status badges (`live`, `privacy_zone`, `stealth`, `stale`), speed, battery, and optional trails.
  - Quick top-bar controls: **Global Stealth panic button**, **HUD Overlay toggle**, **Map Overlay toggle**, **Ingest toggle**.
- **Tab 2 — Fleet & External Devices:**
  - Create/edit/delete devices, toggle `include_in_all` opt-in and per-device `stealth`, one-click **Sync FrameFlow Fleet (`peers.yaml`)**.
  - For external send-only devices: display one-time **OsmAnd Server URL + Device ID + QR code** for effortless Android/iOS *Traccar Client* setup, plus token rotation.
- **Tab 3 — Exclusion Zones Editor:**
  - Select any device, click on an interactive map (or type coordinates) to set `(center_lat, center_lon)` and adjust `radius_km` with a live visual circle preview; manage multiple zones per device.
- **Tab 4 — Teams & VisionBridge Overlays:**
  - Create/edit teams, assign colors and member devices.
  - One-click **Copy VisionBridge URL** generator for HUD and Map overlays (Single / Team / All Authorized) with query flag toggles (`speed`, `alt`, `pos`, `trail`, `labels`).

### Definition of Done
- `./build.sh` builds both `VLX_PathFlow` and `VLX_PathFlow_frontend` cleanly with embedded Svelte 5 assets, and CI passes on Debian testing.

---

## Milestone 6 — Installer, Systemd Units & VPS Deployment

**Goal:** Match `VLX_ChatBridge`'s root-run installer lifecycle (no `sudo` anywhere — build as unprivileged user, install directly as `root`).

### Tasks
- Implement `./VLX_PathFlow install` CLI subcommand (`internal/install`, mirroring `VLX_ChatBridge/internal/core/install`):
  - Enforce `os.Geteuid() == 0` (`must be run as root`, never invoking `sudo`).
  - Create `/opt/VLX_PathFlow/{bin,etc,var,static}` and copy `VLX_PathFlow`, `VLX_PathFlow_frontend`, and `static/` overlay assets.
  - Perform comment-preserving YAML/KEY=VALUE config merge from `config/pathflow.settings.template` and `config/frontend.settings.template` (never clobbering user-customized keys).
  - Interactively prompt to create a dedicated unprivileged user (`useradd -r -m -s /bin/bash`, default `pathflow`) or reuse an existing non-privileged user.
  - Initialize `/opt/VLX_PathFlow/var/pathflow.db`, update `pathflow_USER` and `database.path` if still at defaults, and `chown -R <user>: /opt/VLX_PathFlow`.
  - Install and enable systemd units (`pathflow.service` and `pathflow-frontend.service`) running as the selected unprivileged user.
- Provide sample Apache reverse-proxy configuration (`config/apache-pathflow.conf.example`) exposing only `/pathflow/` (Basic Auth) and `/api/v1/ingest/osmand` (write-only).

### Definition of Done
- Clean install, restart, and live config reload verified on target Debian VPS alongside FrameFlow Server, ChatBridge, and VisionBridge with zero port conflicts.

---

## Milestone 7 — Cross-Ecosystem Migration (`FrameFlow`, `ChatBridge`, `VisionBridge`)

**Goal:** Complete the transition from the legacy 3-service GPS flow to the unified 4-service architecture.

### 1. `VLX_FrameFlow` Rework
- Update `internal/services/gps/gps.go`:
  - Extend `TPVReport` with `Track float64` (`json:"track"` — heading/bearing).
  - Switch HTTP egress from legacy JSON `POST /api/gps` to the **OsmAnd / Traccar HTTP standard** (`POST <gps_target_url>?id=<device_id>&lat=...&lon=...&altitude=...&speed=...&speed_unit=ms&bearing=...&accuracy=...&timestamp=...`).
  - Add configurable `GPS_DEVICE_ID` (defaulting to hostname / peer name), `GPS_TOKEN` (optional), and `GPS_INTERVAL_SEC` (default `5`) in `config/frameflow.settings.template`.
  - Update default example `gps_target_url` to `http://10.1.10.1:8010/api/v1/ingest/osmand`.
- Update `VLX_FrameFlow/internal/services/gps/gps_test.go` to verify OsmAnd query formatting and field mapping.

### 2. `VLX_ChatBridge` Cleanup (Total Removal of GPS)
- Remove `POST /api/gps` handler and GPS WebSocket broadcasting from `internal/modules/server/` and `internal/modules/chatflow/`.
- Remove `static/gps_overlay.html` and `static/gps_overlay.js`.
- Remove `overlay.gps` config keys from `config/chatbridge.settings.template` and `internal/core/config/` (plus Control API feature flag & Svelte GUI toggle).
- Optionally add example owner webhook commands in `static/chat/` showing how to toggle PathFlow stealth or VisionBridge map layers.

### 3. Lockstep Documentation Sync Across All 4 Repositories
- Update the normative **VLX Stream Flow ecosystem** table, Mermaid diagram, canonical port map, and Contracts #3 & #5 in:
  - `VLX_FrameFlow/ARCHITECTURE.md`, `README.md`, `API.md`
  - `VLX_ChatBridge/ARCHITECTURE.md`, `README.md`, `API.md`
  - `VLX_VisionBridge/ARCHITECTURE.md`, `README.md`, `API.md`
- Verify `VLX_VisionBridge` Z-layer templates referencing legacy `http://127.0.0.1:8000/gps_overlay.html` are updated to `http://127.0.0.1:8010/<path_prefix>/overlay/hud`.

### Definition of Done
- All 4 repositories build and pass `go test ./...`.
- End-to-end live test: SBC (`VLX_FrameFlow`) + Android phone (*Traccar Client*) → `VLX_PathFlow` (with active exclusion zone) → `VLX_VisionBridge` (HUD + Map Z-layers toggled live) → MediaMTX stream output.

---

## Milestone 8 — Optional Post-1.0 Enhancements

Tracked for future iterations once v1.0 is proven in production:
- **Event / Race mode:** GPX route upload overlaid on map, checkpoint geofences, live distance-traveled calculation.
- **Reverse geocoding widget:** Optional city/neighborhood label for HUD & Map overlays backed by a server-side spatial grid cache (respecting Nominatim/Photon rate limits).
- **Extended FrameFlow telemetry:** Display live SBC camera/bonding status indicators on fleet map markers via `vlx_*` OsmAnd extensions.
- **ChatBridge bot commands:** Optional `!where` / `!distance` (respecting privacy zones) or Discord `/stealth` slash command.

---

<sub>VLX PathFlow is part of the **VLX Stream Flow** ecosystem · [FrameFlow](https://github.com/viruslox/VLX_FrameFlow) · [PathFlow](https://github.com/viruslox/VLX_PathFlow) · [VisionBridge](https://github.com/viruslox/VLX_VisionBridge) · [ChatBridge](https://github.com/viruslox/VLX_ChatBridge)</sub>
