# VLX PathFlow API & Telemetry Contract

> **Part of the VLX Stream Flow ecosystem — Geospatial & Telemetry tier.**

VLX PathFlow ingests live GPS telemetry from both **VLX FrameFlow** SBC fleet units and standard Android/iOS trackers via the **OsmAnd / Traccar HTTP protocol**, enforces per-device server-side exclusion zones, and serves modular overlays to **VLX VisionBridge** alongside a Basic-Auth Control API.

---

## 1. Standard Telemetry Ingest (`:8010`) — OsmAnd / Traccar HTTP (+ OwnTracks)

All tracking sources — Android/iOS apps and reworked `VLX_FrameFlow` SBC clients — push telemetry through standard, open HTTP protocols. Every incoming format normalizes into one canonical internal `Fix` (`lat`, `lon` WGS84, `alt` meters, `speed_ms` m/s, `bearing` degrees `0..360`, `accuracy` meters, `battery` `0..100`, `recorded_at` UTC).

### Primary Standard: OsmAnd / Traccar HTTP

**Endpoints:**
- `GET /api/v1/ingest/osmand`
- `POST /api/v1/ingest/osmand`

Following Traccar's official `OsmAndProtocolDecoder`, the endpoint auto-detects and accepts **all three OsmAnd/Traccar wire formats** on the same URL:

1. **Classic OsmAnd Query / Form (`GET` or `POST application/x-www-form-urlencoded`)** — *OsmAnd*, *GPSLogger for Android*, *Traccar Client ≤ 8*, *Home Assistant*, scripts.
2. **Modern Traccar Client v9+ Nested JSON (`POST application/json`)** — current Google Play / App Store *Traccar Client* (Flutter), supporting both a single `location` object and a batched `location` array flushed after offline periods:
   ```json
   {
     "device_id": "<device_token_or_slug>",
     "location": {
       "timestamp": "2026-06-06T12:00:00Z",
       "coords": {
         "latitude": 45.4642,
         "longitude": 9.1900,
         "altitude": 120.5,
         "speed": 12.3,
         "heading": 84.2,
         "accuracy": 5.2
       },
       "is_moving": true,
       "battery": { "level": 0.85, "is_charging": false }
     }
   }
   ```
   *(Unit note: in Traccar Client v9 nested JSON, `coords.speed` is always in **`m/s`**, `battery.level` is **`0.0..1.0`** normalized to `0..100%`, and negative sentinel values such as `-1` for unavailable speed/heading/battery are normalized to `null`.)*
3. **Flat OsmAnd JSON (`POST application/json`, object or array `[…]`)** — flat JSON with classic OsmAnd keys (`{"id":"backpack-01","lat":45.4642,"lon":9.1900,"speed":12.3,"speed_unit":"ms",...}`).

### Classic OsmAnd Parameters (Formats 1 & 3)

| Parameter | Required | Type / Unit | Description |
| :--- | :--- | :--- | :--- |
| `id` / `deviceid` | **Yes** | string | Device identifier: unique **write-only ingest token** (external devices) or registered fleet **slug** (e.g. `backpack-01`, allowed without token on trusted MLVPN CIDRs when `require_token_on_trusted_cidr: false`). |
| `lat` | **Yes** | float64 (`-90..90`) | WGS84 latitude in decimal degrees. |
| `lon` | **Yes** | float64 (`-180..180`) | WGS84 longitude in decimal degrees. |
| `timestamp` | No | Unix s / Unix ms / ISO-8601 / `yyyy-MM-dd HH:mm:ss` | Fix timestamp (UTC); defaults to server reception time if omitted. |
| `valid` | No | `true`/`false`/`1`/`0` | GPS fix validity. If explicitly `false`/`0`, returns `200 OK` and discards the invalid fix without overwriting the live position. |
| `speed` | No | float64 | Ground speed. Defaults to **knots** per the official OsmAnd spec (`ingest.osmand_default_speed_unit`, converted internally to `m/s` via `× 0.514444`). |
| `speed_unit` | No | `knots` \| `ms` \| `kmh` | Explicit per-request speed unit override (recommended `speed_unit=ms` for `VLX_FrameFlow` / `gpsd` native output). |
| `altitude` | No | float64 (meters) | Altitude MSL in meters. |
| `bearing` / `heading` | No | float64 (`0..360`) | Heading / track angle in degrees clockwise from true North. |
| `accuracy` | No | float64 (meters) | Horizontal position accuracy / `epx` in meters. |
| `hdop` | No | float64 | Horizontal dilution of precision. |
| `batt` | No | float64 (`0..100`) | Device battery level percentage. |
| `charge` | No | boolean (`true`/`false`) | Device charging state. |
| `token` | No | string | Optional separate auth token (alternative to embedding token in `id`, or passed via `X-PathFlow-Token` header). |
| `vlx_*` | No | string / number | Optional FrameFlow metadata extensions (e.g. `vlx_camera=active`, `vlx_bonding=ok`) preserved as custom attributes. |

