# adlos-drop

Ein schlanker, plattformübergreifender **Ende-zu-Ende-verschlüsselter Empfangs-Daemon** in reinem Go (ohne CGO) für **Windows, macOS, Linux und Docker**.

Sende Fotos, Belege, PDFs, Sprachnotizen, beliebige Dateien oder schnelle Gedanken direkt aus dem **Adlos Messenger** sicher nach Hause – **ohne Port-Forwarding, ohne DynDNS und ohne VPN**.

---

## Was kann adlos-drop?

- **Echte Ende-zu-Ende-Verschlüsselung (AES-256-CBC, PKCS7):** Alle Texte und Dateien werden erst lokal bei dir entschlüsselt und nach erfolgreicher Ablage sofort wieder vom Relay gelöscht.
- **Kein Port-Forwarding & kein VPN nötig:** `adlos-drop` baut ausschließlich ausgehende HTTPS-Verbindungen zum Adlos-Relay (deine PocketBase-Instanz) auf.
- **Vier modulare Ziele (1 bis n gleichzeitig nutzbar – inkl. Web-Einrichtungsassistent):**
  - **Lokaler Ordner / NAS-Drop:** Speichert Dateien sauber sortiert (`YYYY-MM/YYYY-MM-DD_HHMMSS_<dateiname>`) – ideal für Synology/TrueNAS, Immich oder deinen Desktop.
  - **Nextcloud (WebDAV):** Lädt Dateien & Notizen direkt per App-Passwort in deine Nextcloud (`Adlos-Drop/YYYY-MM/...`) – ganz ohne Nextcloud-Plugin.
  - **Paperless-ngx:** Lädt Fotos/PDFs inkl. Titel & `#tags` direkt an `/api/documents/post_document/` hoch und antwortet im Chat mit der Task-ID.
  - **Obsidian / Markdown-Vault:** Hängt Textnotizen und verlinkte Anhänge (`attachments/`) direkt mit Zeitstempel an deine tägliche Notiz (`YYYY-MM-DD.md`) oder `Inbox.md`.
- **Eingebaute Setup- & Upload-Oberfläche (`http://127.0.0.1:8787`):** Plattformen per Klick aktivieren, Zugangsdaten eingeben, live Verbindung testen, QR-Code scannen und Dokumente direkt per Zielauswahl (`Lokal`, `Nextcloud`, `Paperless-ngx`, `Obsidian`) hochladen.
- **Smart-Routing & Chat-Befehle:** Automatische Zuordnung nach Dateityp oder gezielt per `#lokal`, `#nextcloud`, `#paperless`, `#obsidian` sowie `/help`, `/targets`, `/status`, `/recent`.

---

## Einfache Schritt-für-Schritt-Installation

Wähle die für dich passende Installationsmethode:

### Methode A: Fertige Programmdatei (Windows, macOS, Linux)

#### 1. Herunterladen

