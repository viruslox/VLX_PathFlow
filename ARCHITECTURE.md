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
    CB   -- "IPC /opt/sockets/vlx_control.sock" --> VB
    VB   -- "RTMP 127.0.0.1:1999/streamout" --> VMTX
    VMTX -- "RTMPS" --> TW
    CB   -- "EventSub · Helix · API" --> TW
    CB   <-- "voice + chat" --> DC
```

### Reference topology

The reference deployment is a **single VPS** that co-hosts FrameFlow Server, PathFlow, ChatBridge, and VisionBridge (each with its MediaMTX role), reachable from SBC fleet units over the MLVPN tunnel (`10.1.<10+slot>.x`) and from external Android/iOS trackers over an HTTPS reverse proxy (Apache/Nginx). Components may be split across hosts; the contracts below are host-agnostic.

---

## VLX Stream Flow contracts

> These five contracts are **normative for the whole ecosystem** and are reproduced verbatim in each project's `ARCHITECTURE.md`. Change them in lockstep across all four repositories.

### Canonical port & endpoint map

| Service | Component | Bind (default) | Purpose |
| :--- | :--- | :--- | :--- |
| FrameFlow | Client API (Gin) | `9090` | `/api/<module>/…` on the SBC |
| FrameFlow | Server relay | `127.0.0.1:9090` | `/api/v1/relay/*`, `/api/v1/peer/:id/*` |
| FrameFlow | Frontend (Svelte) | `127.0.0.1:8080` (Server) · `8080` (SBC) | Control panel + telemetry WS `/ws` |
| FrameFlow | MediaMTX ingest | SRT `8890` · RTMP `1935` · RTMPS `1936` · WebRTC `8889` · API `127.0.0.1:9997` | `cameraman` / `wificam` paths |
| FrameFlow | gpsd | `1198` | local SBC GPS daemon |
| PathFlow | Ingest & Overlay Server | `8010` | OsmAnd/Traccar HTTP ingest, WS `/ws`, `/overlay/hud`, `/overlay/map` |
| PathFlow | Control API | `127.0.0.1:8780` | management REST (Basic Auth) |
| PathFlow | Frontend (Svelte) | `127.0.0.1:8092` | Private ops map & admin GUI → Control API |
| ChatBridge | Server (chat/alert overlays) | `127.0.0.1:8000` | alerts, chat, emotes, scenes overlays |
| ChatBridge | Control API | `127.0.0.1:8760` | management REST |
| ChatBridge | Frontend (Svelte) | `127.0.0.1:8090` | GUI → control API |
| ChatBridge | Connector | `/opt/sockets/vlx_control.sock` | IPC **writer** → VisionBridge |
| VisionBridge | Control API | `127.0.0.1:8770` | management REST |
| VisionBridge | Frontend (Svelte) | `127.0.0.1:8091` | GUI → control API |
| VisionBridge | Overlay/WS server | `50051` | Chromium DOM sync + `webrtc.html` WHEP player |
| VisionBridge | Connector | `/opt/sockets/vlx_control.sock` | IPC **listener** ← ChatBridge |
| VisionBridge | MediaMTX egress | RTMP `127.0.0.1:1999` · RTMPS `1937` · SRT `8891` · API `127.0.0.1:9999` | `streamout` restream |

> ⚠️ **Co-location deconfliction:** on the single-VPS reference topology the FrameFlow ingest MediaMTX (`1936` / `8890`) and the VisionBridge egress MediaMTX (`1937` / `8891`) use distinct default RTMPS and SRT ports, and all four services use non-overlapping HTTP/API/GUI ports (`8000`/`8010`, `8760`/`8770`/`8780`, `8080`/`8090`/`8091`/`8092`).

### 1. Connector (IPC) contract — ChatBridge → VisionBridge

Transport: **newline-delimited JSON over a Unix domain socket** (`/opt/sockets/vlx_control.sock`, `0770`, group `frameflow`). ChatBridge is the writer (`connector.ipc_control_out`); VisionBridge is the listener (`connector.ipc_control_in`).

Envelope:

```json
{ "event_id": "uuid", "timestamp": 1700000000, "action": "…", "target": "…", "payload": { "enabled": true, "text": "…" } }
```

| `action` | `target` | `payload` | Effect on VisionBridge |
| :--- | :--- | :--- | :--- |
| `set_input_state` | `stream` | `{enabled}` | Enable/disable output; disabling SIGKILLs GStreamer. |
| `set_input_state` | `overlay@layerN` | `{enabled, text=path}` | Toggle Z-layer *N*; set its path when enabling (if `text` is non-empty). |
| `set_input_state` | `volume@layerN` | `{text="0..100"}` | Set Z-layer *N* volume (live, no restart). |
| `set_egress_state` | `<target>` (e.g. `twitch`) | `{enabled}` | Switch MediaMTX egress path Live/Offline via v3 REST API (`127.0.0.1:9999`) and persist to `visionbridge.settings`. |
| `reload` | `chromium` | `{}` | Restart the Chromium DOM engine. |
| `apply_template` | — | `{text=template_filename}` | Apply a stored Z-layout template. |

### 2. Command / webhook contract — ChatBridge → FrameFlow

ChatBridge reaches the SBC through the FrameFlow **Server relay**, never the SBC API directly:

```text
POST http://127.0.0.1:9090/api/v1/relay/<path>      →  MLVPN  →  SBC /api/<path>
POST http://127.0.0.1:9090/api/v1/peer/<id>/<path>  →  MLVPN  →  peer SBC /api/<path>
```

Valid `<path>` verbs (Client API): `frameflow/client/{start,stop,status,reset}`, `frameflow/ap/{start,stop,status}`, `frameflow/bonding/{start,stop,status}`, `cameraman/{start,stop,status,list-dev}`, `mediamtx/{start,stop,status}`, `gps/{start,stop,status}`. Example: `POST /api/v1/relay/cameraman/start` with `{"device":"V1A1"}` (1-based video/audio index; `V0A1` is audio-only with placeholder video).

### 3. GPS telemetry contract — FrameFlow & External Trackers → PathFlow

The SBC GPS sender reads local `gpsd` (`TPV` reports on port `1198`) and pushes standard **OsmAnd / Traccar HTTP** telemetry (default every `GPS_INTERVAL_SEC=5` s) to `gps_target_url` (typically `http://10.1.10.1:8010/api/v1/ingest/osmand` over MLVPN):

```text
POST http://10.1.10.1:8010/api/v1/ingest/osmand?id=backpack-01&lat=45.464200&lon=9.190000&altitude=120.50&speed=12.300&speed_unit=ms&bearing=84.20&accuracy=5.20&timestamp=2026-12-10T12:00:00Z
```

- `id` is `GPS_DEVICE_ID` (matching the fleet peer slug in `peers.yaml`; defaults to the SBC hostname).
- Optional `GPS_TOKEN` is sent via `X-PathFlow-Token`; on trusted MLVPN CIDRs (`10.1.0.0/16`), PathFlow authenticates registered FrameFlow fleet units directly.
- PathFlow enforces per-device server-side exclusion zones before storing history or broadcasting to overlays.
- External Android/iOS trackers normalize into the same canonical `Fix` (`m/s`, meters, UTC) via Classic OsmAnd query/form (`GET`/`POST`, knots default), Modern Traccar Client v9+ nested JSON (`m/s`, single or batched array), Flat OsmAnd JSON, or OwnTracks HTTP (`POST /api/v1/ingest/owntracks`).

### 4. Media-path contract — FrameFlow → VisionBridge

SBC cameras → FrameFlow Client FFmpeg **SRT (bonded, MLVPN)** → FrameFlow Server **MediaMTX** (`cameraman`/`wificam`, SRT `8890`, zero-drop `/offline` fallback) → VisionBridge consumes the feed as a **Chromium Z-layer** (a WebRTC/WHEP or iframe URL pointing at the ingest MediaMTX) → VisionBridge composites and restreams onward.

### 5. Geospatial overlay & control contract — PathFlow ↔ VisionBridge / ChatBridge

- **PathFlow → VisionBridge:** VisionBridge loads PathFlow's independently toggleable Telemetry HUD (`/overlay/hud?device=<slug>&speed=1&alt=1&pos=1`) and Live Map (`/overlay/map?device=<slug>|team=<slug>|scope=all`) as Chromium Z-layers on `127.0.0.1:8010` under the secret `path_prefix`.
- **ChatBridge → PathFlow:** ChatBridge can trigger stealth mode or toggle PathFlow overlay modules via authenticated HTTP webhooks to `http://127.0.0.1:8780/api/…`.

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
│   ├── frontend/main.go          # Standalone Svelte 5 GUI reverse proxy (private operations map & admin)
│   └── deploy/main.go            # Root-run unified deploy & Doctor CLI
├── config/
│   ├── pathflow.settings.template
│   ├── frontend.settings.template
│   └── apache-pathflow.conf.example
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

- **"Build as User, Deploy as Root" (no `sudo`):** `build.sh` refuses root and builds `VLX_PathFlow`, `VLX_PathFlow_frontend`, and `./deploy`; installation and upgrades are executed directly as `root` (e.g. via `su -`) using `./deploy` (`cmd/deploy` + `internal/install`). `./deploy` checks prerequisites and inconsistencies (`--check`), stops active services before replacing binaries, creates `/opt/VLX_PathFlow/{bin,etc,var,static}`, merges `.settings` templates (`0600`) preserving user values, provisions the unprivileged user (default `pathflow`, added to group `frameflow`), initializes SQLite, syncs hardened systemd units, and restarts/verifies the services.
- **Write-only external tokens:** external tracker tokens are stored hashed (or high-entropy random secrets compared in constant time) and authorize **only** `POST`/`GET` ingestion for their single bound device.
- **No unauthenticated read surface:** the operator GUI requires Basic Auth; overlay & WebSocket URLs require the secret `server.path_prefix` (and are normally reached strictly over `127.0.0.1:8010` from co-located `VLX_VisionBridge`).

## Design decisions & rationale

- **Why OsmAnd / Traccar HTTP (plus OwnTracks) instead of exposing `gpsd`:** `gpsd` remains the local hardware daemon on `VLX_FrameFlow` SBCs (port `1198`), where it excels at talking to USB/UART GPS receivers. It is not suited as a multi-device Internet ingest protocol (no auth, pull/watch TCP model). Adopting **OsmAnd / Traccar HTTP** (classic query/form, Traccar Client v9+ Flutter nested JSON single & batched, and flat JSON) plus optional **OwnTracks HTTP** lets any Android/iOS participant send positions out-of-the-box with free open-source apps while keeping `VLX_FrameFlow` on the exact same unified standard over MLVPN.
- **Why private-only, single-operator:** Exposing a public live map to viewers introduces self-registration, multi-tenant ACLs, tile-server throttling, and scraping risks. Viewers consume maps and telemetry strictly as composited broadcast layers inside `VLX_VisionBridge`, while one authenticated operator manages fleet units, send-only external trackers, teams, and exclusion zones.
- **Why server-side circular exclusion zones with center jitter:** Circular zones (`center_lat`, `center_lon`, `radius_km`) are fast to configure visually and evaluated via Haversine before persistence and broadcast. Applying a persisted `crypto/rand` offset (`zone_center_jitter`) prevents boundary-triangulation of sensitive addresses while mathematically guaranteeing the configured center stays strictly inside the exclusion circle.
- **Why independently toggleable HUD and Map overlays:** Headless Chromium rendering in `VLX_VisionBridge` pays a CPU/RAM cost for WebGL map rendering and tile fetching. Decoupling `/overlay/hud` (a zero-map 1:1 replacement of legacy ChatBridge `gps_overlay.html`) from `/overlay/map` allows disabling either layer live (serving blank transparent HTML and closing active overlay WebSockets) to reclaim VPS resources.
- **Why standalone root-run `./deploy` (no `sudo`):** Uniform across all 4 VLX repositories — builds run unprivileged (`./build.sh` refuses root), and installation/upgrades run directly as `root` via `./deploy`, validating environment & config inconsistencies, stopping active services before atomic binary swap, merging `.settings` without clobbering user edits, provisioning the unprivileged `pathflow` user, syncing hardened systemd units, and verifying `pathflow.service` + `pathflow-frontend.service` come back healthy.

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
