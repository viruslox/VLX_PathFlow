<script>
  import { createDevice, updateDevice, deleteDevice, rotateDeviceToken, syncFleet } from "./api.js";

  let { devices = [], onRefresh } = $props();

  let slug = $state("");
  let displayName = $state("");
  let kind = $state("external");
  let color = $state("#c2410c");
  let mlvpnIP = $state("");
  let includeInAll = $state(true);

  let busy = $state(false);
  let feedback = $state("");
  let error = $state("");
  let issuedCreds = $state(null);

  async function onCreate(e) {
    e.preventDefault();
    if (!slug.trim()) return;
    busy = true;
    error = "";
    feedback = "";
    try {
      const res = await createDevice({
        slug: slug.trim().toLowerCase(),
        display_name: displayName.trim() || slug.trim(),
        kind,
        color,
        mlvpn_ip: kind === "frameflow" ? mlvpnIP.trim() : "",
        include_in_all: includeInAll,
      });
      issuedCreds = {
        slug: res.device.slug,
        token: res.ingest_token,
        osmand_url: res.osmand_url,
        owntracks_url: res.owntracks_url,
      };
      slug = "";
      displayName = "";
      mlvpnIP = "";
      await onRefresh();
    } catch (err) {
      error = err.message || String(err);
    }
    busy = false;
  }

  async function onSyncFleet() {
    busy = true;
    error = "";
    feedback = "";
    try {
      const res = await syncFleet();
      feedback = `Fleet synced: ${res.total} peer(s) (${res.created} created, ${res.updated} updated).`;
      await onRefresh();
    } catch (err) {
      error = err.message || String(err);
    }
    busy = false;
  }

  async function onToggleField(dev, field) {
    busy = true;
    error = "";
    try {
      await updateDevice(dev.slug, { [field]: !dev[field] });
      await onRefresh();
    } catch (err) {
      error = err.message || String(err);
    }
    busy = false;
  }

  async function onRotate(dev) {
    if (!confirm(`Rotate ingest token for "${dev.slug}"? The old token will stop working immediately.`)) return;
    busy = true;
    error = "";
    try {
      const res = await rotateDeviceToken(dev.slug);
      issuedCreds = {
        slug: dev.slug,
        token: res.ingest_token,
        osmand_url: res.osmand_url,
        owntracks_url: res.owntracks_url,
      };
    } catch (err) {
      error = err.message || String(err);
    }
    busy = false;
  }

  async function onDelete(dev) {
    if (!confirm(`Delete device "${dev.slug}" along with its exclusion zones and history?`)) return;
    busy = true;
    error = "";
    try {
      await deleteDevice(dev.slug);
      await onRefresh();
    } catch (err) {
      error = err.message || String(err);
    }
    busy = false;
  }

  async function copyText(val, label) {
    try {
      await navigator.clipboard.writeText(val);
      feedback = `Copied ${label}.`;
    } catch (_) {
      feedback = "Clipboard unavailable — copy manually.";
    }
  }
</script>

