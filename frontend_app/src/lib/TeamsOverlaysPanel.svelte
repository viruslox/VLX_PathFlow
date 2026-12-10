<script>
  import { createTeam, deleteTeam, setTeamMembers, getOverlayURLs } from "./api.js";

  let { devices = [], teams = [], onRefresh } = $props();

  let slug = $state("");
  let name = $state("");
  let color = $state("#3b5bdb");
  let description = $state("");

  let baseURL = $state("");
  let overlayBundle = $state(null);
  let hudSpeed = $state(true);
  let hudAlt = $state(true);
  let hudPos = $state(true);
  let hudUnit = $state("kmh");
  let mapTrail = $state(true);
  let mapLabels = $state(true);

  let busy = $state(false);
  let error = $state("");
  let feedback = $state("");

  async function refreshURLs() {
    try {
      overlayBundle = await getOverlayURLs(baseURL.trim());
    } catch (err) {
      error = err.message || String(err);
    }
  }

  async function onCreateTeam(e) {
    e.preventDefault();
    if (!slug.trim()) return;
    busy = true;
    error = "";
    try {
      await createTeam({
        slug: slug.trim().toLowerCase(),
        name: name.trim() || slug.trim(),
        color,
        description,
      });
      slug = "";
      name = "";
      description = "";
      await onRefresh();
      await refreshURLs();
    } catch (err) {
      error = err.message || String(err);
    }
    busy = false;
  }

  async function onToggleMember(team, devSlug) {
    const current = new Set(team.members || []);
    if (current.has(devSlug)) current.delete(devSlug);
    else current.add(devSlug);
    busy = true;
    error = "";
    try {
      await setTeamMembers(team.slug, Array.from(current));
      await onRefresh();
    } catch (err) {
      error = err.message || String(err);
    }
    busy = false;
  }

  async function onDeleteTeam(team) {
    if (!confirm(`Delete team "${team.name}"? Member devices will NOT be deleted.`)) return;
    busy = true;
    error = "";
    try {
      await deleteTeam(team.slug);
      await onRefresh();
      await refreshURLs();
    } catch (err) {
      error = err.message || String(err);
    }
    busy = false;
  }

  function formatHUD(rawUrl) {
    try {
      const u = new URL(rawUrl);
      u.searchParams.delete("speed");
      u.searchParams.delete("alt");
      u.searchParams.delete("pos");
      if (hudSpeed) u.searchParams.set("speed", "1");
      if (hudAlt) u.searchParams.set("alt", "1");
      if (hudPos) u.searchParams.set("pos", "1");
      u.searchParams.set("unit", hudUnit);
      return u.toString();
    } catch (_) {
      return rawUrl;
    }
  }

  function formatMap(rawUrl) {
    try {
      const u = new URL(rawUrl);
      u.searchParams.set("trail", mapTrail ? "1" : "0");
      u.searchParams.set("labels", mapLabels ? "1" : "0");
      return u.toString();
    } catch (_) {
      return rawUrl;
    }
  }

  async function copy(val, label) {
    try {
      await navigator.clipboard.writeText(val);
      feedback = `Copied ${label}.`;
    } catch (_) {
      feedback = "Clipboard unavailable — copy manually.";
    }
  }

  let lastCatalogSignature = "";
  $effect(() => {
    const sig =
      devices.map((d) => d.slug).join(",") +
      "|" +
      teams.map((t) => t.slug).join(",");
    if (sig !== lastCatalogSignature) {
      lastCatalogSignature = sig;
      refreshURLs();
    }
  });
</script>

