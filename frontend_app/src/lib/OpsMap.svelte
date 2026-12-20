<script>
  import { onMount, onDestroy } from "svelte";

  let {
    devices = [],
    teams = [],
    liveMap = {},
    trailsMap = {},
    mapConfig = {
      style_url: "https://tiles.openfreemap.org/styles/liberty",
      attribution: "© OpenFreeMap © OpenStreetMap contributors",
      default_center: [45.4642, 9.19],
      default_zoom: 13,
    },
    wsConnected = false,
  } = $props();

  let filterMode = $state("all"); // "all" | "team" | "device"
  let selectedTeam = $state("");
  let selectedDevice = $state("");
  let showTrails = $state(true);

  let mapContainer;
  let map = null;
  let mapLoaded = false;
  const markers = new Map();

  let visibleSlugs = $derived.by(() => {
    if (filterMode === "device" && selectedDevice) {
      return new Set([selectedDevice]);
    }
    if (filterMode === "team" && selectedTeam) {
      const t = teams.find((x) => x.slug === selectedTeam);
      return new Set(t ? t.members || [] : []);
    }
    return null; // show all devices in private ops view
  });

  let roster = $derived.by(() => {
    return devices
      .filter((d) => !visibleSlugs || visibleSlugs.has(d.slug))
      .map((d) => {
        const live = liveMap[d.slug];
        return {
          ...d,
          live,
          status: live ? live.status : d.stealth ? "stealth" : "offline",
          privacyHidden: live ? live.privacy_hidden : d.stealth,
        };
      });
  });

  function clearTrail(slug) {
    if (!map || !mapLoaded) return;
    const id = `ops-trail-${slug}`;
    if (map.getLayer(id)) map.removeLayer(id);
    if (map.getSource(id)) map.removeSource(id);
  }

  function syncMap() {
    if (!map || typeof maplibregl === "undefined") return;

    const keep = new Set();
    for (const item of roster) {
      const st = item.live;
      if (!st || st.privacy_hidden || typeof st.lat !== "number" || typeof st.lon !== "number") {
        if (markers.has(item.slug)) {
          markers.get(item.slug).marker.remove();
          markers.delete(item.slug);
        }
        clearTrail(item.slug);
        continue;
      }

      keep.add(item.slug);
      let entry = markers.get(item.slug);
      if (!entry) {
        const el = document.createElement("div");
        el.className = "ops-pin";
        const dot = document.createElement("div");
        dot.className = "ops-dot";
        const lbl = document.createElement("div");
        lbl.className = "ops-lbl";
        el.appendChild(dot);
        el.appendChild(lbl);

        const popup = new maplibregl.Popup({ offset: 14 });
        const marker = new maplibregl.Marker({ element: el, anchor: "center" })
          .setLngLat([st.lon, st.lat])
          .setPopup(popup)
          .addTo(map);
        entry = { marker, el, dot, lbl, popup };
        markers.set(item.slug, entry);
      } else {
        entry.marker.setLngLat([st.lon, st.lat]);
      }

      entry.dot.style.backgroundColor = item.color || "#1f6f5c";
      entry.lbl.textContent = item.display_name || item.slug;
      entry.el.classList.toggle("stale", st.status === "stale");

      const speedTxt = typeof st.speed_ms === "number" ? `${(st.speed_ms * 3.6).toFixed(1)} km/h` : "--";
      const altTxt = typeof st.alt === "number" ? `${st.alt.toFixed(0)} m` : "--";
      const battTxt = typeof st.battery === "number" ? `${st.battery.toFixed(0)}%` : "--";
      entry.popup.setHTML(
        `<div style="color:#111;font-size:12px;line-height:1.4">
          <strong>${escapeHTML(item.display_name || item.slug)}</strong> (${escapeHTML(item.kind)})<br/>
          Status: <b>${escapeHTML(st.status)}</b><br/>
          Speed: ${speedTxt} · Alt: ${altTxt}<br/>
          Battery: ${battTxt}<br/>
          Pos: ${st.lat.toFixed(5)}, ${st.lon.toFixed(5)}
        </div>`
      );

      if (mapLoaded) {
        const pts = trailsMap[item.slug];
        if (showTrails && Array.isArray(pts) && pts.length >= 2) {
          const id = `ops-trail-${item.slug}`;
          const geojson = {
            type: "Feature",
            geometry: { type: "LineString", coordinates: pts.map((p) => [p.lon, p.lat]) },
          };
          const src = map.getSource(id);
          if (src) {
            src.setData(geojson);
            if (map.getLayer(id)) {
              map.setPaintProperty(id, "line-color", item.color || "#1f6f5c");
            }
          } else {
            map.addSource(id, { type: "geojson", data: geojson });
            map.addLayer({
              id,
              type: "line",
              source: id,
              paint: { "line-color": item.color || "#1f6f5c", "line-width": 3, "line-opacity": 0.75 },
            });
          }
        } else {
          clearTrail(item.slug);
        }
      }
    }

    for (const [slug, entry] of markers.entries()) {
      if (!keep.has(slug)) {
        entry.marker.remove();
        markers.delete(slug);
        clearTrail(slug);
      }
    }
  }

  function escapeHTML(str) {
    return String(str || "")
      .replaceAll("&", "&amp;")
      .replaceAll("<", "&lt;")
      .replaceAll(">", "&gt;")
      .replaceAll('"', "&quot;");
  }

  function fitVisible() {
    if (!map || typeof maplibregl === "undefined") return;
    const coords = [];
    for (const item of roster) {
      const st = item.live;
      if (st && !st.privacy_hidden && typeof st.lat === "number" && typeof st.lon === "number") {
        coords.push([st.lon, st.lat]);
      }
    }
    if (coords.length === 0) return;
    if (coords.length === 1) {
      map.easeTo({ center: coords[0], zoom: 15, duration: 500 });
      return;
    }
    const bounds = new maplibregl.LngLatBounds();
    coords.forEach((c) => bounds.extend(c));
    map.fitBounds(bounds, { padding: 60, maxZoom: 15, duration: 600 });
  }

  function focusDevice(item) {
    if (!map || !item.live || item.live.privacy_hidden || typeof item.live.lat !== "number") return;
    map.easeTo({ center: [item.live.lon, item.live.lat], zoom: 16, duration: 500 });
    const entry = markers.get(item.slug);
    if (entry && entry.popup && !entry.popup.isOpen()) {
      entry.marker.togglePopup();
    }
  }

  let lastAppliedStyle = "";
  let lastAppliedCenterKey = "";

  onMount(() => {
    if (typeof maplibregl === "undefined") return;
    const center = Array.isArray(mapConfig.default_center) && mapConfig.default_center.length === 2
      ? [mapConfig.default_center[1], mapConfig.default_center[0]]
      : [9.19, 45.4642];

    lastAppliedStyle = mapConfig.style_url || "https://tiles.openfreemap.org/styles/liberty";
    lastAppliedCenterKey = `${center[0]},${center[1]},${mapConfig.default_zoom || 13}`;

    map = new maplibregl.Map({
      container: mapContainer,
      style: lastAppliedStyle,
      center,
      zoom: mapConfig.default_zoom || 13,
      attributionControl: false,
    });
    if (mapConfig.attribution) {
      map.addControl(new maplibregl.AttributionControl({ compact: true, customAttribution: mapConfig.attribution }));
    } else {
      map.addControl(new maplibregl.AttributionControl({ compact: true }));
    }
    map.addControl(new maplibregl.NavigationControl(), "top-right");
    map.on("load", () => {
      mapLoaded = true;
      syncMap();
      fitVisible();
    });
  });

  onDestroy(() => {
    if (map) {
      map.remove();
      map = null;
    }
  });

  $effect(() => {
    if (!map || !mapConfig) return;
    const nextStyle = mapConfig.style_url || "https://tiles.openfreemap.org/styles/liberty";
    if (nextStyle !== lastAppliedStyle) {
      lastAppliedStyle = nextStyle;
      mapLoaded = false;
      map.setStyle(nextStyle);
      map.once("styledata", () => {
        mapLoaded = true;
        syncMap();
      });
    }
    if (Array.isArray(mapConfig.default_center) && mapConfig.default_center.length === 2) {
      const nextCenter = [mapConfig.default_center[1], mapConfig.default_center[0]];
      const nextZoom = mapConfig.default_zoom || 13;
      const nextKey = `${nextCenter[0]},${nextCenter[1]},${nextZoom}`;
      if (nextKey !== lastAppliedCenterKey && markers.size === 0) {
        lastAppliedCenterKey = nextKey;
        map.jumpTo({ center: nextCenter, zoom: nextZoom });
      }
    }
  });

  $effect(() => {
    // Reactively redraw whenever live positions, trails, filters, or roster change
    roster;
    trailsMap;
    showTrails;
    syncMap();
  });
