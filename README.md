# Hatchery

A lightweight, single-binary Docker-based game server manager.

Hatchery runs Pterodactyl/Pelican egg JSONs using a local Docker daemon without external Wings daemon, database server, or separate frontend build step.

## Features

- **Single static binary** (`CGO_ENABLED=0`) with an embedded vanilla HTML/CSS/JS UI.
- **Game-agnostic** — upload, create, or edit standard Pterodactyl/Pelican egg JSONs in the UI (supports install scripts, startup templates, `config.files` auto-patching, and optional `auto_fill` link resolvers).
- **Live console** — WebSocket-backed terminal with ANSI color support, command history, and scroll-up log pagination.
- **File manager** — browse, edit, delete, unzip archives, upload files or entire folders, and download files or folders as `.zip`.
- **Single-file SQLite storage** — stores servers, eggs, install logs, and auth in one database file.
- **Admin authentication** — first-run admin setup with Argon2id password hashing and `HttpOnly` session cookies.
- **Real-time status & lifecycle** — watches Docker events via Server-Sent Events, with graceful stop, force stop (SIGKILL), and optional per-server auto-start on boot.

## Quick Start (Docker Compose)

Works on Linux, macOS, and Windows. See [`examples/compose.yaml`](examples/compose.yaml):

- `hatchery-data` mounted at `/data` stores `hatchery.db`.
- `hatchery-games` mounted at `/srv/games` stores each server under `/srv/games/<server-id>` (can be swapped for any host bind mount, e.g. `/mnt/ssd/games:/srv/games`, and Hatchery will pass it through to game containers automatically).

1. Open `http://localhost:8080` and create your admin account on first launch.
2. Go to the **Eggs** tab and upload a Pterodactyl/Pelican `.json` egg (a sample FTB egg is included at [`examples/egg-ftb-server.json`](examples/egg-ftb-server.json)).
3. Click **Create Server**, pick an egg, configure its variables, then install and start it.

## Running Bare-Metal (Linux)

Requires Go 1.26+ and a user with access to Docker and `/srv/games`.

```bash
CGO_ENABLED=0 go build -o hatchery .
./hatchery
```

Optional `systemd` unit (`/etc/systemd/system/hatchery.service`):

```ini
[Unit]
Description=Hatchery Game Server Manager
After=network-online.target docker.service
Requires=docker.service

[Service]
User=youruser
ExecStart=/usr/local/bin/hatchery -listen 127.0.0.1:8080
Restart=on-failure

[Install]
WantedBy=multi-user.target
```

Put a reverse proxy (Caddy, Nginx, Traefik, or Tailscale Serve) in front of `:8080` for HTTPS — session cookies automatically set `Secure` over HTTPS.

## CLI Flags

| Flag | Default | Description |
| --- | --- | --- |
| `-listen` | `:8080` | HTTP listen address (e.g. `127.0.0.1:8080`) |
| `-db` | `~/.local/share/hatchery/hatchery.db` (`/data/hatchery.db` in Docker) | Path to the SQLite database file |
| `-reset-auth` | `false` | Clear the admin user and active sessions, then exit |

To reset the admin password in Docker:

```bash
docker compose -f examples/compose.yaml run --rm hatchery -db /data/hatchery.db -reset-auth
```

## Eggs

Hatchery uses standard Pterodactyl/Pelican egg JSON files:

- **Install scripts** run inside `scripts.installation.container` with `/srv/games/<id>` mounted at `/mnt/server`, then `chown` files back to UID/GID `1000:1000` (or Hatchery's UID/GID on bare metal).
- **Startup commands** render `{{VAR}}` placeholders and run inside the selected Docker image with `/srv/games/<id>` mounted at `/home/container`.
- **`config.files`** automatically patches `properties`, `ini`, `json`, and `file` configs before container start.
- **`auto_fill`** (optional Hatchery extension) lets an egg parse a pasted URL (such as a modpack download link), query a JSON API, and populate server fields automatically. See [`examples/egg-ftb-server.json`](examples/egg-ftb-server.json) for an example.
