<script>
  import { onMount, onDestroy } from "svelte";
  import { listZones, createZone, updateZone, deleteZone } from "./api.js";

  let {
    devices = [],
    mapConfig = {
      style_url: "https://tiles.openfreemap.org/styles/liberty",
      default_center: [45.4642, 9.19],
      default_zoom: 12,
    },
    onRefresh,
  } = $props();

  let selectedSlug = $state("");
  let zones = $state([]);
  let label = $state("Home");
  let centerLat = $state(45.4642);
  let centerLon = $state(9.19);
  let radiusKm = $state(1.5);
  let busy = $state(false);
  let error = $state("");
  let feedback = $state("");

  let mapContainer;
  let map = null;
  let mapLoaded = false;

  // Approximate geodesic circle as a 64-vertex GeoJSON Polygon for visual preview
  function circlePolygon(lat, lon, rKm) {
    const steps = 64;
    const coords = [];
    const latRad = (lat * Math.PI) / 180;
    const dLat = rKm / 111.32;
    const dLon = rKm / (111.32 * Math.max(0.05, Math.cos(latRad)));
    for (let i = 0; i <= steps; i++) {
      const ang = (i / steps) * 2 * Math.PI;
      coords.push([lon + dLon * Math.cos(ang), lat + dLat * Math.sin(ang)]);
    }
    return { type: "Feature", geometry: { type: "Polygon", coordinates: [coords] } };
  }

  function redrawCircles() {
    if (!map || !mapLoaded) return;

    const existingFeatures = zones
      .filter((z) => z.enabled)
      .map((z) => circlePolygon(z.center_lat, z.center_lon, z.radius_km));
    const existingFC = { type: "FeatureCollection", features: existingFeatures };

    const exSrc = map.getSource("existing-zones");
    if (exSrc) {
      exSrc.setData(existingFC);
    } else {
      map.addSource("existing-zones", { type: "geojson", data: existingFC });
      map.addLayer({
        id: "existing-zones-fill",
        type: "fill",
        source: "existing-zones",
        paint: { "fill-color": "#c2410c", "fill-opacity": 0.22 },
      });
      map.addLayer({
        id: "existing-zones-line",
        type: "line",
        source: "existing-zones",
        paint: { "line-color": "#c2410c", "line-width": 2 },
      });
    }

    const draftFC = {
      type: "FeatureCollection",
      features: [circlePolygon(Number(centerLat) || 0, Number(centerLon) || 0, Number(radiusKm) || 0.5)],
    };
    const drSrc = map.getSource("draft-zone");
    if (drSrc) {
      drSrc.setData(draftFC);
    } else {
      map.addSource("draft-zone", { type: "geojson", data: draftFC });
      map.addLayer({
        id: "draft-zone-fill",
        type: "fill",
        source: "draft-zone",
        paint: { "fill-color": "#3b5bdb", "fill-opacity": 0.18 },
      });
      map.addLayer({
        id: "draft-zone-line",
        type: "line",
        source: "draft-zone",
        paint: { "line-color": "#748ffc", "line-width": 2, "line-dasharray": [3, 2] },
      });
    }
  }

  let zoneLoadSeq = 0;

  async function loadZonesForDevice() {
    const reqSeq = ++zoneLoadSeq;
    const slugSnapshot = selectedSlug;
    if (!slugSnapshot) {
      zones = [];
      return;
    }
    error = "";
    try {
      const res = await listZones(slugSnapshot);
      if (reqSeq !== zoneLoadSeq || slugSnapshot !== selectedSlug) return;
      zones = res.zones || [];
      redrawCircles();
    } catch (err) {
      if (reqSeq !== zoneLoadSeq) return;
      error = err.message || String(err);
    }
  }

  async function onAddZone(e) {
    e.preventDefault();
    if (!selectedSlug) return;
    busy = true;
    error = "";
    feedback = "";
    try {
      await createZone(selectedSlug, {
        label: label.trim() || "Zone",
        center_lat: Number(centerLat),
        center_lon: Number(centerLon),
        radius_km: Number(radiusKm),
        enabled: true,
      });
      feedback = "Exclusion zone saved (server-side center jitter applied automatically).";
      await loadZonesForDevice();
      await onRefresh();
    } catch (err) {
      error = err.message || String(err);
    }
    busy = false;
  }

  async function onToggleZone(z) {
    busy = true;
    error = "";
    try {
      await updateZone(selectedSlug, z.id, { enabled: !z.enabled });
      await loadZonesForDevice();
    } catch (err) {
      error = err.message || String(err);
    }
    busy = false;
  }

  async function onDeleteZone(z) {
    busy = true;
    error = "";
    try {
      await deleteZone(selectedSlug, z.id);
      await loadZonesForDevice();
      await onRefresh();
    } catch (err) {
      error = err.message || String(err);
    }
    busy = false;
  }

  function focusZone(z) {
    if (!map) return;
    map.easeTo({ center: [z.center_lon, z.center_lat], zoom: 13, duration: 500 });
  }

  onMount(() => {
    if (devices.length > 0 && !selectedSlug) {
      selectedSlug = devices[0].slug;
    }
    if (typeof maplibregl === "undefined") return;
    const hasCenter = Array.isArray(mapConfig.default_center) && mapConfig.default_center.length === 2;
    const defLat = hasCenter ? mapConfig.default_center[0] : 45.4642;
    const defLon = hasCenter ? mapConfig.default_center[1] : 9.19;
    centerLat = defLat;
    centerLon = defLon;

    map = new maplibregl.Map({
      container: mapContainer,
      style: mapConfig.style_url || "https://tiles.openfreemap.org/styles/liberty",
      center: [defLon, defLat],
      zoom: 12,
    });
    map.addControl(new maplibregl.NavigationControl(), "top-right");
    map.on("load", () => {
      mapLoaded = true;
      redrawCircles();
    });
    map.on("click", (ev) => {
      centerLat = Number(ev.lngLat.lat.toFixed(6));
      centerLon = Number(ev.lngLat.lng.toFixed(6));
      redrawCircles();
    });
  });

  onDestroy(() => {
    if (map) {
      map.remove();
      map = null;
    }
  });

  $effect(() => {
    const exists = devices.some((d) => d.slug === selectedSlug);
    if (!exists) {
      selectedSlug = devices.length > 0 ? devices[0].slug : "";
    }
  });

  $effect(() => {
    selectedSlug;
    loadZonesForDevice();
  });

  $effect(() => {
    centerLat;
    centerLon;
    radiusKm;
    zones;
    redrawCircles();
  });
