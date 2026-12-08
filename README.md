# Bot Control Plane

A local control plane for AI chatbots on **Zalo**, **WhatsApp**, and **Facebook Messenger**.

The app runs entirely on your machine by default at:

```text
http://127.0.0.1:3000
```

It provides a web dashboard for bots, conversations, AI providers, knowledge/training data, anti-spam, quotas, tokens, payments, and platform connections.

Created by **AnBQ**.

---

## Default access

If you cannot sign in, use the built-in fallback administrator:

```text
Username: admin
Password: imissher
```

Change this password immediately after your first login.

If the database is reset and no administrator exists, the app shows the first-run setup screen instead. In that case, create a new admin account with your own password. You can also bootstrap the first admin through `.env`:

```env
CONTROL_PLANE_ADMIN_USERNAME=admin
CONTROL_PLANE_ADMIN_PASSWORD=your-strong-password
```

The bootstrap values are only used while the database has no users.

---

## What this project is built with

| Layer | Technology |
| --- | --- |
| Backend API | Go 1.27 (`net/http`) |
| Database | SQLite (`modernc.org/sqlite`, pure Go driver) |
| Realtime | Server-Sent Events (SSE) |
| Queue | In-process queue by default |
| Frontend | Static HTML, CSS, and vanilla JavaScript |
| Desktop launcher | Python 3.12 + Tkinter (`web_ui.py`) |
| Zalo connector | Node.js + `zca-js` (`workers/zalo/zalo-js`) |
| WhatsApp gateway | GOWA binary (`tools/gowa/gowa.exe`) |
| Messenger | Facebook Graph API / Messenger Platform |
| AI providers | OpenAI-compatible HTTP APIs |
| Optional edge / tunnel | Cloudflare Tunnel and/or Cloudflare Turnstile |

The frontend is served directly by the Go control plane. There is no separate frontend build step.

---

## Requirements

Recommended environment:

- Windows 10/11 x64
- Python 3.12 or newer with Tkinter
- Node.js 20 or newer for the Zalo connector (tested with Node 24)
- GOWA binary at `tools/gowa/gowa.exe` for WhatsApp
- Optional: `cloudflared` for public HTTPS webhooks

On Windows, the first launch downloads the official Go toolchain into the project folder when needed, verifies its SHA-256 checksum, and builds the backend and worker automatically. Internet access is required for this first setup and for downloading Go dependencies. Go 1.27.2 or newer can also be installed separately and reused by the launcher. The Go control plane does not need a separate SQLite installation; the database is created automatically in `data/`.

---

## Quick start

### 1. Create the local configuration

```powershell
Copy-Item .env.example .env
```

For local-only use, keep the default host:

```env
CONTROL_PLANE_HOST=127.0.0.1
CONTROL_PLANE_PORT=3000
```

### 2. Build the Go backend (optional)

The launcher builds the backend automatically the first time you start it. To build manually instead:

```powershell
cd go
go build -o bin/controlplane.exe ./cmd/controlplane
go build -o bin/cp-worker.exe ./cmd/cp-worker
cd ..
```

`cpbackup` is optional:

```powershell
cd go
go build -o bin/cpbackup.exe ./cmd/cpbackup
cd ..
```

### 3. Install Zalo connector dependencies

Only needed if you use Zalo:

```powershell
cd workers\zalo\zalo-js
npm install
cd ..\..\..
```

### 4. Add the WhatsApp gateway

Place the GOWA executable at:

```text
tools\gowa\gowa.exe
```

GOWA is an external WhatsApp gateway binary and is not built from this repository.

### 5. Start the app

The easiest way on Windows:

```powershell
python web_ui.py
```

Then press **Start** in the launcher window.

You can also start the compiled control plane directly from the repository root:

```powershell
.\go\bin\controlplane.exe
```

Open:

```text
http://127.0.0.1:3000
```

---

## Configuration

Configuration is read from `.env`.

Optional sample files are included for local setup:

```powershell
Copy-Item .env.example .env
Copy-Item ai_providers.example.json ai_providers.json
```

The bot configuration templates are in `config-examples/bots/`. Copy a platform's `bot.json` into its matching `data/bots/<instance>/` folder if you need a starting point. Runtime data, provider secrets, bot sessions, and local binaries are intentionally not included; configure credentials in the app and keep them local.

Important variables:

