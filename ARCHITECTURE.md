# Architecture — VLX PathFlow

> **Part of the VLX Stream Flow ecosystem — Geospatial & Telemetry tier.**
> This document details PathFlow's internal design and its contracts with the sibling services **VLX FrameFlow**, **VLX VisionBridge**, and **VLX ChatBridge**.

VLX PathFlow is a self-hosted, private-first Go service for real-time GPS tracking, fleet & team coordination, server-side privacy enforcement, and broadcast telemetry overlays. It completes the VLX Stream Flow ecosystem as a symmetric **2+2 architecture**: two field-originated **Flow** services (`FrameFlow` for A/V, `PathFlow` for geospatial telemetry) paired with two VPS **Bridge** services (`VisionBridge` for compositing, `ChatBridge` for chat/events/control).

---

## The VLX Stream Flow ecosystem

VLX Stream Flow is a self-hosted, end-to-end broadcasting stack composed of four cooperating services:

| Project | Tier | Responsibility | |
| :--- | :--- | :--- | :--- |
| **[VLX FrameFlow](https://github.com/viruslox/VLX_FrameFlow)** | Edge & Transport | Bonded uplink (MLVPN + MPTCP), RK3588 SBC multi-camera SRT encode, local `gpsd` + OsmAnd telemetry sender, VPS relay | |
| **[VLX PathFlow](https://github.com/viruslox/VLX_PathFlow)** | Geospatial & Telemetry | OsmAnd/Traccar HTTP ingest, fleet & external trackers, teams, server-side exclusion zones, private ops map, modular HUD & map overlays | **← this repository** |
| **[VLX VisionBridge](https://github.com/viruslox/VLX_VisionBridge)** | Composition | Headless Chromium-DOM scene compositor + GStreamer capture → MediaMTX restream | |
| **[VLX ChatBridge](https://github.com/viruslox/VLX_ChatBridge)** | Control & Engagement | Twitch/YouTube events, Discord audio gateway, chat/alert overlays, and the ecosystem command router | |

```mermaid
%%{init: {'theme':'base','themeVariables':{'fontFamily':'ui-monospace, monospace'}}}%%
flowchart LR
    classDef ff  fill:#1f6f5c,stroke:#0b3b30,color:#fff;
    classDef pf  fill:#c2410c,stroke:#7c2d12,color:#fff;
    classDef vb  fill:#3b5bdb,stroke:#1e3a8a,color:#fff;
    classDef cb  fill:#7048e8,stroke:#3b2a86,color:#fff;
    classDef mtx fill:#b08900,stroke:#6b5300,color:#fff;
    classDef ext fill:#495057,stroke:#212529,color:#fff;

    subgraph EDGE["FIELD UNITS & TRACKERS"]
        FFC["FrameFlow Client (Fleet)<br/>cameraman · FFmpeg · gpsd"]:::ff
        EXT["External Trackers (Send-Only)<br/>Android / iOS · OsmAnd / Traccar"]:::ext
    end
    subgraph VPS["REFERENCE VPS · relay + geo + control + composite"]
        FFS["FrameFlow Server<br/>relay · firewall · peers.yaml"]:::ff
        RMTX(("MediaMTX ingest<br/>zero-drop fallback")):::mtx
        PF["PathFlow<br/>OsmAnd ingest · privacy zones<br/>teams · HUD & map overlays"]:::pf
        CB["ChatBridge<br/>events · audio · chat overlays · router"]:::cb
        VB["VisionBridge<br/>Chromium DOM · GStreamer"]:::vb
        VMTX(("MediaMTX egress<br/>RTMPS / TLS")):::mtx
    end
    subgraph PLAT["PLATFORMS"]
        TW["Twitch / YouTube"]:::ext
        DC["Discord"]:::ext
    end

    FFC  -- "SRT · bonded (MLVPN)" --> RMTX
    FFC  -- "OsmAnd HTTP (MLVPN :8010)" --> PF
    EXT  -- "OsmAnd HTTP (HTTPS + token)" --> PF
    FFC  -. "MLVPN tunnel 10.1.10.x" .- FFS
    FFS  -. "peers.yaml (fleet sync)" .- PF
    CB   -- "HTTP relay /api/v1/relay/*" --> FFS
    CB   -- "HTTP Control API :8780" --> PF
    PF   -- "HUD & Map overlays → Z-layer" --> VB
    RMTX -- "WebRTC/WHEP → Z-layer" --> VB
    CB   -- "IPC /tmp/vlx_control.sock" --> VB
    VB   -- "RTMP 127.0.0.1:1999/streamout" --> VMTX
    VMTX -- "RTMPS" --> TW
    CB   -- "EventSub · Helix · API" --> TW
    CB   <-- "voice + chat" --> DC
```

### Reference topology

The reference deployment is a **single VPS** that co-hosts FrameFlow Server, PathFlow, ChatBridge, and VisionBridge (each with its MediaMTX role), reachable from SBC fleet units over the MLVPN tunnel (`10.1.<10+slot>.x`) and from external Android/iOS trackers over an HTTPS reverse proxy (Apache/Nginx). Components may be split across hosts; the contracts below are host-agnostic.

---

## VLX Stream Flow contracts

> These five contracts are **normative for the 4-service ecosystem** and are designed to be kept in lockstep across `VLX_FrameFlow`, `VLX_PathFlow`, `VLX_VisionBridge`, and `VLX_ChatBridge`.

> [!NOTE]
> **Transition from legacy 3-service topology:** Previously, `VLX_FrameFlow` POSTed raw JSON to `VLX_ChatBridge` (`POST /api/gps` on port `8000`) and ChatBridge served `gps_overlay.html`. Under the 4-service topology, GPS ingestion and all geospatial/telemetry overlays move **completely** to `VLX_PathFlow` (port `8010`), `VLX_FrameFlow`'s GPS sender is reworked to emit standard OsmAnd HTTP, and legacy GPS code is removed from `VLX_ChatBridge`.

### Canonical port & endpoint map

| Service | Component | Bind (default) | Purpose |
| :--- | :--- | :--- | :--- |
| FrameFlow | Client API (Gin) | `9090` | `/api/<module>/…` on the SBC |
| FrameFlow | Server relay | `127.0.0.1:9090` | `/api/v1/relay/*`, `/api/v1/peer/:id/*` |
| FrameFlow | Frontend (Svelte) | `8080` | Control panel + telemetry WS `/ws` |
| FrameFlow | MediaMTX ingest | SRT `8890` · RTMP `1935` · RTMPS `1936` · WebRTC `8889` · API `127.0.0.1:9997` | `cameraman` / `wificam` paths |
| FrameFlow | gpsd | `1198` | local SBC GPS daemon |
| **PathFlow** | **Ingest & Overlay Server** | **`8010`** | **OsmAnd/Traccar HTTP ingest, WS `/ws`, `/overlay/hud`, `/overlay/map`** |
| **PathFlow** | **Control API** | **`127.0.0.1:8780`** | **management REST (Basic Auth)** |
| **PathFlow** | **Frontend (Svelte)** | **`8092`** | **Private ops map & admin GUI → Control API** |
| ChatBridge | Server (chat/alert overlays) | `8000` | alerts, chat, emotes, scenes overlays |
| ChatBridge | Control API | `127.0.0.1:8760` | management REST |
| ChatBridge | Frontend (Svelte) | `8090` | GUI → control API |
| ChatBridge | Connector | `/tmp/vlx_control.sock` | IPC **writer** → VisionBridge |
| VisionBridge | Control API | `127.0.0.1:8770` | management REST |
| VisionBridge | Frontend (Svelte) | `8091` | GUI → control API |
| VisionBridge | Overlay/WS server | `50051` | Chromium DOM sync + `webrtc.html` WHEP player |
| VisionBridge | Connector | `/tmp/vlx_control.sock` | IPC **listener** ← ChatBridge |
| VisionBridge | MediaMTX egress | RTMP `1999` · RTMPS `1937` · SRT `8891` | `streamout` restream |

> [!WARNING]
> **Co-location deconfliction:** on the single-VPS reference topology all four services occupy non-overlapping default ports: Ingest/Overlays (`8000` ChatBridge, `8010` PathFlow), Control APIs (`8760` ChatBridge, `8770` VisionBridge, `8780` PathFlow), and Web GUIs (`8080` FrameFlow, `8090` ChatBridge, `8091` VisionBridge, `8092` PathFlow).

### 1. Connector (IPC) contract — ChatBridge → VisionBridge

Transport: **newline-delimited JSON over a Unix domain socket** (`/tmp/vlx_control.sock`). ChatBridge is the writer (`connector.ipc_control_out`); VisionBridge is the listener (`connector.ipc_control_in`).

Envelope:

```json
{ "event_id": "uuid", "timestamp": 1700000000, "action": "…", "target": "…", "payload": { "enabled": true, "text": "…" } }
```

| `action` | `target` | `payload` | Effect on VisionBridge |
| :--- | :--- | :--- | :--- |
| `set_input_state` | `stream` | `{enabled}` | Enable/disable output; disabling SIGKILLs GStreamer. |
| `set_input_state` | `overlay@layerN` | `{enabled, text=path}` | Toggle Z-layer *N*; set its path when enabling (if `text` is non-empty). |
| `set_input_state` | `volume@layerN` | `{text="0..100"}` | Set Z-layer *N* volume (live, no restart). |
| `reload` | `chromium` | `{}` | Restart the Chromium DOM engine. |
| `apply_template` | — | `{text=template_filename}` | Apply a stored Z-layout template. |

### 2. Command / webhook contract — ChatBridge → FrameFlow

ChatBridge reaches the SBC through the FrameFlow **Server relay**, never the SBC API directly:

```text
POST http://127.0.0.1:9090/api/v1/relay/<path>      →  MLVPN  →  SBC /api/<path>
POST http://127.0.0.1:9090/api/v1/peer/<id>/<path>  →  MLVPN  →  peer SBC /api/<path>
```

### 3. GPS telemetry contract — FrameFlow & External Trackers → PathFlow

All telemetry sources push positions using the **OsmAnd / Traccar HTTP standard** (`GET` or `POST /api/v1/ingest/osmand`, default port `8010`), with optional **OwnTracks HTTP** (`POST /api/v1/ingest/owntracks`) normalizing into the same canonical internal `Fix` (`m/s`, meters, UTC):

```text
POST http://10.1.10.1:8010/api/v1/ingest/osmand?id=backpack-01&lat=45.4642&lon=9.1900&altitude=120.5&speed=12.3&speed_unit=ms&bearing=84.2&accuracy=5.2&timestamp=1700000000
```

- **Standard clients (Android / iOS):** supports all three official Traccar OsmAnd wire formats transparently — Classic OsmAnd query/form (`GET`/`POST`, speed in **knots** by default), **Modern Traccar Client v9+ nested JSON** (`device_id` + `location.coords`, speed in **`m/s`**, `battery.level` `0..1`, single or batched offline array), and Flat OsmAnd JSON — plus optional OwnTracks HTTP (`_type: "location"`).
- **Fleet fast-lane (`VLX_FrameFlow`):** SBC clients read local `gpsd` (`TPV` reports on port `1198`) and send the same OsmAnd HTTP payload (`speed_unit=ms`) over the encrypted MLVPN tunnel (`10.1.<10+slot>.x`). On trusted MLVPN CIDRs, PathFlow maps registered fleet peers directly (optionally synced with `peers.yaml`) and ingests extra `vlx_*` fields (e.g. `epx`, bonding/camera status).

### 4. Media-path contract — FrameFlow → VisionBridge

SBC cameras → FrameFlow Client FFmpeg **SRT (bonded, MLVPN)** → FrameFlow Server **MediaMTX** (`cameraman`/`wificam`, SRT `8890`, zero-drop `/offline` fallback) → VisionBridge consumes the feed as a **Chromium Z-layer** → VisionBridge composites and restreams onward.

### 5. Geospatial overlay & control contract — PathFlow ↔ VisionBridge / ChatBridge

- **PathFlow → VisionBridge:** VisionBridge loads PathFlow overlays as standard Chromium Z-layers (`<iframe>`):
  - **Telemetry HUD (1:1 replacement of legacy ChatBridge `gps_overlay.html`):** `http://127.0.0.1:8010/<path_prefix>/overlay/hud?device=<slug>&speed=1&alt=1&pos=1`
  - **Live Map overlay:** `http://127.0.0.1:8010/<path_prefix>/overlay/map?device=<slug>` (or `?team=<slug>` or `?scope=all`)
- **ChatBridge → PathFlow:** ChatBridge can issue HTTP webhooks to `http://127.0.0.1:8780/api/…` (Basic Auth) to trigger emergency stealth/pause, toggle `hud_overlay_enabled` / `map_overlay_enabled`, or combine a PathFlow action with a VisionBridge IPC `overlay@layerN` switch in a single `multi_action` command.

---

## Operational model (Private-only, Single Operator)

PathFlow is intentionally designed as a **single-operator, private-map platform** (comparable to a transport fleet dispatcher or a broadcast control room):

- **No public viewer map:** Viewers never connect directly to PathFlow. They see maps and telemetry exclusively as composited layers inside the broadcast stream via VisionBridge. This eliminates public traffic spikes, tile-server quota abuse, self-registration flows, and unauthorized scraping.
- **Single operator:** One authenticated administrator operates the private Svelte 5 Operations Map & Admin GUI (`VLX_PathFlow_frontend`, port `8092`) to manage devices, teams, exclusion zones, module toggles, and VisionBridge overlay URLs.
- **Two device classes:**
  1. **`frameflow` (Fleet):** SBC units running `VLX_FrameFlow` (e.g., IRL backpacks, fleet vehicles). Wired over MLVPN (`10.1.<10+slot>.x`), optionally auto-discovered from FrameFlow Server's `peers.yaml`.
  2. **`external` (Send-Only):** Android/iOS smartphones or GPS trackers carried by race participants, guests, or extra staff. They receive an isolated write-only ingest ID/token for an OsmAnd-compatible app; they **cannot** query maps, see other devices, or access the operator panel.
- **View scopes & consent:**
  - **Single device:** renders one specific device (`device=<slug>`).
  - **Team:** renders all active members of an operator-defined team (`team=<slug>`), with team/device colors and automatic map framing (`fitBounds`).
  - **All authorized:** renders only devices where the operator has explicitly enabled `include_in_all = true` (`scope=all`).

---

## Processing pipeline & Server-side Privacy Zones

Every incoming coordinate passes through a strict, non-bypassable server-side pipeline:

```text
HTTP Ingest (OsmAnd)
  → 1. Rate limit & input validation (lat ∈ [-90, 90], lon ∈ [-180, 180])
  → 2. Device authentication (token lookup OR trusted MLVPN CIDR + fleet slug)
  → 3. Unit normalization (speed → m/s internally; knots default for OsmAnd, override via speed_unit)
  → 4. Privacy & Exclusion Gate (STRICTLY SERVER-SIDE):
       a. Global stealth OR per-device stealth active? → drop coords, emit privacy_blackout
       b. For each enabled privacy_zone on device:
          compute Haversine distance from effective_center (center + optional fixed jitter)
          if distance_km <= zone.radius_km → drop coords, emit privacy_blackout
  → 5. Sanitized state update (in-RAM latest position + optional SQLite history if history_enabled)
  → 6. Scoped WebSocket fan-out (only to enabled overlay modules: HUD / Map / Operator GUI)
```

### Privacy Zone anti-triangulation jitter

If a circular exclusion zone of radius `R` is centered directly on a sensitive location (e.g. a home), an observer watching a live stream could mark multiple points where the tracker disappears and reconstruct the exact center of the circle.

To mitigate this without complicating UX, each `privacy_zone` stores the user-configured `(center_lat, center_lon, radius_km)` plus a **persisted pseudo-random offset** (`effective_lat`, `effective_lon`, shifted by up to `max_jitter_ratio * radius_km`, default 25%) generated once on zone creation/update when `privacy.zone_center_jitter: true`. The configured center remains strictly covered while the exclusion boundary is shifted unpredictably.

> [!CAUTION]
> **Hard invariant:** Coordinates rejected by a privacy zone or stealth switch are **never** written to the `positions` history table and **never** transmitted over any WebSocket channel — including overlays.

---

## Modular overlays & resource optimization

Headless Chromium rendering inside `VLX_VisionBridge` consumes CPU/RAM proportional to active DOM complexity and map tile rendering. PathFlow therefore splits visual output into **two completely independent, runtime-toggleable modules**:

1. **Telemetry HUD (`modules.hud_overlay_enabled`, `/overlay/hud`)**
   - Drop-in **1:1 visual and functional replacement** of legacy `VLX_ChatBridge` `gps_overlay.html` / `gps_overlay.js`.
   - Zero map libraries, zero external tile requests, negligible CPU/RAM.
   - Supports `?device=<slug>&speed=1&alt=1&pos=1&unit=kmh` (falling back to showing all three blocks when no display flags are passed, and to `overlays.hud.default_device` if `device` is omitted).
   - Emits the same `{"type": "gps", "data": {…}}` WebSocket envelope (plus `privacy_hidden: true` when masked so the HUD cleanly displays `--` / `HIDDEN` instead of freezing stale coordinates).
2. **Live Map (`modules.map_overlay_enabled`, `/overlay/map`)**
   - Lightweight interactive-grade vector/raster map rendered via **MapLibre GL JS** (or Leaflet fallback) using a configurable tile style (default **OpenFreeMap** / Carto, avoiding OSM public tile scraping policies).
   - Supports single device (`?device=`), team (`?team=`), and all-authorized (`?scope=all`) views with smooth marker updates, heading arrow, optional breadcrumb trail (`&trail=1`), and automatic `fitBounds` padding for multi-marker views.
   - Throttled WebSocket push (`broadcast_interval_ms`, default `1000 ms`) to keep Chromium paint cost minimal.
   - When `map_overlay_enabled: false`, the server refuses map tile initialization and renders an empty transparent DOM (or HTTP 503/blank page) and halts map WS broadcasts, reclaiming Chromium resources immediately.

---

## Data model (SQLite WAL)

Single SQLite database (`/opt/VLX_PathFlow/var/pathflow.db`) opened with `journal_mode(WAL)`, `foreign_keys(ON)`, and `busy_timeout(5000)`:

| Table | Columns (key fields) | Purpose |
| :--- | :--- | :--- |
| `devices` | `id`, `slug` (UNIQUE), `display_name`, `kind` (`frameflow` \| `external`), `ingest_token_hash`, `color`, `mlvpn_ip`, `enabled`, `stealth`, `include_in_all`, `last_seen_at`, `created_at` | Fleet units and send-only external trackers. |
| `privacy_zones` | `id`, `device_id` (FK → `devices`, CASCADE), `label`, `center_lat`, `center_lon`, `radius_km`, `effective_lat`, `effective_lon`, `enabled` | Per-device automatic circular exclusion areas. |
| `teams` | `id`, `slug` (UNIQUE), `name`, `color`, `description`, `created_at` | Groups for events, races, and multi-crew operations. |
| `team_members` | `team_id` (FK → `teams`), `device_id` (FK → `devices`), `role` | Many-to-many device↔team assignments. |
| `positions` | `id`, `device_id` (FK → `devices`), `lat`, `lon`, `alt`, `speed_ms`, `bearing`, `accuracy`, `battery`, `recorded_at` | Optional sanitized breadcrumb history (auto-pruned by `history_retention_hours`; never stores excluded points). |

---

## Project structure

```text
VLX_PathFlow/
├── cmd/
│   ├── pathflow/main.go          # Main backend binary (ingest, privacy engine, WS hub, overlays, Control API)
│   └── frontend/main.go          # Standalone Svelte 5 GUI reverse proxy (private operations map & admin)
├── config/
│   ├── pathflow.settings.template
│   └── frontend.settings.template
├── internal/
│   ├── config/                   # YAML parsing, fsnotify hot-reload, comment-preserving writes
│   ├── db/                       # SQLite WAL pool, migrations, repositories, retention pruning
│   ├── ingest/                   # OsmAnd/Traccar HTTP parser, unit normalization, MLVPN/token auth
│   ├── privacy/                  # Haversine exclusion zone evaluator, center jitter, stealth gate
│   ├── ws/                       # Scoped WebSocket hub (HUD, Map, Operator feeds)
│   ├── overlays/                 # HTML/JS template renderer for /overlay/hud and /overlay/map
│   ├── controlapi/               # Always-on Basic-Auth REST API (127.0.0.1:8780)
│   ├── install/                  # Root-run installer (/opt/VLX_PathFlow, user creation, config merge, systemd)
│   └── ui/                       # Embedded compiled Svelte 5 SPA (//go:embed dist/*)
├── static/                       # Overlay assets (hud_overlay.html/js, map_overlay.html/js, CSS)
└── frontend_app/                 # Svelte 5 source for private ops map & admin control panel
```

---

## Configuration & hot-reloading

PathFlow loads `/opt/VLX_PathFlow/etc/pathflow.settings` (overridable via `CONFIG_PATH` or CLI flag). Following the `VLX_ChatBridge` and `VLX_VisionBridge` pattern:

- Module toggles (`ingest_enabled`, `hud_overlay_enabled`, `map_overlay_enabled`, `history_enabled`) and `privacy.global_stealth` apply **live in memory** without restarting the process and persist back to the YAML node tree preserving comments and `${ENV_VAR}` references.
- Structural bind changes (`server.bind_address`, `server.port`, `control_api.port`) take effect on service restart.

---

## Control API & Private Operations GUI

- **Control API (`127.0.0.1:8780`):** always-on Basic-Auth REST interface managing devices, FrameFlow `peers.yaml` sync, per-device exclusion zones, teams, module toggles, emergency stealth, and ready-to-copy VisionBridge overlay URLs + Android OsmAnd setup snippets/QR payloads.
- **Web GUI (`VLX_PathFlow_frontend`, port `8092`):** embeds a Svelte 5 SPA protected by Basic Auth (no public routes). Provides a live private operations map (with clickable visual editor for placing each device's exclusion zone center and radius circle in km), device/team CRUD, and one-click overlay toggles.

---

## Security & execution model

- **"Build as User, Install as Root" (no `sudo`):** `build.sh` refuses root; installation is executed directly as `root` via `./VLX_PathFlow install` (mirroring `VLX_ChatBridge/internal/core/install`). The installer creates `/opt/VLX_PathFlow/{bin,etc,var,static}`, copies binaries and static assets, merges `.settings` templates preserving user values, interactively creates or selects the dedicated unprivileged user (default `pathflow`), initializes SQLite, applies `chown -R`, and installs/enables systemd units running as that unprivileged user.
- **Write-only external tokens:** external tracker tokens are stored hashed (or high-entropy random secrets compared in constant time) and authorize **only** `POST`/`GET` ingestion for their single bound device.
- **No unauthenticated read surface:** the operator GUI requires Basic Auth; overlay & WebSocket URLs require the secret `server.path_prefix` (and are normally reached strictly over `127.0.0.1:8010` from co-located `VLX_VisionBridge`).

## Design decisions & rationale

- **Why OsmAnd / Traccar HTTP (plus OwnTracks) instead of exposing `gpsd`:** `gpsd` remains the local hardware daemon on `VLX_FrameFlow` SBCs (port `1198`), where it excels at talking to USB/UART GPS receivers. It is not suited as a multi-device Internet ingest protocol (no auth, pull/watch TCP model). Adopting **OsmAnd / Traccar HTTP** (classic query/form, Traccar Client v9+ Flutter nested JSON single & batched, and flat JSON) plus optional **OwnTracks HTTP** lets any Android/iOS participant send positions out-of-the-box with free open-source apps while keeping `VLX_FrameFlow` on the exact same unified standard over MLVPN.
- **Why private-only, single-operator:** Exposing a public live map to viewers introduces self-registration, multi-tenant ACLs, tile-server throttling, and scraping risks. Viewers consume maps and telemetry strictly as composited broadcast layers inside `VLX_VisionBridge`, while one authenticated operator manages fleet units, send-only external trackers, teams, and exclusion zones.
- **Why server-side circular exclusion zones with center jitter:** Circular zones (`center_lat`, `center_lon`, `radius_km`) are fast to configure visually and evaluated via Haversine before persistence and broadcast. Applying a persisted `crypto/rand` offset (`zone_center_jitter`) prevents boundary-triangulation of sensitive addresses while mathematically guaranteeing the configured center stays strictly inside the exclusion circle.
- **Why independently toggleable HUD and Map overlays:** Headless Chromium rendering in `VLX_VisionBridge` pays a CPU/RAM cost for WebGL map rendering and tile fetching. Decoupling `/overlay/hud` (a zero-map 1:1 replacement of legacy ChatBridge `gps_overlay.html`) from `/overlay/map` allows disabling either layer live (serving blank transparent HTML and closing active overlay WebSockets) to reclaim VPS resources.
- **Why root-run installer without `sudo`:** Mirrors `VLX_ChatBridge/internal/core/install` — builds run unprivileged (`./build.sh` refuses root), and installation runs directly as `root` via `./VLX_PathFlow install`, creating `/opt/VLX_PathFlow`, atomically replacing binaries (no `ETXTBSY`), merging `.settings` without clobbering user edits, provisioning the unprivileged `pathflow` user, and enabling `pathflow.service` + `pathflow-frontend.service`.

## Filesystem structure

```text
/opt/VLX_PathFlow/
├── bin/     ├── VLX_PathFlow  └── VLX_PathFlow_frontend
├── etc/     ├── pathflow.settings  └── frontend.settings
├── static/  └── (overlay templates & JS/CSS assets)
└── var/     └── pathflow.db
```

---

<sub>VLX PathFlow is part of the **VLX Stream Flow** ecosystem · [FrameFlow](https://github.com/viruslox/VLX_FrameFlow) · [PathFlow](https://github.com/viruslox/VLX_PathFlow) · [VisionBridge](https://github.com/viruslox/VLX_VisionBridge) · [ChatBridge](https://github.com/viruslox/VLX_ChatBridge)</sub>