### Optional Secondary Standard: OwnTracks HTTP

When `ingest.owntracks_enabled: true`:
- **Endpoint:** `POST /api/v1/ingest/owntracks` (`application/json`)
- Accepts OwnTracks `_type: "location"` payloads (`lat`, `lon`, `alt` m, `vel` **km/h** → converted `÷ 3.6` to `m/s`, `cog` bearing, `acc` accuracy m, `batt` `0..100`, `tst` Unix seconds).
- Device authentication via `?token=<ingest_token>`, `X-PathFlow-Token`, `X-Limit-U`, or HTTP Basic Auth username/password mapped to the write-only device token.
- Non-location `_type` messages (`transition`, `lwt`, `status`) return `200 OK` with `[]` per the OwnTracks HTTP specification.

### Out-of-Order & Batched Fixes

When a mobile client flushes offline-buffered fixes in a batch:
- Every fix is evaluated individually against the server-side Privacy & Exclusion Zone gate.
- Sanitized fixes may be stored in `positions` history, while the **live position** (RAM + WebSocket) is only updated when `fix.recorded_at >= current.recorded_at`, preventing delayed packets from jumping the live marker backwards.

### Responses

| Status | Meaning |
| :--- | :--- |
| `200 OK` | Position accepted and processed (returns `200 OK` even when masked by an exclusion zone or marked `valid=false`, preventing retry loops and boundary-oracle leakage to send-only clients). |
| `400 Bad Request` | Missing or out-of-range `lat`/`lon` (`NaN`/`Inf`) or malformed payload. |
| `401 Unauthorized` | Unknown `id` or invalid token / untrusted source IP. |
| `403 Forbidden` | Device is disabled by the operator. |
| `429 Too Many Requests` | Per-device ingest rate limit exceeded. |
| `503 Service Unavailable` | `modules.ingest_enabled` is currently disabled. |

### Client Setup Examples

**Android / iOS (*Traccar Client* — classic or v9+ Flutter):**
- **Server URL:** `https://track.example.com/api/v1/ingest/osmand`
- **Device Identifier:** `<generated_device_ingest_token>` (provided by the operator)
- **Frequency / Distance:** `5` seconds (recommended)

**Android (*GPSLogger* — Custom URL):**
- `https://track.example.com/api/v1/ingest/osmand?id=<token>&lat=%LAT&lon=%LON&timestamp=%TIME&altitude=%ALT&speed=%SPD&speed_unit=ms&bearing=%DIR&accuracy=%ACC&batt=%BATT`

**VLX FrameFlow SBC (over MLVPN):**
```text
POST http://10.1.10.1:8010/api/v1/ingest/osmand?id=backpack-01&lat=45.4642&lon=9.1900&altitude=120.5&speed=12.3&speed_unit=ms&bearing=84.2&accuracy=5.2
```

---

## 2. VisionBridge / OBS Overlay Endpoints (`:8010`)

There is **no public map**. All overlay and WebSocket endpoints live under the configured `server.path_prefix` (and are typically accessed locally on `127.0.0.1:8010` by `VLX_VisionBridge`).

### A. Telemetry HUD Overlay (Legacy ChatBridge 1:1 Replacement)

```text
GET <path_prefix>/overlay/hud
```