| Variable | Purpose |
| --- | --- |
| `CONTROL_PLANE_HOST` | Bind address. Use `127.0.0.1` for local-only. |
| `CONTROL_PLANE_PORT` | Local HTTP port, default `3000`. |
| `DATABASE_URL` | SQLite URL, default `sqlite:///data/control_plane.db`. |
| `PUBLIC_WEBHOOK_BASE_URL` | Public HTTPS base URL used by platform webhooks. |
| `CONTROL_PLANE_PUBLIC_ORIGIN` | Public origin when running behind a proxy. |
| `CONTROL_PLANE_HTTPS` | Set to `1` when the app is served over HTTPS. |
| `CONTROL_PLANE_TRUST_PROXY` | Trust proxy headers when behind Cloudflare or another reverse proxy. |
| `CONTROL_PLANE_ALLOW_REGISTRATION` | Allow public self-registration. Keep `0` for a private local install. |
| `CONTROL_PLANE_ADMIN_USERNAME` | Optional first admin username. |
| `CONTROL_PLANE_ADMIN_PASSWORD` | Optional first admin password. |
| `SMTP_HOST` / `SMTP_PORT` | Optional mail sending for verification and password reset. |
| `SMTP_USER` / `SMTP_PASS` | Optional SMTP credentials. Prefer the Settings page. |

Do not commit `.env`, `data/`, `*.dpapi.json`, or `ai_providers.json`.

---

## How to use the bot

### 1. Sign in

Open `http://127.0.0.1:3000` and sign in with the administrator account.

### 2. Create or select a bot

The first run creates three empty, disabled bot slots:

- `zalo-01`
- `messenger-01`
- `whatsapp-01`

You can use these slots or create a new bot from the dashboard.

### 3. Connect the platform

Open the bot settings and choose the platform connection:

**Zalo**

- Use the Zalo login/QR flow in the bot settings.
- The connector runs from `workers/zalo/zalo-js`.
- Scan the QR code with the Zalo app.

**WhatsApp**

- Start the GOWA gateway.
- Scan the WhatsApp QR code shown by the bot settings.
- Keep `tools\gowa\gowa.exe` available.

**Messenger**

- Create a Facebook app and a Messenger page.
- Add the page ID, page access token, app secret, and verify token in the bot settings.
- Copy the webhook URL shown by the app into the Meta developer dashboard.
- Messenger webhooks require a public HTTPS URL. Use Cloudflare Tunnel for local development.

### 4. Configure AI providers

Open the AI provider settings and add an OpenAI-compatible provider:

- Base URL
- API key
- Model name
- Priority / fallback order

Use the built-in connection test before enabling the bot.

### 5. Add knowledge and behavior

Use the training/knowledge section to add:

- Business information
- Products and prices
- Policies
- Tone of voice / system prompt
- Reference documents

The bot uses this data together with the configured AI provider to answer customers.

### 6. Enable and test the bot

1. Enable the bot.
2. Send a test message from the real platform.
3. Open **Inbox** in the dashboard.
4. Check the AI reply, manual takeover, and message history.

### 7. Operate

Use the dashboard to:

- Read and reply to conversations.
- Pause or resume AI replies.
- Review anti-spam blocks.
- Manage tokens, quotas, and billing.
- Add users and sub-accounts.
- Inspect bot activity and logs.

---

## Cloudflare setup

Cloudflare is optional. There are two different features and they solve different problems:

- **Cloudflare Tunnel** exposes your local webhook to the internet over HTTPS.
- **Cloudflare Turnstile** adds a CAPTCHA to the login/register/setup screens.

### Option A: Cloudflare Tunnel for public webhooks

Use this when Meta, Zalo, or another platform must call your local app.

1. Install `cloudflared` on Windows.
2. Authenticate and create a tunnel:

```powershell
cloudflared tunnel login
cloudflared tunnel create bot-control-plane
cloudflared tunnel route dns bot-control-plane bot.example.com
```

3. Create or edit `%USERPROFILE%\.cloudflared\config.yml`:

```yaml
tunnel: <TUNNEL_ID>
credentials-file: C:\Users\<you>\.cloudflared\<TUNNEL_ID>.json

ingress:
  - hostname: bot.example.com
    service: http://127.0.0.1:3000
  - service: http_status:404
```

4. Run the tunnel:

```powershell
cloudflared tunnel run bot-control-plane
```

5. Update `.env`:

```env
PUBLIC_WEBHOOK_BASE_URL=https://bot.example.com
CONTROL_PLANE_PUBLIC_ORIGIN=https://bot.example.com
CONTROL_PLANE_HTTPS=1
CONTROL_PLANE_TRUST_PROXY=1
```

6. Restart the app.

7. Copy the webhook URL shown in each bot's settings into the Meta/Zalo developer dashboard.

Keep the tunnel process running while the app is in use. For production, install `cloudflared` as a Windows service or scheduled task.

Do not expose port `3000` directly to the internet.

### Option B: Cloudflare Turnstile CAPTCHA

This build intentionally ships without Cloudflare Turnstile. The Turnstile settings page, authentication gate, and CAPTCHA code were removed so a fresh install has no Cloudflare dependency.

If you want CAPTCHA protection later, integrate it as follows:

1. In the Cloudflare dashboard, create a Turnstile widget and copy its **site key** and **secret key**.
2. Add the Turnstile script to `apps/frontend/index.html`:

