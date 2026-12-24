# Google Drive backups (weekly + button), Telegram kept for notifications

Status: **implemented, not deployed.** Backend tests pass, the frontend builds, `uvx ansible-lint` passes. Sections 3 and 4 are what Doojonio does.

## 1. Decisions

| Topic | Decision |
|---|---|
| OAuth client | Reuse the existing Google OAuth client (the same `client_id` / `client_secret` as the blog login). Drive access is requested only when the owner clicks "Connect Google Drive". The login flow (`scope=email`) is untouched, so visitors never see a Drive prompt. |
| Who can connect | Only the owner. Every endpoint checks `back`'s `/api/policy/can_backup` (`users.role = 'owner'`) with the `sid` cookie. |
| Drive account | Whichever Google account the owner picks on the consent screen (intended: the blog owner's). It is not forced to match the login email. |
| Download button | Removed (`GET /api/backups` no longer exists). The button only starts a backup, unless one is already running. |
| Schedule | Weekly, Sunday 03:00 UTC. Configurable. |
| Retention | `keep` (default 1). After a verified upload only the newest `keep` files in the Drive folder stay. |
| Telegram | Kept for notifications only: success and failure messages (text, no zip) to `backup_users` for scheduled and manual runs. The `/start` logger stays so chat ids can still be discovered. |
| Encryption | Archive is encrypted with [age](https://github.com/FiloSottile/age) (passphrase mode) before upload, streamed with no plaintext copy on disk. The passphrase comes from the vault. |
| Staging | Gone. Production only, the staging inventory is untouched. |

**`back/` is not changed.** The work is in `backups/` (Go), `front/` (the widget on `/admin`) and the `cyberdeck` repo.

## 2. What was built

### backups service (`backups/`)

- `config.go`: new config, defaults, weekly schedule maths.
- `state.go`: `<stateDir>/state.json` (0600) holds the refresh token, account email, Drive folder id and last run.
- `archive.go`:
  - zip streamed through age.
  - `pg_dump` now **fails the run on a non-zero exit code**, with stderr in the error.
  - temp files are always removed.
  - files that vanish while zipping are skipped.
- `google.go`: `connect` and `callback` handlers.
  - State is kept in a cookie against CSRF.
  - The callback checks that the Drive permission was actually ticked.
  - A refresh token is required.
- `drive.go`: a small `driveClient` interface plus the Google implementation.
  - Resumable upload.
  - Finds or creates the folder.
  - Prune selection never deletes the file just uploaded.
- `service.go`: one run is `build archive -> upload -> verify size + md5 -> delete old`.
  - A mutex means the button and the schedule never overlap.
  - `invalid_grant` marks "reconnect needed".
  - The scheduler catches up a slot missed during downtime, once.
- `notify.go`: Telegram messages. A failure to notify is only logged.
- `handlers.go`: owner check. POSTs also reject a foreign `Origin`.
- Config dump at startup removed (it leaked secrets).

Endpoints, all owner-only except `ping`:

| Method | Path | |
|---|---|---|
| GET | `/api/backups/ping` | unchanged |
| GET | `/api/backups/status` | `{connected, reconnectNeeded, accountEmail, running, lastRun, nextRun}` |
| GET | `/api/backups/google/connect` | redirect to Google (`access_type=offline`, `prompt=consent`, scope `drive.file` + `email`) |
| GET | `/api/backups/google/callback` | stores the token, then goes to `/admin?backup_connect=ok\|denied\|failed`. It does **not** use the session cookie (see note below). |
| POST | `/api/backups/google/disconnect` | revokes the token at Google, deletes it locally |
| POST | `/api/backups/run` | `202` started, `409` already running, `400` not connected |

**Why the callback has no owner check by cookie:** `back` sets `sid` with `SameSite=Strict`, so the browser does not send it on the navigation coming back from accounts.google.com (that gave a 401). Instead `connect` (owner-only) issues a random one-time `state`, kept in server memory for 10 minutes and also in a cookie, and the callback accepts only a state that matches both. The callback then ends on a small page that navigates to `/admin` by itself. A plain HTTP redirect would still count as cross-site, and `/admin` would load without the session cookie.

Dockerfile: Go 1.26 (the new dependencies require it), dependencies are downloaded first for layer caching, and the `COPY backups.json` line is removed (the file is gitignored and bind-mounted at runtime).

### Frontend (`front/.../admin/components/backup/`)

- Status card:
  - Connected, not connected, or "reconnect needed".
  - Last run (ok, size, link to Drive, or the error), next scheduled run.
  - "Back up now" and "Disconnect" buttons.
  - "Connect Google Drive" link.
  - Progress bar, polling `/status` every 3 s while a backup runs.
- New `BackupService`, registered in `admin.module.ts`. Spec updated.

### cyberdeck

- `templates/backups.json.j2`: new shape, JSON-escaped with `to_json`. File mode is now 0600 because it holds secrets.
- `templates/docker-compose.yml.j2`: `./backups_data:/data` volume for `backups`.
- `tasks/main.yml`: ensures `backups_data` (0700).
- `defaults/main.yml`: `bloginya_backups_keep`, `_drive_folder`, `_public_url` (defaults to `bloginya_site_url`), `_schedule_weekday|time|timezone`.
- `inventories/production/group_vars/all/main.yml`: `bloginya_backups_password: "{{ vault_bloginya_backups_password }}"`.
- The vault itself is **not** edited by me.

## 3. What Doojonio must do, while I work

Nothing here blocks the code. It must be done before the first deploy.

1. Open the [Google Cloud Console](https://console.cloud.google.com/) and select the project whose id is `vault_bloginya_google_project_id` (the one that owns the "Sign in with Google" client).
2. **APIs & Services > Library**: search "Google Drive API" and click **Enable**.
3. **Google Auth Platform > Audience**: check **Publishing status**.
   - If it says **Testing**, click **Publish app** and confirm (no review for a non-sensitive scope).
   - If it already says **In production**, leave it.
4. **Google Auth Platform > Data Access > Add or remove scopes**: add `https://www.googleapis.com/auth/drive.file` and save. The existing `email` / `openid` scopes stay.
5. **Google Auth Platform > Clients**: open the existing **Web application** client and add these **Authorized redirect URIs**, then save (it can take a few minutes to apply):
   - `https://polyine.com/api/backups/google/callback`
   - `http://localhost:4200/api/backups/google/callback` (only for local dev)
6. Add the encryption passphrase to the production vault:
   ```
   cd cyberdeck
   ansible-vault edit inventories/production/group_vars/all/vault.yml
   # add:  vault_bloginya_backups_password: "<passphrase>"
   ```
   - **Save the same passphrase in your password manager.** Without it the backups cannot be decrypted.
   - `ine1103` is short. The encryption is there to protect the DB dump (user emails, Google tokens) if the Drive account is ever compromised, and a 7-character password can be brute-forced offline. I'd use a long random one, like 5+ random words.
7. Confirm the Telegram bot key (`vault_bloginya_backups_bot_apikey`) is still valid, and that everyone in `bloginya_backups_users` (production: `711733143`) has pressed **/start** in the bot. Otherwise Telegram refuses to deliver the notifications.
8. Review the changes in both repos, then commit and merge them: `bloginya` (`backups/`, `front/`, `README.md`) and `cyberdeck`.
9. (Optional, local dev) Copy `backups/backups.json.sample` to `backups/backups.json` and fill in the Google client id and secret and the Telegram values. Then run `./dev.sh`, open `http://localhost:4200/admin` as the owner and try Connect. This needs step 5, the localhost URI.

## 4. Post-deploy checklist

1. Merge to `master` in `bloginya`. The `prod_build_backups` and `prod_build_front` workflows build the new images (they trigger on `backups/**` and `front/**`). Wait for both to go green.
2. Merge the `cyberdeck` changes. Run the **Deploy** workflow (`prod_deploy.yml`, manual). It rewrites `backups.json`, creates `backups_data`, pulls the images and restarts `backups`.
3. On the server, check `docker compose logs backups` in `/opt/bloginya`.
   - It should start without a panic.
   - It should not warn about "UNENCRYPTED" or missing Google credentials.
   - It should print `next scheduled backup: ...`.
4. Log in on `https://polyine.com` as the owner and open `/admin`. The Backups card should say **Google Drive is not connected**.
5. Click **Connect Google Drive**.
   - Pick the owner's Google account.
   - Keep the Drive permission ticked on the consent screen ("See, edit, create and delete only the specific Google Drive files you use with this app").
   - You land back on `/admin` with "Google Drive connected." and "connected as <email>".
6. Click **Back up now**.
   - The progress bar runs and then shows "ok" with a size.
   - A folder `bloginya-backups` with one `bloginya-backup-....zip.age` appears in that Google Drive.
   - A ✅ Telegram message arrives for every user in `backup_users`.
7. **Test a restore once**, so you know the passphrase and the file are good:
   ```
   age -d -o backup.zip bloginya-backup-....zip.age
   unzip -l backup.zip        # drive/, uploads/ and pgdump_*.sql should be there
   ```
8. Click **Back up now** a second time and check the Drive folder still has exactly **one** file, the new one.
9. After the next Sunday 03:00 UTC, check that the scheduled run happened (Telegram message, "Last backup (scheduled)" in the card).
10. Optional failure check: click **Disconnect**, then **Back up now** should not be offered. Reconnect afterwards.

Things that can go wrong later:
- If the owner revokes access in their Google account, or the token is unused for 6 months, uploads fail with `invalid_grant`. The card shows "reconnect needed" and Telegram sends a ❌ message. Clicking **Reconnect** fixes it.
- The Drive free quota is 15 GB, shared with everything else on that account.
- The old browser-download link (`/api/backups`) returns 404.
- `cyberdeck`'s **staging** inventory has no `vault_bloginya_backups_password`. The `bloginya` role would now fail there on an undefined variable. Since staging is gone this is ignored, but if you ever bring it back, add the variable first.

## 5. Not verified

- The real Google OAuth and Drive calls (consent, upload, delete) have not been run, because they need your credentials. The logic around them is covered by unit tests with a fake Drive client: prune, verify, `invalid_grant`, not connected, overlap, encryption round-trip, schedule maths, state file.
- The Angular spec (`backup.component.spec.ts`) compiles, but it has not been run. There is no Chrome on this machine for Karma.
- The `pg_dump` path through the Docker socket was not run. It needs the real database container.