<div class="panel">
  <div class="section-head">
    <h2>Fleet & External Devices</h2>
    <button onclick={onSyncFleet} disabled={busy}>Sync FrameFlow Fleet (peers.yaml)</button>
  </div>

  {#if error}<div class="alert err">{error}</div>{/if}
  {#if feedback}<div class="alert ok">{feedback}</div>{/if}

  {#if issuedCreds}
    <div class="creds-card">
      <div class="creds-head">
        <strong>Write-Only Ingest Credentials for <code>{issuedCreds.slug}</code> (shown once)</strong>
        <button onclick={() => (issuedCreds = null)}>Dismiss</button>
      </div>
      <div class="cred-row">
        <span>Traccar Client Server URL:</span>
        <code>{issuedCreds.osmand_url}</code>
        <button onclick={() => copyText(issuedCreds.osmand_url, "OsmAnd Server URL")}>Copy</button>
      </div>
      <div class="cred-row">
        <span>Device Identifier / Token:</span>
        <code>{issuedCreds.token}</code>
        <button onclick={() => copyText(issuedCreds.token, "Device Token")}>Copy</button>
      </div>
      <div class="cred-row">
        <span>GPSLogger Custom URL:</span>
        <code>{issuedCreds.osmand_url}?id={issuedCreds.token}&amp;lat=%LAT&amp;lon=%LON&amp;timestamp=%TIME&amp;altitude=%ALT&amp;speed=%SPD&amp;speed_unit=ms&amp;bearing=%DIR&amp;accuracy=%ACC&amp;batt=%BATT</code>
        <button onclick={() => copyText(`${issuedCreds.osmand_url}?id=${issuedCreds.token}&lat=%LAT&lon=%LON&timestamp=%TIME&altitude=%ALT&speed=%SPD&speed_unit=ms&bearing=%DIR&accuracy=%ACC&batt=%BATT`, "GPSLogger URL")}>Copy</button>
      </div>
      <div class="cred-row">
        <span>OwnTracks HTTP URL:</span>
        <code>{issuedCreds.owntracks_url}</code>
        <button onclick={() => copyText(issuedCreds.owntracks_url, "OwnTracks URL")}>Copy</button>
      </div>
    </div>
  {/if}

  <form class="create-form" onsubmit={onCreate}>
    <input placeholder="slug (e.g. runner-01)" bind:value={slug} required />
    <input placeholder="Display Name" bind:value={displayName} />
    <select bind:value={kind}>
      <option value="external">External (Send-Only)</option>
      <option value="frameflow">FrameFlow (Fleet)</option>
    </select>
    {#if kind === "frameflow"}
      <input placeholder="MLVPN IP (e.g. 10.1.10.2)" bind:value={mlvpnIP} />
    {/if}
    <input type="color" bind:value={color} title="Marker color" />
    <label class="chk"><input type="checkbox" bind:checked={includeInAll} /> Allow in "All"</label>
    <button type="submit" class="primary" disabled={busy}>+ Add Device</button>
  </form>

  <div class="table-wrap">
    <table>
      <thead>
        <tr>
          <th>Device</th>
          <th>Class</th>
          <th>Status</th>
          <th>Zones</th>
          <th>Enabled</th>
          <th>Stealth</th>
          <th>In "All"</th>
          <th>Actions</th>
        </tr>
      </thead>
      <tbody>
        {#each devices as dev (dev.slug)}
          <tr>
            <td>
              <span class="swatch" style="background:{dev.color}"></span>
              <strong>{dev.display_name}</strong>
              <div class="sub"><code>{dev.slug}</code>{#if dev.mlvpn_ip} · {dev.mlvpn_ip}{/if}</div>
            </td>
            <td><span class="badge kind-{dev.kind}">{dev.kind}</span></td>
            <td><span class="badge">{dev.live_status}</span></td>
            <td>{dev.zone_count}</td>
            <td>
              <button class:on={dev.enabled} onclick={() => onToggleField(dev, "enabled")} disabled={busy}>
                {dev.enabled ? "ON" : "OFF"}
              </button>
            </td>
            <td>
              <button class:warn-btn={dev.stealth} onclick={() => onToggleField(dev, "stealth")} disabled={busy}>
                {dev.stealth ? "HIDDEN" : "Normal"}
              </button>
            </td>
            <td>
              <button class:on={dev.include_in_all} onclick={() => onToggleField(dev, "include_in_all")} disabled={busy}>
                {dev.include_in_all ? "Yes" : "No"}
              </button>
            </td>
            <td class="acts">
              <button onclick={() => onRotate(dev)} disabled={busy}>Rotate Token</button>
              <button class="danger" onclick={() => onDelete(dev)} disabled={busy}>Delete</button>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  </div>
</div>

<style>
  .panel { display: flex; flex-direction: column; gap: 14px; }
  .section-head { display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap; }
  .section-head h2 { margin: 0; font-size: 1.15em; }
  .alert { padding: 8px 12px; border-radius: 8px; font-size: 0.9em; }
  .alert.err { background: rgba(224, 49, 49, 0.18); border: 1px solid var(--danger); }
  .alert.ok { background: rgba(47, 158, 68, 0.18); border: 1px solid var(--ok); }
  .creds-card {
    background: var(--surface);
    border: 1px solid var(--accent);
    border-radius: 10px;
    padding: 12px;
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .creds-head { display: flex; justify-content: space-between; align-items: center; }
  .cred-row {
    display: grid;
    grid-template-columns: 190px 1fr auto;
    align-items: center;
    gap: 8px;
    font-size: 0.88em;
  }
  .cred-row code {
    background: #121418;
    padding: 4px 8px;
    border-radius: 5px;
    overflow-x: auto;
    white-space: nowrap;
  }
  .create-form {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    align-items: center;
    background: var(--surface);
    padding: 12px;
    border: 1px solid var(--border);
    border-radius: 10px;
  }
  .chk { display: inline-flex; align-items: center; gap: 6px; font-size: 0.88em; }
  .table-wrap { overflow-x: auto; background: var(--surface); border: 1px solid var(--border); border-radius: 10px; }
  table { width: 100%; border-collapse: collapse; font-size: 0.9em; }
  th, td { text-align: left; padding: 10px 12px; border-bottom: 1px solid var(--border); }
  th { font-size: 0.8em; text-transform: uppercase; color: var(--muted); }
  .swatch { display: inline-block; width: 10px; height: 10px; border-radius: 50%; margin-right: 6px; }
  .sub { font-size: 0.8em; color: var(--muted); margin-top: 2px; }
  .badge { font-size: 0.78em; padding: 2px 7px; border-radius: 999px; background: var(--surface-alt); }
  .kind-frameflow { background: rgba(31, 111, 92, 0.25); color: #38d9a9; }
  .kind-external { background: rgba(194, 65, 12, 0.25); color: #ff922b; }
  .on { border-color: var(--ok); color: #51cf66; }
  .warn-btn { border-color: var(--warn); color: #ffa94d; }
  .acts { display: flex; gap: 6px; }
</style>