Lade die passende Datei für dein System unter **[Releases](https://github.com/gatzo23/adlos-drop/releases/latest)** herunter:

| System | Datei |
|---|---|
| **Windows (64-Bit / Standard-PC)** | `adlos-drop_vX.Y.Z_windows_amd64.exe` |
| **Windows (ARM)** | `adlos-drop_vX.Y.Z_windows_arm64.exe` |
| **macOS (Apple Silicon M1/M2/M3/M4)** | `adlos-drop_vX.Y.Z_darwin_arm64` |
| **macOS (Intel)** | `adlos-drop_vX.Y.Z_darwin_amd64` |
| **Linux (PC / Server / NAS x86_64)** | `adlos-drop_vX.Y.Z_linux_amd64` |
| **Linux (Raspberry Pi / ARM64)** | `adlos-drop_vX.Y.Z_linux_arm64` |

**Linux / macOS – ausführbar machen & installieren:**
```bash
chmod +x adlos-drop_*
sudo mv adlos-drop_* /usr/local/bin/adlos-drop
```
*(Hinweis für macOS: Falls beim ersten Start eine Sicherheitsmeldung erscheint, in den Systemeinstellungen unter „Datenschutz & Sicherheit“ auf „Dennoch öffnen“ klicken oder `xattr -d com.apple.quarantine /usr/local/bin/adlos-drop` ausführen.)*

**Windows:**
Benenne die heruntergeladene Datei einfach in `adlos-drop.exe` um und lege sie z. B. in `C:\Tools\adlos-drop.exe` ab.

---

#### 2. Konfiguration erstellen

Führe im Terminal (bzw. unter Windows in PowerShell) aus:

```bash
adlos-drop init
```

Dabei wird automatisch eine fertige Beispiel-Konfiguration im Standard-Ordner deines Betriebssystems angelegt:
- **Windows:** `%AppData%\adlos-drop\config.yaml`
- **macOS:** `~/Library/Application Support/adlos-drop/config.yaml`
- **Linux:** `~/.config/adlos-drop/config.yaml`

Öffne diese Datei mit einem Texteditor und aktiviere die gewünschten Ziele (Beispiele siehe unten unter [Ziele konfigurieren](#ziele-konfigurieren)). Standardmäßig ist bereits der lokale Ordner (`./drops`) aktiv – du kannst also sofort testen!

---

#### 3. Mit dem Adlos Messenger koppeln

Starte einmalig den Kopplungsmodus:

```bash
adlos-drop pair
```

*(Tipp: Mit `adlos-drop pair --web` wird der QR-Code zusätzlich im Browser unter `http://127.0.0.1:8787` angezeigt – praktisch, falls der Terminal-QR-Code schlecht lesbar ist.)*

1. Öffne den **Adlos Messenger** auf deinem Smartphone.
2. Tippe auf **Kontakt hinzufügen** → **QR-Code scannen**.
3. Scanne den angezeigten QR-Code.
4. Sobald der Handshake eingeht, speichert `adlos-drop` den Schlüssel sicher lokal (`state.json`), löscht den Handshake vom Relay und sendet dir eine Bestätigung direkt im Adlos-Chat.

---

#### 4. Daemon starten

```bash
adlos-drop run
```

Fertig! Jede Datei, jedes Foto, jede Sprachnotiz und jede Textnachricht, die du jetzt im Adlos Messenger an **Adlos Drop** sendest, landet automatisch und Ende-zu-Ende-verschlüsselt an deinem Ziel.

---

### Methode B: Installation mit Docker / Docker Compose (ideal für NAS & Server)

1. **Repository klonen oder Verzeichnis anlegen:**
   ```bash
   git clone https://github.com/gatzo23/adlos-drop.git
   cd adlos-drop
   mkdir -p config drops obsidian-vault
   cp config.example.yaml config/config.yaml
   ```

2. **`config/config.yaml` anpassen:**
   Stelle sicher, dass die Container-Pfade passen:
   ```yaml
   targets:
     folder:
       enabled: true
       path: "/drops"
     obsidian:
       enabled: false
       vault_path: "/obsidian"
   ```

3. **Einmalig mit dem Adlos Messenger koppeln:**
   ```bash
   docker compose run --rm adlos-drop pair --config /config/config.yaml
   ```
   QR-Code im Adlos Messenger scannen und Bestätigung abwarten.

4. **Dauerhaft im Hintergrund starten:**
   ```bash
   docker compose up -d
   ```

Logs prüfen:
```bash
docker compose logs -f adlos-drop
```

---

### Methode C: Direkt mit Go installieren / selbst kompilieren

Voraussetzung: **Go 1.24** oder neuer.

```bash
go install github.com/gatzo23/adlos-drop/cmd/adlos-drop@latest
```

Oder aus dem geklonten Repository:
```bash
git clone https://github.com/gatzo23/adlos-drop.git
cd adlos-drop
CGO_ENABLED=0 go build -trimpath -o adlos-drop ./cmd/adlos-drop
```

---

## Ziele konfigurieren (am einfachsten per Browser-Assistent!)

Sobald `adlos-drop run` läuft, öffne einfach **`http://127.0.0.1:8787`** im Browser:
1. Wechsle auf **„⚙️ Plattformen einrichten“**.
2. Hake 1 bis n gewünschte Plattformen an (**Lokal / NAS**, **Nextcloud**, **Paperless-ngx**, **Obsidian**).
3. Gib die jeweiligen Zugangsdaten ein, klicke auf **„Verbindung testen“** und speichere – Änderungen sind sofort ohne Neustart aktiv.
4. Unter **„📤 Dokument hochladen“** kannst du Dateien auch direkt im Browser ablegen und einfach per Klick wählen (`Lokal`, `Nextcloud`, `Paperless-ngx`, `Obsidian`).

Alternativ kannst du die Ziele auch direkt in der `config.yaml` eintragen:

### 1. Nextcloud (WebDAV)
```yaml
targets:
  nextcloud:
    enabled: true
    url: "https://cloud.beispiel.de"
    username: "dein-benutzername"
    app_password: "DEIN_APP_PASSWORT" # oder "${NEXTCLOUD_APP_PASSWORD}"
    folder: "Adlos-Drop"
    organize_by_month: true
```
*(Ein App-Passwort erstellst du in Nextcloud unter Persönliche Einstellungen → Sicherheit → Geräte & Sitzungen → Neues App-Passwort erstellen.)*

### 2. Paperless-ngx
```yaml
targets:
  paperless:
    enabled: true
    url: "http://192.168.1.10:8000"
    api_token: "DEIN_PAPERLESS_API_TOKEN" # oder "${PAPERLESS_API_TOKEN}"
    resolve_tags: true
    default_tags:
      - "adlos-drop"
```
*(Den API-Token findest du in Paperless-ngx unter Profil → Mein Profil → API-Token generieren.)*

### 3. Lokaler Ordner / NAS-Drop
```yaml
targets:
  folder:
    enabled: true
    path: "/pfad/zu/deinem/drop-ordner"
    organize_by_month: true   # legt YYYY-MM/YYYY-MM-DD_HHMMSS_<dateiname> an
    save_text_as_file: true
```

### 4. Obsidian / Markdown-Vault
```yaml
targets:
  obsidian:
    enabled: true
    vault_path: "/pfad/zum/Obsidian-Vault"
    mode: "daily"             # "daily" (YYYY-MM-DD.md) oder "inbox" (Inbox.md)
    daily_folder: "Daily"
    attachments_folder: "attachments"
```

---

## Automatischer Start beim Hochfahren (optional)

- **Linux (`systemd` User-Service):**
  ```bash
  mkdir -p ~/.config/systemd/user
  cp deploy/systemd/adlos-drop.service ~/.config/systemd/user/
  systemctl --user daemon-reload
  systemctl --user enable --now adlos-drop
  ```
- **macOS (`launchd` LaunchAgent):**
  ```bash
  cp deploy/launchd/de.adlos.drop.plist ~/Library/LaunchAgents/
  launchctl load -w ~/Library/LaunchAgents/de.adlos.drop.plist
  ```
- **Windows (Autostart-Aufgabe ohne Admin-Rechte):**
  In PowerShell im Projektordner ausführen:
  ```powershell
  .\deploy\windows\install-task.ps1 -BinaryPath "C:\Tools\adlos-drop.exe"
  ```

---

## Nutzung & Chat-Befehle im Adlos Messenger

| Was du im Adlos-Chat sendest | Was passiert |
|---|---|
| Foto eines Belegs + `#steuer Rechnung Handwerker` | Smart-Routing → **Paperless-ngx** mit Titel „Rechnung Handwerker“ & Tag `steuer` |
| `Idee: Zug nach Südtirol buchen #reise` | Smart-Routing → **Obsidian** tägliche Notiz (`YYYY-MM-DD.md`) mit Zeitstempel |
| Sprachnotiz oder beliebige Datei | Smart-Routing → **Lokaler Ordner / NAS** (`2026-12/2026-12-08_113000_...`) |
| Foto + `#folder #paperless` | Wird **gleichzeitig** an Paperless-ngx und in den lokalen Ordner geliefert |
| `/status` | Prüft live Relay, Paperless-ngx API sowie Schreibrechte auf Ordner & Vault |
| `/targets` | Zeigt aktive/deaktivierte Ziele und aktive Smart-Routing-Regeln |
| `/recent` | Zeigt die letzten 5 verarbeiteten Drops |
| `/help` | Zeigt alle Befehle und Routing-Beispiele |

---

## Sicherheit & Mehrbenutzer-Betrieb

- **Allowlist:** Über `security.allowed_senders` lassen sich erlaubte Sender-IDs oder Benutzernamen strikt begrenzen.
- **Geschütztes Pairing:** Sobald ein Gerät gekoppelt ist, ignoriert `adlos-drop run` neue Handshakes. Weitere Familienmitglieder werden gezielt über `adlos-drop pair` gekoppelt.
- **Path-Traversal-Schutz:** Alle Dateinamen und Unterordner werden bereinigt und strikt auf das konfigurierte Zielverzeichnis begrenzt.
- **Zero-Retention auf dem Relay:** Handshakes und verarbeitete Nachrichten/Dateien werden unmittelbar nach erfolgreicher lokaler Ablage vom PocketBase-Relay gelöscht.

---

## Entwicklung & Tests

```bash
go vet ./...
go test -race -v ./...
```

## Lizenz

MIT – siehe [LICENSE](LICENSE).
