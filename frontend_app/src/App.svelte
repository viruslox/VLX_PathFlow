<script>
  import { onMount, onDestroy } from "svelte";
  import {
    getStatus,
    listDevices,
    listTeams,
    toggleModule,
    toggleGlobalStealth,
    shutdownService,
    opsWebSocketURL,
  } from "./lib/api.js";
  import OpsMap from "./lib/OpsMap.svelte";
  import DevicesPanel from "./lib/DevicesPanel.svelte";
  import ZonesPanel from "./lib/ZonesPanel.svelte";
  import TeamsOverlaysPanel from "./lib/TeamsOverlaysPanel.svelte";

  let tab = $state("map"); // "map" | "devices" | "zones" | "teams"
  let status = $state({
    modules: { ingest: true, hud_overlay: true, map_overlay: true, history: true },
    global_stealth: false,
    ws: { hud_clients: 0, map_clients: 0, ops_clients: 0, total_clients: 0 },
    counts: { devices_total: 0, devices_live: 0, devices_masked: 0, teams_total: 0 },
    map: {
      style_url: "https://tiles.openfreemap.org/styles/liberty",
      attribution: "© OpenFreeMap © OpenStreetMap contributors",
      default_center: [45.4642, 9.19],
      default_zoom: 13,
    },
  });
  let devices = $state([]);
  let teams = $state([]);
  let liveMap = $state({});
  let trailsMap = $state({});
  let wsConnected = $state(false);
  let error = $state("");
  let busy = $state(false);

  let pollTimer;
  let ws = null;
  let wsRetryTimer;
  let destroyed = false;

  async function refreshAll() {
    try {
      const [st, dRes, tRes] = await Promise.all([getStatus(), listDevices(), listTeams()]);
      status = st;
      devices = dRes.devices || [];
      teams = tRes.teams || [];
      error = "";
    } catch (e) {
      error = e.message || String(e);
    }
  }

  function connectOpsWS() {
    if (destroyed) return;
    try {
      ws = new WebSocket(opsWebSocketURL(true));
    } catch (_) {
      wsConnected = false;
      wsRetryTimer = setTimeout(connectOpsWS, 4000);
      return;
    }

    ws.onopen = () => {
      wsConnected = true;
    };
    ws.onclose = () => {
      wsConnected = false;
      if (!destroyed) wsRetryTimer = setTimeout(connectOpsWS, 4000);
    };
    ws.onmessage = (ev) => {
      try {
        const msg = JSON.parse(ev.data);
        if (msg.type === "snapshot") {
          const nextLive = {};
          for (const d of msg.devices || []) {
            nextLive[d.slug] = d;
          }
          liveMap = nextLive;
          trailsMap = msg.trails || {};
        } else if ((msg.type === "position_update" || msg.type === "privacy_blackout" || msg.type === "device_stale") && msg.device) {
          const d = msg.device;
          liveMap = { ...liveMap, [d.slug]: d };
          if (msg.type === "position_update" && !d.privacy_hidden && typeof d.lat === "number") {
            const cur = trailsMap[d.slug] ? [...trailsMap[d.slug]] : [];
            const last = cur[cur.length - 1];
            if (!last || last.lat !== d.lat || last.lon !== d.lon) {
              cur.push({ lat: d.lat, lon: d.lon, recorded_at: d.updated_at });
              if (cur.length > 300) cur.shift();
              trailsMap = { ...trailsMap, [d.slug]: cur };
            }
          } else if (msg.type === "privacy_blackout") {
            const copy = { ...trailsMap };
            delete copy[d.slug];
            trailsMap = copy;
          }
        } else if (msg.type === "device_removed" && msg.slug) {
          const nextLive = { ...liveMap };
          delete nextLive[msg.slug];
          liveMap = nextLive;
          const nextTrails = { ...trailsMap };
          delete nextTrails[msg.slug];
          trailsMap = nextTrails;
        }
      } catch (_) {
        /* ignore malformed ws frame */
      }
    };
  }

  async function onToggleModule(name) {
    busy = true;
    try {
      await toggleModule(name, !status.modules[name]);
      await refreshAll();
    } catch (e) {
      error = e.message || String(e);
    }
    busy = false;
  }

  async function onToggleGlobalStealth() {
    busy = true;
    try {
      await toggleGlobalStealth(!status.global_stealth);
      await refreshAll();
    } catch (e) {
      error = e.message || String(e);
    }
    busy = false;
  }

  async function onShutdown() {
    if (!confirm("Restart / gracefully shut down VLX_PathFlow daemon?")) return;
    try {
      await shutdownService();
    } catch (e) {
      error = e.message || String(e);
    }
  }

  onMount(() => {
    refreshAll();
    connectOpsWS();
    pollTimer = setInterval(refreshAll, 5000);
  });

  onDestroy(() => {
    destroyed = true;
    clearInterval(pollTimer);
    clearTimeout(wsRetryTimer);
    if (ws) ws.close();
  });