```html
<script src="https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit" async defer></script>
```

3. Add a widget container to the login/register/setup form and render it with the site key.
4. On the widget callback, send the token in the auth request body as `cf_turnstile_response`.
5. Validate the token on the server before login/register/setup:

```text
POST https://challenges.cloudflare.com/turnstile/v0/siteverify
secret=<secret-key>
response=<token>
remoteip=<client-ip>
```

Allow the request only when the response contains `"success": true`.

6. Add the required CSP sources in `go/internal/api/app.go`:

```text
script-src  'self' https://challenges.cloudflare.com
connect-src 'self' https://challenges.cloudflare.com
frame-src   https://challenges.cloudflare.com
```

7. Store the site key and secret key in admin settings or environment variables. Never commit the secret key.
8. Rebuild the backend and restart the app.

If you only need edge protection, you can also use Cloudflare Access or WAF rules in front of the tunnel without changing application code.

---

## Project structure

```text
apps/frontend/      Static web dashboard (HTML, CSS, JavaScript)
go/                 Go control plane, worker, and backup source
workers/            Platform worker assets and the Zalo Node.js connector
shared/             Shared runtime assets
tools/gowa/         GOWA binary location for WhatsApp
docs/               Additional project documentation
web_ui.py           Windows desktop launcher
.env.example        Configuration template
README.md           This file
```

Runtime data is written to `data/` and is ignored by Git:

```text
data/control_plane.db     SQLite database
data/bots/                Bot instance folders and bot.json files
data/chat_media/          Chat media files
data/gowa/                WhatsApp gateway state
data/knowledge/           Knowledge files used by bots
data/logs/                Runtime logs
```

---

## Reset to a clean install

Stop the app first. Then remove the runtime data and local secret files:

```powershell
Remove-Item -Recurse -Force data
if (Test-Path storages) { Remove-Item -Recurse -Force storages }
Remove-Item -Force .ai_providers.dpapi.json,.web_secrets.dpapi.json,.mail_secrets.dpapi.json,ai_providers.json
```

Start the app again:

```powershell
python web_ui.py
```

This deletes all users, chats, bots, provider keys, knowledge files, and local sessions. The app returns to the first-run setup screen unless `CONTROL_PLANE_ADMIN_USERNAME` and `CONTROL_PLANE_ADMIN_PASSWORD` are set in `.env`.

To back up instead, stop the app and copy `data/control_plane.db` somewhere safe.

---

## Security notes

- Change the default `admin / imissher` password immediately.
- Keep `CONTROL_PLANE_HOST=127.0.0.1` unless you use a tunnel or reverse proxy.
- Use HTTPS through Cloudflare Tunnel when exposing webhooks.
- Keep `CONTROL_PLANE_ALLOW_REGISTRATION=0` for a private install.
- Never commit `.env`, `data/`, `*.dpapi.json`, or `ai_providers.json`.
- Restrict access to the admin dashboard and the machine that runs the control plane.
- Treat API keys, page tokens, and bot sessions as secrets.

---

## Troubleshooting

### Cannot sign in

Try the fallback account:

```text
admin / imissher
```

If the database was reset, use the first-run setup screen to create a new administrator.

### Port 3000 is already in use

Change `CONTROL_PLANE_PORT` in `.env`, then restart. Check which process owns the port:

```powershell
Get-NetTCPConnection -LocalPort 3000 -State Listen
```

### Bot cannot connect

- Zalo: run `npm install` in `workers\zalo\zalo-js`, then scan the QR code again.
- WhatsApp: make sure GOWA is at `tools\gowa\gowa.exe` and running.
- Messenger: verify the page token, app secret, and webhook URL.

### Webhook verification fails

- Confirm the Cloudflare tunnel is running.
- Confirm `PUBLIC_WEBHOOK_BASE_URL` is the exact public HTTPS URL.
- Confirm the webhook URL in Meta/Zalo matches the URL shown in the bot settings.
- Check `data/logs/` for the request error.

### Backend changes do not take effect

Rebuild and restart:

```powershell
python -c "import web_ui; web_ui.stop()"
cd go
go build -o bin/controlplane.exe ./cmd/controlplane
go build -o bin/cp-worker.exe ./cmd/cp-worker
cd ..
python web_ui.py
```

---

## License and attribution

Created by **AnBQ**. The original concept, interface, and implementation are credited to AnBQ.

This project is intended to be released under the **MIT License**. Commercial use, modification, and redistribution are permitted under its terms. Please retain the copyright and license notices, and credit AnBQ where practical; attribution helps support future projects.

Copyright (c) 2026 AnBQ.

When creating the GitHub repository, select **MIT License** so the repository includes the full `LICENSE` file.

Cloudflare, Meta, Messenger, Zalo, WhatsApp, GOWA, OpenAI, and other product names are trademarks of their respective owners. This project is not affiliated with or endorsed by those companies.
