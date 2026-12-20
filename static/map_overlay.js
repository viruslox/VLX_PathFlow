document.addEventListener("DOMContentLoaded", () => {
    const cfg = window.VLX_CONFIG || {};
    const params = new URLSearchParams(window.location.search);

    const deviceParam = (params.get("device") || "").trim();
    const teamParam = (params.get("team") || "").trim();
    const scopeParam = (params.get("scope") || "").trim().toLowerCase();
    const showTrail = params.get("trail") === "1" || params.get("trail") === "true";
    const showLabels = params.get("labels") !== "0" && params.get("labels") !== "false";
    const theme = (params.get("theme") || "dark").toLowerCase();
    const initialZoom = parseFloat(params.get("zoom")) || cfg.DEFAULT_ZOOM || 15;
    const maxTrail = cfg.MAX_TRAIL_POINTS || 300;

    document.body.classList.add(`theme-${theme}`);

    const banner = document.getElementById("privacy-banner");
    const isSingleDeviceMode = Boolean(deviceParam && !teamParam && scopeParam !== "all");

    const map = new maplibregl.Map({
        container: "map",
        style: cfg.MAP_STYLE_URL || "https://tiles.openfreemap.org/styles/liberty",
        center: [
            typeof cfg.DEFAULT_LON === "number" ? cfg.DEFAULT_LON : 9.19,
            typeof cfg.DEFAULT_LAT === "number" ? cfg.DEFAULT_LAT : 45.4642
        ],
        zoom: initialZoom,
        attributionControl: false,
        interactive: false
    });

    if (cfg.MAP_ATTRIBUTION) {
        map.addControl(new maplibregl.AttributionControl({ compact: true, customAttribution: cfg.MAP_ATTRIBUTION }));
    }

    let mapLoaded = false;
    map.on("load", () => {
        mapLoaded = true;
        refreshAllTrails();
        refitCamera(true);
    });

    const markers = new Map(); // slug -> { marker, el, dot, heading, label, state }
    const trails = new Map();  // slug -> [[lon, lat], ...]
    let stopped = false;

    function createMarkerElement(dev) {
        const el = document.createElement("div");
        el.className = "vlx-marker";

        const dot = document.createElement("div");
        dot.className = "vlx-dot";
        dot.style.backgroundColor = dev.color || "#1f6f5c";

        const heading = document.createElement("div");
        heading.className = "vlx-heading";
        dot.appendChild(heading);
        el.appendChild(dot);

        const label = document.createElement("div");
        label.className = "vlx-label";
        label.textContent = dev.display_name || dev.slug;
        if (!showLabels) label.style.display = "none";
        el.appendChild(label);

        return { el, dot, heading, label };
    }

    function removeTrailLayer(slug) {
        if (!mapLoaded) return;
        const srcId = `trail-${slug}`;
        if (map.getLayer(srcId)) map.removeLayer(srcId);
        if (map.getSource(srcId)) map.removeSource(srcId);
    }

    function upsertTrailLayer(slug, color) {
        if (!showTrail || !mapLoaded) return;
        const coords = trails.get(slug);
        if (!coords || coords.length < 2) {
            removeTrailLayer(slug);
            return;
        }
        const srcId = `trail-${slug}`;
        const geojson = {
            type: "Feature",
            geometry: { type: "LineString", coordinates: coords }
        };
        const existing = map.getSource(srcId);
        if (existing) {
            existing.setData(geojson);
            if (map.getLayer(srcId)) {
                map.setPaintProperty(srcId, "line-color", color || "#1f6f5c");
            }
        } else {
            map.addSource(srcId, { type: "geojson", data: geojson });
            map.addLayer({
                id: srcId,
                type: "line",
                source: srcId,
                paint: {
                    "line-color": color || "#1f6f5c",
                    "line-width": 4,
                    "line-opacity": 0.8
                }
            });
        }
    }

    function refreshAllTrails() {
        for (const [slug, entry] of markers.entries()) {
            upsertTrailLayer(slug, entry.state.color);
        }
    }

    function removeDevice(slug) {
        const entry = markers.get(slug);
        if (entry) {
            entry.marker.remove();
            markers.delete(slug);
        }
        trails.delete(slug);
        removeTrailLayer(slug);
    }

    function upsertDevice(dev, appendTrail) {
        if (!dev || !dev.slug) return;

        if (dev.privacy_hidden || typeof dev.lat !== "number" || typeof dev.lon !== "number") {
            removeDevice(dev.slug);
            if (isSingleDeviceMode && dev.slug === deviceParam && banner) {
                banner.style.display = "block";
            }
            return;
        }

        if (isSingleDeviceMode && dev.slug === deviceParam && banner) {
            banner.style.display = "none";
        }

        let entry = markers.get(dev.slug);
        if (!entry) {
            const parts = createMarkerElement(dev);
            const marker = new maplibregl.Marker({ element: parts.el, anchor: "center" })
                .setLngLat([dev.lon, dev.lat])
                .addTo(map);
            entry = { marker, ...parts, state: dev };
            markers.set(dev.slug, entry);
        } else {
            entry.marker.setLngLat([dev.lon, dev.lat]);
            entry.dot.style.backgroundColor = dev.color || "#1f6f5c";
            entry.label.textContent = dev.display_name || dev.slug;
            entry.state = dev;
        }

        entry.el.classList.toggle("stale", dev.status === "stale");

        if (typeof dev.bearing === "number") {
            entry.heading.style.display = "block";
            entry.dot.style.transform = `rotate(${dev.bearing}deg)`;
        } else {
            entry.heading.style.display = "none";
            entry.dot.style.transform = "";
        }

        if (showTrail && appendTrail) {
            let pts = trails.get(dev.slug);
            if (!pts) {
                pts = [];
                trails.set(dev.slug, pts);
            }
            const last = pts[pts.length - 1];
            if (!last || last[0] !== dev.lon || last[1] !== dev.lat) {
                pts.push([dev.lon, dev.lat]);
                if (pts.length > maxTrail) pts.shift();
            }
            upsertTrailLayer(dev.slug, dev.color);
        }
    }

    function refitCamera(instant = false) {
        const active = Array.from(markers.values());
        if (active.length === 0) return;

        if (active.length === 1) {
            const st = active[0].state;
            if (instant) {
                map.jumpTo({ center: [st.lon, st.lat], zoom: initialZoom });
            } else {
                map.easeTo({ center: [st.lon, st.lat], zoom: initialZoom, duration: 600 });
            }
            return;
        }

        const bounds = new maplibregl.LngLatBounds();
        for (const entry of active) {
            bounds.extend([entry.state.lon, entry.state.lat]);
        }
        map.fitBounds(bounds, { padding: 60, maxZoom: initialZoom, duration: instant ? 0 : 700 });
    }

    function connect() {
        if (stopped) return;

        const protocol = window.location.protocol === "https:" ? "wss:" : "ws:";
        const host = window.location.host;
        const wsPath = cfg.WEBSOCKET_PATH || "/ws";

        const qs = new URLSearchParams({ mode: "map" });
        if (deviceParam) qs.set("device", deviceParam);
        if (teamParam) qs.set("team", teamParam);
        if (scopeParam === "all") qs.set("scope", "all");
        if (showTrail) qs.set("trail", "1");

        const socket = new WebSocket(`${protocol}//${host}${wsPath}?${qs.toString()}`);

        socket.onopen = () => {
            console.log("[VLX PathFlow Map] Connected.");
        };

        socket.onclose = () => {
            if (stopped) return;
            console.warn("[VLX PathFlow Map] Disconnected. Reconnecting in 5s...");
            setTimeout(connect, 5000);
        };

        socket.onmessage = (event) => {
            try {
                const msg = JSON.parse(event.data);

                if (msg.type === "module_state" && msg.module === "map_overlay" && msg.enabled === false) {
                    stopped = true;
                    document.getElementById("map").style.display = "none";
                    if (banner) banner.style.display = "none";
                    socket.close();
                    return;
                }

                if (msg.type === "snapshot") {
                    const nextSlugs = new Set(Array.isArray(msg.devices) ? msg.devices.map((d) => d.slug) : []);
                    for (const existingSlug of Array.from(markers.keys())) {
                        if (!nextSlugs.has(existingSlug)) {
                            removeDevice(existingSlug);
                        }
                    }
                    if (msg.trails && showTrail) {
                        for (const [slug, pts] of Object.entries(msg.trails)) {
                            trails.set(slug, pts.map((p) => [p.lon, p.lat]));
                        }
                    }
                    if (Array.isArray(msg.devices)) {
                        for (const dev of msg.devices) {
                            upsertDevice(dev, false);
                            upsertTrailLayer(dev.slug, dev.color);
                        }
                    }
                    refitCamera();
                    return;
                }

                if (msg.type === "position_update" && msg.device) {
                    upsertDevice(msg.device, true);
                    refitCamera();
                    return;
                }

                if (msg.type === "privacy_blackout" && msg.device) {
                    upsertDevice(msg.device, false);
                    refitCamera();
                    return;
                }

                if (msg.type === "device_stale" && msg.device) {
                    upsertDevice(msg.device, false);
                    return;
                }

                if (msg.type === "device_removed" && msg.slug) {
                    removeDevice(msg.slug);
                    refitCamera();
                }
            } catch (err) {
                console.error("[VLX PathFlow Map] Parse error:", err);
            }
        };
    }

    connect();
});