<div class="grid-two">
  <section class="card">
    <h2>Teams (Events & Races)</h2>
    {#if error}<div class="alert err">{error}</div>{/if}
    {#if feedback}<div class="alert ok">{feedback}</div>{/if}

    <form class="team-form" onsubmit={onCreateTeam}>
      <input placeholder="team slug (e.g. team-red)" bind:value={slug} required />
      <input placeholder="Team Name" bind:value={name} />
      <input placeholder="Description" bind:value={description} />
      <input type="color" bind:value={color} />
      <button type="submit" class="primary" disabled={busy}>+ Create Team</button>
    </form>

    {#if teams.length === 0}
      <p class="muted">No teams created yet.</p>
    {/if}

    <div class="team-list">
      {#each teams as team (team.slug)}
        <div class="team-item">
          <div class="team-head">
            <div>
              <span class="swatch" style="background:{team.color}"></span>
              <strong>{team.name}</strong> <code>({team.slug})</code>
              {#if team.description}<div class="sub">{team.description}</div>{/if}
            </div>
            <button class="danger" onclick={() => onDeleteTeam(team)} disabled={busy}>Delete</button>
          </div>
          <div class="member-chips">
            {#each devices as d}
              <label class="chip">
                <input
                  type="checkbox"
                  checked={(team.members || []).includes(d.slug)}
                  onchange={() => onToggleMember(team, d.slug)}
                  disabled={busy}
                />
                {d.display_name || d.slug}
              </label>
            {/each}
          </div>
        </div>
      {/each}
    </div>
  </section>

  <section class="card">
    <h2>VisionBridge / OBS Overlay URLs</h2>
    <div class="url-opts">
      <input placeholder="Base URL override (default http://127.0.0.1:8010)" bind:value={baseURL} onchange={refreshURLs} />
      <div class="opt-row">
        <strong>HUD:</strong>
        <label><input type="checkbox" bind:checked={hudSpeed} /> Speed</label>
        <label><input type="checkbox" bind:checked={hudAlt} /> Alt</label>
        <label><input type="checkbox" bind:checked={hudPos} /> Pos</label>
        <select bind:value={hudUnit}>
          <option value="kmh">km/h</option>
          <option value="mph">mph</option>
        </select>
      </div>
      <div class="opt-row">
        <strong>Map:</strong>
        <label><input type="checkbox" bind:checked={mapTrail} /> Trail</label>
        <label><input type="checkbox" bind:checked={mapLabels} /> Labels</label>
      </div>
    </div>

    {#if overlayBundle}
      <div class="url-group">
        <h3>All Authorized Devices (<code>include_in_all=true</code>)</h3>
        <div class="url-row">
          <code>{formatMap(overlayBundle.all_map_url)}</code>
          <button onclick={() => copy(formatMap(overlayBundle.all_map_url), "All Map URL")}>Copy</button>
        </div>
      </div>

      {#if Object.keys(overlayBundle.teams || {}).length > 0}
        <div class="url-group">
          <h3>Team Map Overlays</h3>
          {#each Object.entries(overlayBundle.teams) as [tSlug, rawUrl]}
            <div class="url-row">
              <span class="tag">{tSlug}</span>
              <code>{formatMap(rawUrl)}</code>
              <button onclick={() => copy(formatMap(rawUrl), `${tSlug} Map URL`)}>Copy</button>
            </div>
          {/each}
        </div>
      {/if}

      {#if Object.keys(overlayBundle.devices || {}).length > 0}
        <div class="url-group">
          <h3>Single-Device Overlays (HUD & Map)</h3>
          {#each Object.entries(overlayBundle.devices) as [dSlug, urls]}
            <div class="dev-urls">
              <div class="url-row">
                <span class="tag">{dSlug} · HUD</span>
                <code>{formatHUD(urls.hud)}</code>
                <button onclick={() => copy(formatHUD(urls.hud), `${dSlug} HUD URL`)}>Copy</button>
              </div>
              <div class="url-row">
                <span class="tag">{dSlug} · Map</span>
                <code>{formatMap(urls.map)}</code>
                <button onclick={() => copy(formatMap(urls.map), `${dSlug} Map URL`)}>Copy</button>
              </div>
            </div>
          {/each}
        </div>
      {/if}
    {/if}
  </section>
</div>

<style>
  .grid-two { display: grid; grid-template-columns: 1fr 1fr; gap: 14px; }
  .card {
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: 10px;
    padding: 14px;
    display: flex;
    flex-direction: column;
    gap: 12px;
  }
  h2 { margin: 0; font-size: 1.1em; }
  h3 { margin: 0 0 6px 0; font-size: 0.9em; color: var(--muted); }
  .team-form { display: flex; flex-wrap: wrap; gap: 8px; }
  .team-list { display: flex; flex-direction: column; gap: 10px; }
  .team-item {
    background: var(--surface-alt);
    border: 1px solid var(--border);
    border-radius: 8px;
    padding: 10px;
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .team-head { display: flex; justify-content: space-between; align-items: center; }
  .swatch { display: inline-block; width: 10px; height: 10px; border-radius: 50%; margin-right: 6px; }
  .sub { font-size: 0.8em; color: var(--muted); }
  .member-chips { display: flex; flex-wrap: wrap; gap: 8px; }
  .chip {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    font-size: 0.84em;
    background: var(--surface);
    padding: 3px 8px;
    border-radius: 6px;
    border: 1px solid var(--border);
  }
  .url-opts { display: flex; flex-direction: column; gap: 8px; }
  .opt-row { display: flex; flex-wrap: wrap; gap: 10px; align-items: center; font-size: 0.86em; }
  .url-group { display: flex; flex-direction: column; gap: 6px; }
  .dev-urls { display: flex; flex-direction: column; gap: 4px; padding-bottom: 6px; border-bottom: 1px solid var(--border); }
  .url-row { display: flex; align-items: center; gap: 8px; }
  .url-row code {
    flex: 1;
    background: #121418;
    padding: 4px 8px;
    border-radius: 5px;
    overflow-x: auto;
    white-space: nowrap;
  }
  .tag { font-size: 0.78em; font-weight: 700; color: var(--muted); min-width: 105px; }
  .alert { padding: 8px 10px; border-radius: 8px; font-size: 0.85em; }
  .alert.err { background: rgba(224, 49, 49, 0.18); border: 1px solid var(--danger); }
  .alert.ok { background: rgba(47, 158, 68, 0.18); border: 1px solid var(--ok); }
  .muted { color: var(--muted); font-size: 0.88em; }
  @media (max-width: 960px) {
    .grid-two { grid-template-columns: 1fr; }
  }
</style>