</script>

<div class="zones-layout">
  <div class="zones-panel">
    <h2>Automatic Exclusion Zones</h2>
    <p class="hint">
      Click anywhere on the map to set the circle center, then choose the exclusion radius in km.
      Coordinates inside any enabled circle are dropped <b>server-side</b> before storage and overlays.
    </p>

    {#if error}<div class="alert err">{error}</div>{/if}
    {#if feedback}<div class="alert ok">{feedback}</div>{/if}

    <label class="field">
      <span>Device</span>
      <select bind:value={selectedSlug}>
        {#if devices.length === 0}
          <option value="">No devices registered</option>
        {/if}
        {#each devices as d}
          <option value={d.slug}>{d.display_name} ({d.slug})</option>
        {/each}
      </select>
    </label>

    <form class="zone-form" onsubmit={onAddZone}>
      <label class="field">
        <span>Label</span>
        <input bind:value={label} placeholder="e.g. Home" />
      </label>
      <div class="coords-row">
        <label class="field">
          <span>Center Lat</span>
          <input type="number" step="0.000001" bind:value={centerLat} required />
        </label>
        <label class="field">
          <span>Center Lon</span>
          <input type="number" step="0.000001" bind:value={centerLon} required />
        </label>
      </div>
      <label class="field">
        <span>Radius (km)</span>
        <div class="radius-row">
          <input type="range" min="0.1" max="25" step="0.1" bind:value={radiusKm} />
          <input type="number" min="0.1" max="100" step="0.1" bind:value={radiusKm} class="rad-num" required />
        </div>
      </label>
      <button type="submit" class="primary" disabled={busy || !selectedSlug}>+ Save Exclusion Zone</button>
    </form>

    <div class="zone-list">
      {#if zones.length === 0}
        <p class="muted">No exclusion zones configured for this device.</p>
      {/if}
      {#each zones as z (z.id)}
        <div class="zone-card">
          <button class="zone-info" type="button" onclick={() => focusZone(z)}>
            <strong>{z.label || `Zone #${z.id}`}</strong>
            <div class="sub">{z.center_lat.toFixed(5)}, {z.center_lon.toFixed(5)} · <b>{z.radius_km} km</b></div>
          </button>
          <div class="acts">
            <button onclick={() => onToggleZone(z)} disabled={busy}>{z.enabled ? "ON" : "OFF"}</button>
            <button class="danger" onclick={() => onDeleteZone(z)} disabled={busy}>Del</button>
          </div>
        </div>
      {/each}
    </div>
  </div>

  <div class="map-wrap">
    <div class="map-canvas" bind:this={mapContainer}></div>
    <div class="map-tip">Click map to position new zone center (blue dashed circle)</div>
  </div>
</div>

<style>
  .zones-layout {
    display: grid;
    grid-template-columns: 360px 1fr;
    gap: 14px;
    height: calc(100vh - 185px);
    min-height: 460px;
  }
  .zones-panel {
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: 10px;
    padding: 14px;
    display: flex;
    flex-direction: column;
    gap: 10px;
    overflow-y: auto;
  }
  .zones-panel h2 { margin: 0; font-size: 1.1em; }
  .hint { margin: 0; font-size: 0.83em; color: var(--muted); }
  .field { display: flex; flex-direction: column; gap: 4px; font-size: 0.85em; }
  .coords-row { display: grid; grid-template-columns: 1fr 1fr; gap: 8px; }
  .radius-row { display: flex; gap: 8px; align-items: center; }
  .radius-row input[type="range"] { flex: 1; }
  .rad-num { width: 78px; }
  .zone-info {
    background: transparent;
    border: none;
    padding: 0;
    text-align: left;
    flex: 1;
  }
  .zone-form {
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding: 10px;
    background: var(--surface-alt);
    border-radius: 8px;
  }
  .zone-list { display: flex; flex-direction: column; gap: 8px; }
  .zone-card {
    display: flex;
    justify-content: space-between;
    align-items: center;
    padding: 8px 10px;
    background: var(--surface-alt);
    border: 1px solid var(--border);
    border-radius: 8px;
  }
  .sub { font-size: 0.78em; color: var(--muted); }
  .acts { display: flex; gap: 6px; }
  .alert { padding: 8px 10px; border-radius: 8px; font-size: 0.85em; }
  .alert.err { background: rgba(224, 49, 49, 0.18); border: 1px solid var(--danger); }
  .alert.ok { background: rgba(47, 158, 68, 0.18); border: 1px solid var(--ok); }
  .muted { color: var(--muted); font-size: 0.85em; }
  .map-wrap {
    position: relative;
    border: 1px solid var(--border);
    border-radius: 10px;
    overflow: hidden;
  }
  .map-canvas { width: 100%; height: 100%; }
  .map-tip {
    position: absolute;
    bottom: 10px;
    left: 10px;
    background: rgba(15, 23, 42, 0.86);
    color: #fff;
    padding: 5px 10px;
    border-radius: 6px;
    font-size: 0.8em;
  }
  @media (max-width: 820px) {
    .zones-layout { grid-template-columns: 1fr; height: auto; }
    .map-wrap { height: 400px; }
  }
</style>
