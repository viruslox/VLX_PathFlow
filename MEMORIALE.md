# Memoriale delle Decisioni Progettuali — VLX PathFlow

> **Parte dell'ecosistema VLX Stream Flow — Tier Geospatial & Telemetry.**
> Registro delle decisioni architetturali e funzionali concordate in fase di ideazione del 4° componente della suite (10 dicembre 2026).

---

## 1. Contesto e Obiettivo

L'ecosistema **VLX Stream Flow** era composto finora da un trittico di servizi cooperanti (`VLX_FrameFlow`, `VLX_VisionBridge`, `VLX_ChatBridge`), in cui la telemetria GPS viveva come funzionalità minimale e mono-utente: `VLX_FrameFlow` leggeva `gpsd` sull'SBC e inviava JSON grezzo a `VLX_ChatBridge` (`POST /api/gps`), che la proiettava su un semplice HUD testuale (`gps_overlay.html`).

L'obiettivo di **`VLX_PathFlow`** è introdurre un quarto servizio dedicato alla geolocalizzazione e telemetria live — ispirato alle capacità broadcast di *RealtimeIRL* (`rtirl.com`), ma progettato su misura per l'ecosistema self-hosted VLX, esteso a **flotte, squadre, eventi e gare**, e rigorosamente **private-first**.

Con `VLX_PathFlow` l'ecosistema raggiunge una simmetria **2 + 2**:
- **2 Flow** (flussi dal campo): `VLX_FrameFlow` (A/V & trasporto) + `VLX_PathFlow` (GPS & telemetria geospaziale).
- **2 Bridge** (controllo & composizione su VPS): `VLX_VisionBridge` (compositing video) + `VLX_ChatBridge` (chat, audio, alert, routing comandi).

---

## 2. Registro delle Decisioni (ADR)

### ADR-01 — Nome del progetto: `VLX_PathFlow`
- **Decisione:** Il 4° componente si chiama **`VLX_PathFlow`** (modulo Go `github.com/viruslox/vlx_pathflow`, root deploy `/opt/VLX_PathFlow/`).
- **Motivazione:** Aderisce alla nomenclatura `VLX_<Dominio><Flow|Bridge>`, mantiene la simmetria 2+2 con `VLX_FrameFlow` e richiama direttamente percorsi, spostamenti, flotte e gare IRL.

### ADR-02 — Aderenza rigorosa agli standard aperti di ingestione (OsmAnd / Traccar HTTP v1 + v9 JSON + OwnTracks)
- **Decisione:** Tutti i dispositivi — inclusi smartphone Android/iOS di terze parti **e** i client `VLX_FrameFlow` — inviano le posizioni tramite lo standard **OsmAnd / Traccar HTTP** (`GET`/`POST /api/v1/ingest/osmand`), supportando nativamente tutti e tre i formati ufficiali di `OsmAndProtocolDecoder` (Query/Form classico, **JSON annidato di Traccar Client v9+ Flutter** singolo e in batch offline, JSON piatto), più l'endpoint secondario opzionale **OwnTracks HTTP** (`POST /api/v1/ingest/owntracks`).
- **Normalizzazione canonica interna:** Tutti i formati convergono in un'unica struct `Fix` canonica (`speed_ms` sempre in **m/s**, `alt`/`accuracy` in **metri**, `bearing` `0..360`, `battery` `0..100%`, `recorded_at` UTC), gestendo le differenze reali tra i client Android (nodi di default in OsmAnd classico vs m/s e `battery.level 0..1` + sentinelle `-1` in Traccar Client v9+ vs km/h in OwnTracks, più protezione contro fix ritardati/fuori ordine dai batch offline).
- **Chiarimento su `gpsd`:** `gpsd` rimane lo standard **locale** sull'SBC (`VLX_FrameFlow`, porta `1198`) per interfacciare il ricevitore hardware USB/UART; non è adatto come protocollo client→server multi-utente su Internet. Lo standard *de facto* universale per l'invio verso server remoto è **OsmAnd/Traccar HTTP**, supportato nativamente da app gratuite e open source (*Traccar Client*, *GPSLogger*, *OsmAnd*, più *OwnTracks*), eliminando del tutto la necessità di scrivere e mantenere app mobile dedicate.
- **Impatto su `VLX_FrameFlow` (messo in agenda):** `VLX_FrameFlow/internal/services/gps/gps.go` verrà rifattorizzato per inviare il payload nello stesso standard OsmAnd HTTP (`speed_unit=ms`, aggiungendo `bearing`/`track` e opzionali campi extra `vlx_*`), mantenendo la **corsia preferenziale** su tunnel MLVPN (`10.1.<10+slot>.x`) e il collegamento con il registro `peers.yaml` della flotta.

