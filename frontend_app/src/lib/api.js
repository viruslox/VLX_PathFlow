// Relative URLs so the SPA works identically at "/" and behind an Apache subpath
// such as "https://host/pathflow/" (Vite base "./").

async function request(method, url, body) {
  const opts = { method, headers: {} };
  if (body !== undefined) {
    opts.headers["Content-Type"] = "application/json";
    opts.body = JSON.stringify(body);
  }
  const r = await fetch(url, opts);
  if (!r.ok) {
    let msg = `${method} ${url} failed: ${r.status}`;
    try {
      const e = await r.json();
      if (e && e.error) msg = e.error;
    } catch (_) {
      /* ignore */
    }
    throw new Error(msg);
  }
  return r.json();
}

export function opsWebSocketURL(wantTrail = true) {
  const u = new URL("api/ws", window.location.href);
  u.protocol = u.protocol === "https:" ? "wss:" : "ws:";
  if (wantTrail) u.searchParams.set("trail", "1");
  return u.toString();
}

export const getStatus = () => request("GET", "api/status");
export const toggleModule = (name, enabled) => request("POST", "api/module", { name, enabled });
export const toggleGlobalStealth = (enabled) => request("POST", "api/stealth", { scope: "global", enabled });
export const toggleDeviceStealth = (device, enabled) => request("POST", "api/stealth", { device, enabled });
export const shutdownService = () => request("POST", "api/shutdown", {});

export const listDevices = () => request("GET", "api/devices");
export const createDevice = (payload) => request("POST", "api/devices", payload);
export const updateDevice = (slug, payload) => request("PATCH", `api/devices/${encodeURIComponent(slug)}`, payload);
export const deleteDevice = (slug) => request("DELETE", `api/devices/${encodeURIComponent(slug)}`);
export const rotateDeviceToken = (slug) => request("POST", `api/devices/${encodeURIComponent(slug)}/rotate-token`, {});
export const syncFleet = () => request("POST", "api/devices/sync-fleet", {});

export const listZones = (slug) => request("GET", `api/devices/${encodeURIComponent(slug)}/zones`);
export const createZone = (slug, payload) => request("POST", `api/devices/${encodeURIComponent(slug)}/zones`, payload);
export const updateZone = (slug, zoneId, payload) =>
  request("PATCH", `api/devices/${encodeURIComponent(slug)}/zones/${zoneId}`, payload);
export const deleteZone = (slug, zoneId) =>
  request("DELETE", `api/devices/${encodeURIComponent(slug)}/zones/${zoneId}`);

export const listTeams = () => request("GET", "api/teams");
export const createTeam = (payload) => request("POST", "api/teams", payload);
export const updateTeam = (slug, payload) => request("PATCH", `api/teams/${encodeURIComponent(slug)}`, payload);
export const deleteTeam = (slug) => request("DELETE", `api/teams/${encodeURIComponent(slug)}`);
export const setTeamMembers = (slug, devices) =>
  request("PUT", `api/teams/${encodeURIComponent(slug)}/members`, { devices });

export const getPositions = (params = "") => request("GET", `api/positions${params ? "?" + params : ""}`);
export const getOverlayURLs = (baseURL = "") =>
  request("GET", `api/overlays/urls${baseURL ? "?base_url=" + encodeURIComponent(baseURL) : ""}`);
