# VLX PathFlow

> **Part of the [VLX Stream Flow](#the-vlx-stream-flow-ecosystem) ecosystem — the Geospatial & Telemetry tier.**
> A self-hosted, private-first Go service for standard OsmAnd/Traccar GPS ingestion, fleet & team tracking, server-side exclusion zones, and resource-conscious broadcast overlays for VLX VisionBridge.

VLX PathFlow is a modular Go backend paired with an embedded Svelte 5 private operations GUI. It receives live GPS telemetry from both **VLX FrameFlow** SBC fleet units (via MLVPN) and external Android/iOS send-only devices (via the standard **OsmAnd / Traccar HTTP** protocol), enforces per-user circular exclusion zones strictly on the server, and renders independently toggleable **Telemetry HUD** and **Live Map** overlays for **VLX VisionBridge** (or OBS).

> **NOTE:** The idea, logic, architecture, review, and validation were created by VirusLox, with documentation and code generation assisted by AI.

- Full system design & inter-service contracts: **[ARCHITECTURE.md](ARCHITECTURE.md)**
- Telemetry ingest, overlays, and Control API reference: **[API.md](API.md)**

---

## The VLX Stream Flow ecosystem

VLX PathFlow is the fourth cooperating service in the **VLX Stream Flow** ecosystem — an end-to-end, self-hosted stack for IRL and studio broadcasting that runs from the field camera and GPS tracker all the way to the streaming platform.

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

**PathFlow's role in the ecosystem:** PathFlow owns all geospatial telemetry and replaces the legacy GPS receiver and `gps_overlay.html` previously embedded in ChatBridge. Both **FrameFlow SBC clients** and **standard Android/iOS apps** push positions to PathFlow using the OsmAnd/Traccar HTTP standard. PathFlow filters every fix through per-device exclusion zones and serves lightweight, independently toggleable **HUD** and **Map** overlays directly into **VisionBridge** Chromium Z-layers. The canonical inter-service contracts are specified in **[ARCHITECTURE.md → VLX Stream Flow contracts](ARCHITECTURE.md#vlx-stream-flow-contracts)**.

---

## Core principles

- **Standard-first ingest (OsmAnd / Traccar HTTP):** Any Android or iOS phone can push live coordinates effortlessly using existing open-source apps (*Traccar Client*, *GPSLogger*, *OsmAnd*) — no custom mobile app required. `VLX_FrameFlow` SBCs use the exact same protocol over MLVPN.
- **Private-only, single-operator model:** No public viewer map exists. One authenticated operator (the streamer / control room / fleet dispatcher) manages the fleet (`frameflow`), send-only external trackers (`external`), teams, and exclusion zones. Viewers see telemetry strictly as composited broadcast layers via VisionBridge.
- **Server-side automatic exclusion zones:** Every device can have one or more circular exclusion areas (`center_lat`, `center_lon`, `radius_km`) with optional center-offset jitter. Coordinates inside an exclusion zone — or during stealth mode — are dropped **before** database persistence and WebSocket broadcast.
- **Resource-conscious modular overlays:** The **Telemetry HUD** (1:1 replacement of legacy ChatBridge `gps_overlay.html`) and the **Live Map** (single device, team, or all-authorized opt-in view) are independently toggleable at runtime so VPS and VisionBridge Chromium resources are never wasted on unused layers.

---

## Project structure

```text
VLX_PathFlow/
├── cmd/
│   ├── pathflow/main.go          # Backend binary: OsmAnd ingest, privacy gate, WS hub, overlays, Control API
│   ├── frontend/main.go          # Standalone Svelte 5 GUI reverse proxy (private ops map & admin panel)
│   └── deploy/main.go            # Root-run unified deploy & Doctor CLI
├── config/
│   ├── pathflow.settings.template
│   ├── frontend.settings.template
│   └── apache-pathflow.conf.example
├── internal/
│   ├── config/                   # YAML config loading, fsnotify hot-reload, comment-preserving persistence
│   ├── db/                       # SQLite WAL database, migrations, retention pruning
│   ├── ingest/                   # OsmAnd/Traccar HTTP handler, unit normalization, MLVPN/token auth
│   ├── privacy/                  # Haversine exclusion zone evaluator, center jitter, stealth switch
│   ├── ws/                       # Scoped WebSocket hub (HUD, Map, Operator feeds)
│   ├── overlays/                 # HTML/JS overlay templates (/overlay/hud and /overlay/map)
│   ├── controlapi/               # Always-on Basic-Auth REST API (127.0.0.1:8780)
│   ├── install/                  # Root-run installer (/opt/VLX_PathFlow, user creation, config merge, systemd)
│   └── ui/                       # Embedded Svelte 5 SPA (//go:embed dist/*)
├── static/                       # Static overlay HTML/JS/CSS assets
└── frontend_app/                 # Svelte 5 source for private operations map & admin GUI
```

---

## System requirements & build

PathFlow follows the ecosystem **"Build as User, Install as Root"** workflow (no `sudo`).

- **OS:** Linux (tested on Debian).
- **Build dependencies:** Go 1.24+, `build-essential` (for `go-sqlite3` CGO), Node.js / `npm` (for building the Svelte 5 GUI).

```bash
mkdir -p ~/Projects && cd ~/Projects
git clone https://github.com/viruslox/VLX_PathFlow.git
cd VLX_PathFlow
./build.sh
```

Switch to `root` (e.g. `su -`) and invoke the compiled `deploy` binary directly by its full path (it resolves binaries, `config/`, and `static/` relative to its own location — no `cd` needed):

```bash
# As root:
# Read-only environment & inconsistency check (Doctor)
/home/<user>/Projects/VLX_PathFlow/deploy --check

# Interactive install or update (stops active services, updates atomically, restarts & verifies)
/home/<user>/Projects/VLX_PathFlow/deploy
```

`./deploy` auto-detects **INSTALL** vs **UPDATE**, runs pre-flight and post-flight consistency checks (permissions, YAML validity, group membership in `frameflow`, `bind_address`, systemd unit drift), stops active services before overwriting binaries/configs, creates `/opt/VLX_PathFlow/{bin,etc,var,static}`, smart-merges `.settings` files (`0600`) without overwriting user customizations, generates a fresh random `server.path_prefix` on first install, provisions the dedicated unprivileged user (default `pathflow`), initializes SQLite, syncs hardened `pathflow.service` and `pathflow-frontend.service`, and starts/verifies them.

---

## Configuration reference

PathFlow loads a single YAML settings file at `/opt/VLX_PathFlow/etc/pathflow.settings` (seeded from [`config/pathflow.settings.template`](config/pathflow.settings.template)). Environment variables (`${ENV_VAR}`) are supported and preserved on write.

- **`modules`** — `ingest_enabled`, `hud_overlay_enabled`, `map_overlay_enabled`, `history_enabled` (live-toggleable without restart).
- **`server`** — `bind_address`, `port` (default `8010`), `base_url`, `path_prefix` (secret prefix guarding overlays/WS), `websocket_path`, `allowed_origins`.
- **`ingest`** — `osmand_default_speed_unit` (`knots` per official OsmAnd spec), `owntracks_enabled`, `rate_limit_per_sec`, `rate_limit_burst`, `max_clock_skew_seconds`.
- **`fleet`** — `frameflow_peers_file` (optional read-only sync with `/opt/VLX_FrameFlow/etc/peers.yaml`), `trusted_cidrs` (`10.1.0.0/16`), `require_token_on_trusted_cidr`.
- **`privacy`** — `global_stealth`, `stale_timeout_seconds`, `zone_center_jitter`, `max_jitter_ratio`, `history_retention_hours`.
- **`overlays`** — `hud` (`event_type: "gps"`, `default_device`, `default_speed_unit`) and `map` (`style_url`, `attribution`, `default_center`, `default_zoom`, `max_breadcrumb_points`, `broadcast_interval_ms`).
- **`control_api`** — `enable`, `bind_address` (`127.0.0.1`), `port` (`8780`), `user`, `pass`.

### Frontend (`frontend.settings`)

Seeded from [`config/frontend.settings.template`](config/frontend.settings.template):
- `bind_address` / `bind_port` (default `127.0.0.1:8092`) — private operations map & admin web server.
- `PF_GUI_USER` / `PF_GUI_PASS` — Basic Auth credentials (no public access).
- `backend_address` / `backend_port` (`8780`) / `backend_user` / `backend_pass` — must match `control_api`.

---

## Reverse proxy (Apache)

Expose **only** the authenticated private GUI and the write-only standard ingest endpoints publicly over HTTPS; keep VisionBridge overlays strictly local on `127.0.0.1:8010`. A complete vhost template is provided in [`config/apache-pathflow.conf.example`](config/apache-pathflow.conf.example):

```apache
# ===== PathFlow Private Operations GUI + Live WS (frontend :8092) =====
RedirectMatch ^/pathflow$ /pathflow/
ProxyPass        /pathflow/                   http://127.0.0.1:8092/ upgrade=websocket
ProxyPassReverse /pathflow/                   http://127.0.0.1:8092/

# ===== PathFlow External Standard Ingest (send-only :8010 — OsmAnd/Traccar + OwnTracks) =====
ProxyPass        /api/v1/ingest/              http://127.0.0.1:8010/api/v1/ingest/
ProxyPassReverse /api/v1/ingest/              http://127.0.0.1:8010/api/v1/ingest/
```

## Using overlays in VLX VisionBridge

Point one or two Chromium Z-layers in `VLX_VisionBridge` directly at the local PathFlow server (enabling/disabling each independently as needed):

- **Telemetry HUD (legacy ChatBridge 1:1 replacement):**
  `http://127.0.0.1:8010/<path_prefix>/overlay/hud?device=backpack-01&speed=1&alt=1&pos=1`
- **Live Map (single, team, or all authorized):**
  - Single device: `http://127.0.0.1:8010/<path_prefix>/overlay/map?device=backpack-01&trail=1`
  - Team view: `http://127.0.0.1:8010/<path_prefix>/overlay/map?team=team-red&trail=1`
  - All authorized: `http://127.0.0.1:8010/<path_prefix>/overlay/map?scope=all`

---

## License

**GNU General Public License v3.0** — see [LICENSE](LICENSE).

---

<sub>VLX PathFlow is part of the **VLX Stream Flow** ecosystem · [FrameFlow](https://github.com/viruslox/VLX_FrameFlow) · [PathFlow](https://github.com/viruslox/VLX_PathFlow) · [VisionBridge](https://github.com/viruslox/VLX_VisionBridge) · [ChatBridge](https://github.com/viruslox/VLX_ChatBridge)</sub>
