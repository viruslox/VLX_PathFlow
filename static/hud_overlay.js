document.addEventListener("DOMContentLoaded", () => {
    const cfg = window.VLX_CONFIG || {};
    const params = new URLSearchParams(window.location.search);

    const boxSpeed = document.getElementById("box-speed");
    const boxAlt = document.getElementById("box-alt");
    const boxPos = document.getElementById("box-pos");

    const valSpeed = document.getElementById("val-speed");
    const unitSpeed = document.getElementById("unit-speed");
    const valAlt = document.getElementById("val-alt");
    const valPos = document.getElementById("val-pos");

    function flagEnabled(name) {
        if (!params.has(name)) return false;
        const v = (params.get(name) || "").trim().toLowerCase();
        return v !== "0" && v !== "false" && v !== "no";
    }

    const showSpeed = flagEnabled("speed");
    const showAlt = flagEnabled("alt");
    const showPos = flagEnabled("pos");
    const anyExplicit = params.has("speed") || params.has("alt") || params.has("pos");
    const showAll = !anyExplicit;

    const isSpeedVisible = showSpeed || showAll;
    const isAltVisible = showAlt || showAll;
    const isPosVisible = showPos || showAll;

    if (isSpeedVisible) boxSpeed.style.display = "block";
    if (isAltVisible) boxAlt.style.display = "block";
    if (isPosVisible) boxPos.style.display = "block";

    const speedUnit = (params.get("unit") || cfg.DEFAULT_SPEED_UNIT || "kmh").toLowerCase();
    const speedFactor = speedUnit === "mph" ? 2.2369362920544 : 3.6;
    if (unitSpeed) {
        unitSpeed.textContent = speedUnit === "mph" ? "mph" : "km/h";
    }

    const device = (params.get("device") || cfg.DEFAULT_DEVICE || "").trim();
    const expectedType = cfg.GPS_EVENT_TYPE || "gps";

    let stopped = false;

    function setMasked(masked) {
        [valSpeed, valAlt, valPos].forEach((el) => {
            if (!el) return;
            el.classList.toggle("masked", masked);
        });
        if (masked) {
            if (isSpeedVisible) valSpeed.textContent = "--";
            if (isAltVisible) valAlt.textContent = "--";
            if (isPosVisible) valPos.textContent = "HIDDEN";
        }
    }

    function connect() {
        if (stopped) return;

        const protocol = window.location.protocol === "https:" ? "wss:" : "ws:";
        const host = window.location.host;
        const wsPath = cfg.WEBSOCKET_PATH || "/ws";

        const qs = new URLSearchParams({ mode: "hud" });
        if (device) qs.set("device", device);

        const socket = new WebSocket(`${protocol}//${host}${wsPath}?${qs.toString()}`);

        socket.onopen = () => {
            console.log("[VLX PathFlow HUD] Connected.");
        };

        socket.onclose = () => {
            if (stopped) return;
            console.warn("[VLX PathFlow HUD] Disconnected. Reconnecting in 5s...");
            setTimeout(connect, 5000);
        };

        socket.onmessage = (event) => {
            try {
                const msg = JSON.parse(event.data);

                if (msg.type === "module_state" && msg.module === "hud_overlay" && msg.enabled === false) {
                    stopped = true;
                    const container = document.getElementById("gps-container");
                    if (container) container.style.display = "none";
                    socket.close();
                    return;
                }

                if (msg.type !== expectedType || !msg.data) return;
                const data = msg.data;

                if (data.privacy_hidden) {
                    setMasked(true);
                    return;
                }

                setMasked(false);

                if (isSpeedVisible) {
                    valSpeed.textContent = typeof data.speed === "number"
                        ? (data.speed * speedFactor).toFixed(1)
                        : "--";
                }
                if (isAltVisible) {
                    valAlt.textContent = typeof data.alt === "number"
                        ? data.alt.toFixed(1)
                        : "--";
                }
                if (isPosVisible && typeof data.lat === "number" && typeof data.lon === "number") {
                    valPos.textContent = `${data.lat.toFixed(5)}, ${data.lon.toFixed(5)}`;
                }
            } catch (err) {
                console.error("[VLX PathFlow HUD] Parse error:", err);
            }
        };
    }

    connect();
});