| Query Param | Default | Description |
| :--- | :--- | :--- |
| `device` | `overlays.hud.default_device` | Target device slug (e.g. `backpack-01`). |
| `speed` | shown if no display flags set | Show speed block (`?speed=1`). |
| `alt` | shown if no display flags set | Show altitude block (`?alt=1`). |
| `pos` | shown if no display flags set | Show coordinates block (`?pos=1`). |
| `unit` | `kmh` | Speed unit (`kmh` \| `mph`). |

*When `modules.hud_overlay_enabled` is `false`, returns an empty transparent page without opening a WebSocket connection.*

### B. Live Map Overlay

```text
GET <path_prefix>/overlay/map
```

| Query Param | Default | Description |
| :--- | :--- | :--- |
| `device` | — | Single-device focus mode (tracks & centers on one device slug). |
| `team` | — | Team view mode (shows all active members of team slug with auto `fitBounds`). |
| `scope` | — | Set `scope=all` to show all devices with `include_in_all: true`. |
| `trail` | `0` | Render recent sanitized breadcrumb polyline (`1` = on, `0` = off). |
| `labels` | `1` | Show device name badges next to markers (`1` = on, `0` = off). |
| `zoom` | `15` | Default zoom level in single-device mode. |
| `theme` | `dark` | Visual theme hint (`transparent` removes map background for chroma/alpha compositing; map style itself is controlled by `overlays.map.style_url`). |

*Exactly one of `device`, `team`, or `scope=all` selects the target feed. When `modules.map_overlay_enabled` is `false`, no map engine or tiles are loaded.*

### C. WebSocket Stream

```text
GET <path_prefix>/ws?mode=hud|map&device=<slug>&team=<slug>&scope=all
```
*(Operator `mode=ops` is served exclusively on the authenticated Control API at `GET /api/ws` on `127.0.0.1:8780`.)*

**Event Envelopes (Server → Client):**

1. **Legacy-compatible HUD event** (when `mode=hud`):
   ```json
   {
     "type": "gps",
     "device": "backpack-01",
     "data": {
       "lat": 45.4642,
       "lon": 9.1900,
       "alt": 120.5,
       "pos_error": 5.2,
       "speed": 12.3,
       "bearing": 84.2,
       "privacy_hidden": false,
       "timestamp": 1700000000
     }
   }
   ```
   *When the device enters an exclusion zone or stealth is active, `privacy_hidden` is `true` and `lat`/`lon`/`alt`/`speed` are omitted (`null`).*

2. **Map / Ops snapshot & delta event** (when `mode=map` or `mode=ops`):
   ```json
   {
     "type": "position_update",
     "device": {
       "slug": "backpack-01",
       "display_name": "Backpack 01",
       "kind": "frameflow",
       "color": "#1f6f5c",
       "status": "live",
       "privacy_hidden": false,
       "lat": 45.4642,
       "lon": 9.1900,
       "alt": 120.5,
       "speed_ms": 12.3,
       "bearing": 84.2,
       "battery": 86,
       "updated_at": 1700000000
     }
   }
   ```
   *`status` is one of `live`, `privacy_zone`, `stealth`, `stale`, or `offline`.*

---

## 3. Control API REST Surface (`127.0.0.1:8780`)

The always-on Control API (used by `VLX_PathFlow_frontend` and optionally by `VLX_ChatBridge` webhooks) requires HTTP Basic Auth on all `/api/*` routes.