</script>

<div class="shell">
  <header class="topbar">
    <div class="brand">
      <span class="logo">VLX PathFlow</span>
      <span class="sub">Private Operations</span>
      <span class="ws-dot" class:online={wsConnected} title={wsConnected ? "Live WS connected" : "Reconnecting"}></span>
    </div>

    <div class="controls">
      <button
        class:stealth-on={status.global_stealth}
        onclick={onToggleGlobalStealth}
        disabled={busy}
        title="Emergency kill-switch hiding all coordinates across every overlay"
      >
        {status.global_stealth ? "STEALTH: ACTIVE" : "Stealth: Off"}
      </button>

      <button class:mod-on={status.modules.ingest} onclick={() => onToggleModule("ingest")} disabled={busy}>
        Ingest {status.modules.ingest ? "ON" : "OFF"}
      </button>
      <button class:mod-on={status.modules.hud_overlay} onclick={() => onToggleModule("hud_overlay")} disabled={busy}>
        HUD {status.modules.hud_overlay ? "ON" : "OFF"}
      </button>
      <button class:mod-on={status.modules.map_overlay} onclick={() => onToggleModule("map_overlay")} disabled={busy}>
        Map {status.modules.map_overlay ? "ON" : "OFF"}
      </button>
      <button class:mod-on={status.modules.history} onclick={() => onToggleModule("history")} disabled={busy}>
        History {status.modules.history ? "ON" : "OFF"}
      </button>
      <button onclick={onShutdown} title="Graceful restart">Restart</button>
    </div>
  </header>

  <nav class="tabs">
    <button class:active={tab === "map"} onclick={() => (tab = "map")}>
      Live Map ({status.counts.devices_live}/{status.counts.devices_total})
    </button>
    <button class:active={tab === "devices"} onclick={() => (tab = "devices")}>
      Fleet & Devices ({status.counts.devices_total})
    </button>
    <button class:active={tab === "zones"} onclick={() => (tab = "zones")}>
      Exclusion Zones
    </button>
    <button class:active={tab === "teams"} onclick={() => (tab = "teams")}>
      Teams & VisionBridge URLs ({status.counts.teams_total})
    </button>
    <span class="spacer"></span>
    <span class="ws-summary">
      WS: HUD {status.ws.hud_clients} · Map {status.ws.map_clients} · Ops {status.ws.ops_clients}
    </span>
  </nav>

  {#if error}
    <div class="banner-err">{error}</div>
  {/if}

  <main class="content">
    {#if tab === "map"}
      <OpsMap {devices} {teams} {liveMap} {trailsMap} mapConfig={status.map} {wsConnected} />
    {:else if tab === "devices"}
      <DevicesPanel {devices} onRefresh={refreshAll} />
    {:else if tab === "zones"}
      <ZonesPanel {devices} mapConfig={status.map} onRefresh={refreshAll} />
    {:else if tab === "teams"}
      <TeamsOverlaysPanel {devices} {teams} onRefresh={refreshAll} />
    {/if}
  </main>
</div>

<style>
  .shell {
    max-width: 1480px;
    margin: 0 auto;
    padding: 14px 18px;
    display: flex;
    flex-direction: column;
    gap: 12px;
  }
  .topbar {
    display: flex;
    justify-content: space-between;
    align-items: center;
    flex-wrap: wrap;
    gap: 10px;
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: 10px;
    padding: 10px 14px;
  }
  .brand { display: flex; align-items: center; gap: 10px; }
  .logo { font-weight: 800; font-size: 1.15em; color: #ff7a45; }
  .sub { font-size: 0.85em; color: var(--muted); }
  .ws-dot {
    width: 9px;
    height: 9px;
    border-radius: 50%;
    background: var(--danger);
  }
  .ws-dot.online { background: var(--ok); }
  .controls { display: flex; flex-wrap: wrap; gap: 6px; align-items: center; }
  .mod-on { border-color: var(--ok); color: #51cf66; }
  .stealth-on { background: var(--danger); border-color: var(--danger); color: #fff; font-weight: 700; }
  .tabs {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    align-items: center;
  }
  .tabs button.active {
    background: var(--accent);
    border-color: var(--accent);
    color: #fff;
  }
  .spacer { flex: 1; }
  .ws-summary { font-size: 0.82em; color: var(--muted); }
  .banner-err {
    padding: 8px 12px;
    border-radius: 8px;
    background: rgba(224, 49, 49, 0.2);
    border: 1px solid var(--danger);
  }
  .content { min-height: 460px; }
</style>