</script>

<div class="ops-layout">
  <div class="ops-sidebar">
    <div class="toolbar">
      <label class="field">
        <span>Filter</span>
        <select bind:value={filterMode}>
          <option value="all">All devices</option>
          <option value="team">Team</option>
          <option value="device">Single device</option>
        </select>
      </label>

      {#if filterMode === "team"}
        <select bind:value={selectedTeam}>
          <option value="">Select team...</option>
          {#each teams as t}
            <option value={t.slug}>{t.name}</option>
          {/each}
        </select>
      {/if}

      {#if filterMode === "device"}
        <select bind:value={selectedDevice}>
          <option value="">Select device...</option>
          {#each devices as d}
            <option value={d.slug}>{d.display_name} ({d.slug})</option>
          {/each}
        </select>
      {/if}

      <div class="row-actions">
        <label class="chk"><input type="checkbox" bind:checked={showTrails} /> Trails</label>
        <button onclick={fitVisible}>Fit map</button>
      </div>
    </div>

    <div class="roster">
      {#if roster.length === 0}
        <p class="muted">No devices match this filter.</p>
      {/if}
      {#each roster as item (item.slug)}
        <button class="roster-item" onclick={() => focusDevice(item)}>
          <div class="roster-top">
            <span class="swatch" style="background:{item.color}"></span>
            <strong class="name">{item.display_name || item.slug}</strong>
            <span class="pill status-{item.status}">{item.status}</span>
          </div>
          <div class="roster-meta">
            <span>{item.kind}</span>
            {#if item.live && !item.privacyHidden && typeof item.live.speed_ms === "number"}
              <span>{(item.live.speed_ms * 3.6).toFixed(1)} km/h</span>
            {/if}
            {#if item.live && typeof item.live.battery === "number"}
              <span>{item.live.battery.toFixed(0)}% batt</span>
            {/if}
          </div>
        </button>
      {/each}
    </div>
  </div>

  <div class="map-wrap">
    <div class="map-canvas" bind:this={mapContainer}></div>
    {#if !wsConnected}
      <div class="ws-warn">WebSocket reconnecting...</div>
    {/if}
  </div>
</div>

<style>
  .ops-layout {
    display: grid;
    grid-template-columns: 310px 1fr;
    gap: 14px;
    height: calc(100vh - 185px);
    min-height: 460px;
  }
  .ops-sidebar {
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: 10px;
    padding: 12px;
    display: flex;
    flex-direction: column;
    gap: 10px;
    overflow: hidden;
  }
  .toolbar {
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding-bottom: 8px;
    border-bottom: 1px solid var(--border);
  }
  .field {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 8px;
    font-size: 0.85em;
    color: var(--muted);
  }
  .field select { flex: 1; }
  .row-actions {
    display: flex;
    justify-content: space-between;
    align-items: center;
  }
  .chk {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 0.88em;
  }
  .roster {
    flex: 1;
    overflow-y: auto;
    display: flex;
    flex-direction: column;
    gap: 6px;
  }
  .roster-item {
    text-align: left;
    width: 100%;
    padding: 8px 10px;
    background: var(--surface-alt);
    display: flex;
    flex-direction: column;
    gap: 4px;
  }
  .roster-top {
    display: flex;
    align-items: center;
    gap: 7px;
  }
  .swatch {
    width: 10px;
    height: 10px;
    border-radius: 50%;
    flex-shrink: 0;
  }
  .name {
    flex: 1;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .roster-meta {
    display: flex;
    gap: 10px;
    font-size: 0.78em;
    color: var(--muted);
  }
  .pill {
    font-size: 0.72em;
    padding: 2px 6px;
    border-radius: 999px;
    text-transform: uppercase;
    font-weight: 700;
  }
  .status-live { background: rgba(47, 158, 68, 0.22); color: #51cf66; }
  .status-privacy_zone, .status-stealth { background: rgba(240, 140, 0, 0.22); color: #ffa94d; }
  .status-stale { background: rgba(154, 163, 178, 0.22); color: #ced4da; }
  .status-offline { background: rgba(100, 100, 110, 0.2); color: var(--muted); }
  .map-wrap {
    position: relative;
    border: 1px solid var(--border);
    border-radius: 10px;
    overflow: hidden;
    background: #111;
  }
  .map-canvas {
    width: 100%;
    height: 100%;
  }
  .ws-warn {
    position: absolute;
    top: 10px;
    left: 10px;
    background: rgba(224, 49, 49, 0.9);
    color: #fff;
    padding: 4px 10px;
    border-radius: 6px;
    font-size: 0.8em;
    font-weight: 600;
  }
  .muted { color: var(--muted); font-size: 0.88em; }
  :global(.ops-pin) {
    display: flex;
    flex-direction: column;
    align-items: center;
    cursor: pointer;
  }
  :global(.ops-pin.stale) { opacity: 0.45; }
  :global(.ops-dot) {
    width: 15px;
    height: 15px;
    border-radius: 50%;
    border: 2.5px solid #fff;
    box-shadow: 0 2px 6px rgba(0, 0, 0, 0.7);
  }
  :global(.ops-lbl) {
    margin-top: 3px;
    padding: 1px 6px;
    border-radius: 4px;
    background: rgba(15, 23, 42, 0.85);
    color: #fff;
    font-size: 11px;
    font-weight: 700;
    white-space: nowrap;
  }
  @media (max-width: 820px) {
    .ops-layout {
      grid-template-columns: 1fr;
      height: auto;
    }
    .map-wrap { height: 420px; }
  }
</style>