| Method & Path | Purpose |
| :--- | :--- |
| `GET /health` | Unauthenticated health check (`{"status":"ok"}`). |
| `GET /api/ws` | Authenticated operator WebSocket stream (`mode=ops` forced; used by `VLX_PathFlow_frontend`). |
| `GET /api/status` | Service health, active module flags (`ingest`, `hud_overlay`, `map_overlay`, `history`), `global_stealth`, connected WebSocket counts, and active device summary. |
| `POST /api/module` | Enable/disable a module live and persist to `pathflow.settings` (`{"name":"map_overlay","enabled":false}`). |
| `POST /api/stealth` | Toggle global stealth (`{"scope":"global","enabled":true}`) or per-device stealth (`{"device":"backpack-01","enabled":true}`). |
| `GET /api/devices` | List all registered devices (fleet + external) with live status and zone counts. |
| `POST /api/devices` | Create a device (`{"slug":"runner-01","display_name":"Runner 01","kind":"external","color":"#e03131","include_in_all":true}`). Returns the newly generated write-only ingest token **once** (plus OsmAnd setup URL). |
| `PATCH /api/devices/:slug` | Update device metadata (`display_name`, `color`, `enabled`, `stealth`, `include_in_all`, `mlvpn_ip`). |
| `DELETE /api/devices/:slug` | Remove a device along with its exclusion zones and position history. |
| `POST /api/devices/:slug/rotate-token` | Generate a new write-only ingest token for an external or fleet device, immediately invalidating the old one. |
| `POST /api/devices/sync-fleet` | Read `fleet.frameflow_peers_file` (`peers.yaml`) and upsert registered `frameflow` fleet units with their derived MLVPN tunnel IPs (`10.1.<10+slot>.2`). |
| `GET /api/devices/:slug/zones` | List circular exclusion zones configured for a device. |
| `POST /api/devices/:slug/zones` | Add an exclusion zone (`{"label":"Home","center_lat":45.4642,"center_lon":9.1900,"radius_km":1.5,"enabled":true}`). Server computes and persists jittered effective center if enabled. |
| `PATCH /api/devices/:slug/zones/:zone_id` | Modify an exclusion zone's center, radius (`radius_km`), label, or enabled state. |
| `DELETE /api/devices/:slug/zones/:zone_id` | Delete an exclusion zone. |
| `GET /api/teams` | List all teams and their member device slugs. |
| `POST /api/teams` | Create a team (`{"slug":"team-red","name":"Team Red","color":"#e03131","description":"Race crew A"}`). |
| `PATCH /api/teams/:slug` | Update team name, color, or description. |
| `DELETE /api/teams/:slug` | Delete a team (does not delete member devices). |
| `PUT /api/teams/:slug/members` | Replace team membership list (`{"devices":["backpack-01","runner-01"]}`). |
| `GET /api/positions` | Current sanitized positions snapshot (optionally filtered by `?device=`, `?team=`, or `?scope=all`). |
| `GET /api/overlays/urls` | Returns ready-to-paste VisionBridge Z-layer URLs for HUD and Map overlays across devices, teams, and `scope=all`. |
| `POST /api/shutdown` | Trigger graceful service shutdown (relaunched by systemd). |

---

## 4. Examples for ChatBridge (`webhook` + `ipc`)

You can control PathFlow directly from `VLX_ChatBridge` commands placed in `static/chat/owner/`:

### Example: Emergency Hide GPS (Stealth + Hide Map Layer in VisionBridge)
```json
{
  "description": "Enable global GPS stealth in PathFlow and hide map Z-layer in VisionBridge",
  "auto_delete": true,
  "actions": [
    {
      "transport": "webhook",
      "method": "POST",
      "url": "http://127.0.0.1:8780/api/stealth",
      "headers": {
        "Authorization": "Basic <base64(user:pass)>"
      },
      "payload": {
        "scope": "global",
        "enabled": true
      }
    },
    {
      "transport": "ipc",
      "action": "set_input_state",
      "target": "overlay@layer4",
      "payload": {
        "enabled": false
      }
    }
  ]
}
```

### Example: Show Team Map Overlay in VisionBridge
```json
{
  "description": "Enable PathFlow map module and display Team Red on VisionBridge layer 4",
  "auto_delete": true,
  "actions": [
    {
      "transport": "webhook",
      "method": "POST",
      "url": "http://127.0.0.1:8780/api/module",
      "headers": {
        "Authorization": "Basic <base64(user:pass)>"
      },
      "payload": {
        "name": "map_overlay",
        "enabled": true
      }
    },
    {
      "transport": "ipc",
      "action": "set_input_state",
      "target": "overlay@layer4",
      "payload": {
        "enabled": true,
        "text": "http://127.0.0.1:8010/<path_prefix>/overlay/map?team=team-red&trail=1"
      }
    }
  ]
}
```

---

<sub>VLX PathFlow is part of the **VLX Stream Flow** ecosystem · [FrameFlow](https://github.com/viruslox/VLX_FrameFlow) · [PathFlow](https://github.com/viruslox/VLX_PathFlow) · [VisionBridge](https://github.com/viruslox/VLX_VisionBridge) · [ChatBridge](https://github.com/viruslox/VLX_ChatBridge)</sub>