### ADR-03 — Modello Private-Only e Gestore Unico ("Flotta + Esterni Send-Only")
- **Decisione:** **Nessuna mappa pubblica** esposta agli spettatori o a Internet. Esiste un **unico gestore del servizio** (lo streamer / la regia / metafora dell'*"azienda di trasporti"*) che accede alla mappa privata di controllo e gestisce l'intera piattaforma via Web GUI autenticata (`VLX_PathFlow_frontend`).
- **Due classi di sorgenti:**
  1. **Flotta nativa (`frameflow`):** unità SBC `VLX_FrameFlow` (zainetti IRL / mezzi della flotta) cablate al server tramite MLVPN e opzionalmente sincronizzate con `peers.yaml`.
  2. **Dispositivi esterni (`external`, send-only):** partecipanti a gare/eventi o personale extra flotta con smartphone Android/iOS. Ricevono un identificativo/token **write-only** per inviare la posizione via app OsmAnd: **possono solo inviare**, non vedono la mappa né gli altri partecipanti e non possiedono account sul pannello.
- **Motivazione:** Elimina alla radice registrazione utenti, gestione permessi multi-tenant, abuso/scraping delle tile delle mappe e superficie d'attacco pubblica. Gli spettatori vedono mappa e telemetria esclusivamente come overlay compositati nello stream da `VLX_VisionBridge`.

### ADR-04 — Viste supportate: Singolo, Squadra e "Tutti (autorizzati)"
- **Decisione:** Sia la mappa privata di regia sia l'overlay mappa per VisionBridge supportano tre modalità di visualizzazione:
  1. **Vista singolo dispositivo** (`?device=<slug>`).
  2. **Vista squadra** (`?team=<slug>`), con squadre creabili dal gestore (nome, colore, membri) per eventi, gare o crew multiple, con inquadratura automatica (`fitBounds`).
  3. **Vista tutti** (`?scope=all`), che include **esclusivamente** i dispositivi per cui è attivo il flag esplicito di autorizzazione `include_in_all`.

### ADR-05 — Zone di esclusione automatiche per utente (Server-Side)
- **Decisione:** Ogni utente/dispositivo può avere una o più **zone di esclusione automatiche** circolari definite da **coordinate del centro (`center_lat`, `center_lon`) e raggio in `x` km (`radius_km`)**, più un pulsante rapido di **stealth/pausa** (globale o per singolo dispositivo).
- **Vincolo tassativo di sicurezza:** Il controllo (distanza di Haversine) avviene **esclusivamente lato server in fase di ingestione**, **prima** del salvataggio su SQLite e **prima** dell'invio sui WebSocket. Le coordinate ricadenti in una zona di esclusione non raggiungono mai database, mappa o overlay.
- **Protezione anti-triangolazione:** È previsto un offset casuale fisso opzionale del centro effettivo (`zone_center_jitter`, default attivo) affinché il punto esatto protetto (es. abitazione) non sia deducibile geometricamente osservando il bordo del cerchio in cui il marker scompare in live.

### ADR-06 — Rimozione totale del GPS da `VLX_ChatBridge` e Layer Modulari Attivabili/Disattivabili
- **Decisione:** La responsabilità GPS (`POST /api/gps`, `gps_overlay.html`, `gps_overlay.js`) viene **rimossa integralmente** da `VLX_ChatBridge` e trasferita in toto a `VLX_PathFlow`.
- **Continuità 1:1 del layer HUD:** `VLX_PathFlow` espone `/overlay/hud` come **replica fedele** dell'attuale `gps_overlay.html` di ChatBridge (stessi parametri `?speed=1&alt=1&pos=1`, stile fluo su sfondo trasparente, payload WebSocket compatibile, ora selezionabile anche per `device`).
- **Ottimizzazione delle risorse:** Sia il **layer HUD** (`modules.hud_overlay_enabled`) sia il **layer Mappa** (`modules.map_overlay_enabled`) sono **attivabili e disattivabili in modo completamente indipendente** a runtime (oltre al toggle del singolo Z-layer in `VLX_VisionBridge`). In questo modo, quando la mappa non serve, Chromium non carica motori WebGL/Canvas né tile esterne, azzerando l'overhead su VPS.

### ADR-07 — Uniformità tecnologica e allocazione porte canoniche
- **Decisione:** `VLX_PathFlow` adotta lo stesso stack e gli stessi pattern degli altri 3 servizi:
  - **Backend:** Go 1.24+ (`cmd/pathflow`), SQLite in modalità WAL (`/opt/VLX_PathFlow/var/pathflow.db`), configurazione YAML hot-reload (`/opt/VLX_PathFlow/etc/pathflow.settings`), licenza GPL v3.0.
  - **Build & Installer (niente `sudo`):** si compila da utente non privilegiato (`./build.sh` rifiuta root) e si installa direttamente come **`root`** (`./VLX_PathFlow install`), esattamente come l'installer di `VLX_ChatBridge`: l'installer stesso crea `/opt/VLX_PathFlow/{bin,etc,var,static}`, copia binari e asset statici, effettua il merge dei file `.settings` senza sovrascrivere le personalizzazioni, gestisce/crea l'utente di sistema dedicato (`pathflow` di default), inizializza SQLite, imposta `chown` e registra/abilita i servizi systemd non privilegiati.
  - **Frontend:** Svelte 5 embeddato via `//go:embed` (`cmd/frontend`, `/opt/VLX_PathFlow/etc/frontend.settings`), servito dietro reverse proxy Apache su `/pathflow/`.
  - **Porte canoniche senza conflitti** in progressione diretta rispetto al trittico:
    - **`8010`** — Ingest OsmAnd HTTP, WebSocket hub e overlay HUD/Mappa (affianca la `8000` di ChatBridge).
    - **`127.0.0.1:8780`** — Control API always-on Basic Auth (segue `8760` ChatBridge e `8770` VisionBridge).
    - **`8092`** — Frontend Web GUI Svelte 5 (segue `8090` ChatBridge e `8091` VisionBridge).

---

## 3. Fuori Scope (per la v1.0)

Per mantenere il progetto snello, sicuro e rapido da realizzare, sono esplicitamente esclusi dalla v1.0 (e rimandati a eventuali evoluzioni post-1.0 in [`DEVELOPMENT_PLAN.md`](DEVELOPMENT_PLAN.md)):
- Mappe pubbliche o pagine viewer senza autenticazione.
- App mobile proprietaria Android/iOS (sostituita dallo standard OsmAnd/Traccar).
- Registrazione autonoma utenti / portale self-service multi-tenant.
- Funzionalità avanzate di gara (import GPX percorsi, checkpoint automatici, classifiche) e reverse-geocoding (nome città/quartiere): pianificati come estensioni opzionali post-1.0.

---

<sub>VLX PathFlow è parte dell'ecosistema **VLX Stream Flow** · [FrameFlow](https://github.com/viruslox/VLX_FrameFlow) · [PathFlow](https://github.com/viruslox/VLX_PathFlow) · [VisionBridge](https://github.com/viruslox/VLX_VisionBridge) · [ChatBridge](https://github.com/viruslox/VLX_ChatBridge)</sub>
