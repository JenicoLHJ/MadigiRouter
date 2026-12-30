# GitHub OTA transition (v1.2.0)

v1.2.0 moves MAR OTA onto GitHub: the client reads a static catalog
(`ota/catalog/catalog.json`, served by `raw.githubusercontent.com`) and
downloads the full installers from GitHub Releases, verified against GitHub's
own release-asset SHA-256 digests. The catalog is polled every 60 seconds
(`heartbeat_seconds`); each poll is the heartbeat.

Installed v1.1.1 clients do not know the GitHub backend yet, so v1.2.0 is
published **once** through the old otad service as a transition: those clients
upgrade to v1.2.0 from otad, and on the first start of v1.2.0 their
`settings.json` (written before the `backend` field existed) is migrated to
the GitHub backend automatically. After that every update comes from GitHub.

## 0. Preconditions

- The otad service must be reachable before step 4:
  `curl -s https://ota.example.com/MRA/ota/index.php/healthz` should
  answer `{"ok":true,...}`. If the site answers a cPanel 404 instead, bring
  otad back on the server (`ota/deploy/start-otad.sh` plus the
  `/MRA/ota/index.php` proxy) or point the clients at the working otad URL
  before publishing v1.2.0 there.
- An account with write access to `JenicoMadigi/MadigiRouter` (push and
  release), and the service operator's `MAR_OTA_ADMIN_KEY` for step 4.

## 1. Push the v1.2.0 source

```bash
git add -A
git commit -m "release: v1.2.0 — GitHub OTA backend with 60s heartbeat"
git push origin main
```

The push needs an account with write access to `JenicoMadigi/MadigiRouter`.

## 2. Build and publish the v1.2.0 release

Build the platform packages with the existing package workflows
(`workflow_dispatch`: `windows-package.yml`, `macos-package.yml` with
`arch=x86_64`, `fork-unix-package.yml` with `target=all`) or locally with
`bun scripts/mygo.mjs build`. The workflows upload workflow artifacts; attach
those files to the GitHub Release `v1.2.0`:

| Platform | Asset |
| --- | --- |
| Windows x64 | `mar-setup-1.2.0-amd64.exe` |
| macOS x64 | `mar-1.2.0-amd64.dmg`, `MAR-1.2.0-macOS-x64.app.zip` |
| Linux x64 | `mar_1.2.0_amd64.deb`, `mar-1.2.0-linux-amd64.tar.gz` |

On a Windows checkout the one-command path is:

```powershell
powershell -ExecutionPolicy Bypass -File .\scripts\publish-github.ps1 -Version 1.2.0 ^
  -Assets C:\path\mar-setup-1.2.0-amd64.exe
```

(`apps/desktop/package.json` is already `1.2.0` and `docs/CHANGELOG.md`
already has the `[1.2.0]` entry, so pass `-Version 1.2.0`, not `-Bump`.)

## 3. Let the OTA catalog pick up v1.2.0

Publishing the release triggers `.github/workflows/ota-catalog.yml`
(`release: published`), which runs
`go run ./cmd/mar-ota github-catalog -out catalog/catalog.json` and commits
the refreshed catalog to `main`. If needed, run the workflow manually
(`workflow_dispatch`). Check:

```bash
curl -s https://raw.githubusercontent.com/JenicoMadigi/MadigiRouter/main/ota/catalog/catalog.json \
  | python3 -c "import json,sys; c=json.load(sys.stdin); print(c['latest'], sorted(c['releases'][0]['platforms']))"
# 1.2.0 ['linux-x64-deb', 'linux-x64-tar', 'macos-x64', 'macos-x64-zip', 'windows-x64']
```

## 4. Publish v1.2.0 to otad once (the transition step)

Run from `ota/` with the service operator's **admin** key
(`MAR_OTA_ADMIN_KEY` on the server; the app key in the client cannot
publish):

```powershell
cd ota
go run ./cmd/mar-ota publish `
  -server https://ota.example.com/MRA/ota/index.php `
  -app-id MAR -api-key <ADMIN_KEY> `
  -file mar-setup-1.2.0-amd64.exe `
  -version 1.2.0 -date 2026-12-30 `
  -method exe -entry-file mar-setup-1.2.0-amd64.exe -args /S

# verify the otad catalog now offers 1.2.0
go run ./cmd/mar-ota catalog -server https://ota.example.com/MRA/ota/index.php `
  -app-id MAR -api-key <APP_KEY> -manufacturer "*"
```

Publishing the same `packageIdentity` replaces the previous version, so the
otad catalog offers v1.2.0 to every v1.1.1 client.

## 5. What happens on a v1.1.1 client

1. The otad scheduler (check on start, then every 6 hours, or "Check") sees
   v1.2.0 and downloads the installer; the silent install (`/S`) runs and the
   app restarts.
2. v1.2.0 starts. `migrateLegacyOTASettings` finds a `settings.json` without
   the `backend` field and patches it to
   `{"backend":"github","catalog_url":"https://raw.githubusercontent.com/JenicoMadigi/MadigiRouter/main/ota/catalog/catalog.json"}`.
3. From now on `Check` polls the GitHub catalog every 60 seconds
   (`heartbeat_seconds`); `last_checked_at` and `last_heartbeat_at` move on
   every poll, and a newer version is downloaded automatically when
   `auto_download` is on.

A v1.1.1 installation that never saved settings has no `settings.json`; v1.2.0
seeds the GitHub defaults from `apps/desktop/commands_ota.go` directly, so no
migration is needed there.

## 6. Verify on one machine

- `<userData>/ota/settings.json` contains `"backend": "github"`,
  `"catalog_url": "https://raw.githubusercontent.com/.../catalog.json"` and
  `"heartbeat_seconds": 60`.
- The OTA panel shows `GitHub Releases` as the update source, and
  `last_checked_at` advances every ~60 seconds.
- A later release (for example v1.2.1) appears in the panel without any otad
  publish, once the `OTA catalog` workflow has committed the refreshed
  catalog.

## Rollback

- Per machine: switch the OTA panel source back to `OTA service (otad)`. The
  file then carries `"backend":"otad"`, so the migration does not run again
  and the client keeps using the otad service.
- Do not point clients at `api.github.com/releases`: the unauthenticated API
  allows 60 requests per hour per IP, and even conditional 304 responses count.
  The static catalog on `raw.githubusercontent.com` is served from a CDN and
  does not consume that quota.
