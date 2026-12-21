# 6MD Discord bot

This image builds [Discord_Bot](https://github.com/6th-Maroon-Division/Discord_Bot)
from the Git commit pinned in the Dockerfile. The .NET 10 SDK restores locked
dependencies and runs the upstream tests. The runtime runs as UID/GID 10001
and needs outbound access to Discord and the website. No inbound port is required.

## Docker Compose

Run from this directory. For a first installation, create the private settings file.

```sh
install -m 600 .env.example .env
```

Replace all four placeholders in `.env`. Use the website's HTTPS URL ending
in `/api`, its bot API key, the Discord bot token and the numeric Discord user
ID for outage alerts. Enable Server Members Intent and Message Content Intent
in the Discord Developer Portal. Configure guild behavior on the website.

**Run only one worker per integration.** If migrating, stop the old worker
and transfer its recovery journal before starting. The default command uses
`--production-state`, so the journal belongs at
`/app/state/production/recovery.json` in the persistent volume, owned by
10001:10001. Back up the volume and avoid `docker compose down -v`.

```sh
docker compose build
docker compose run --rm discord-bot --production-state --check-state
docker compose run --rm discord-bot --check
docker compose up -d
docker compose logs -f discord-bot
```

The first check reads local state. A missing journal is expected only for a
fresh deployment. The second checks the website and Discord without starting
workers. Resolve any errors before starting the service.

## Docker Swarm

The default image comes from the main branch workflow. Label exactly
one node because the volume is local to that node.
Create these four external Swarm secrets. Each contains only its raw value,
without quotes or a variable name. The entrypoint loads them from
`/run/secrets` before starting the bot.

| Swarm secret | Value |
| --- | --- |
| `platform_api_url` | HTTPS website API URL ending in `/api` |
| `platform_api_key` | Website bot API key |
| `discord_bot_token` | Discord bot token |
| `discord_outage_alert_user_id` | Numeric Discord user ID for outage alerts |

On a manager, replace NODE with the chosen hostname.

```sh
docker node update --label-add discord-bot=true NODE
docker stack deploy -c docker-compose.swarm.yml discord-bot
```

Keep the same stack name and node
across updates to reuse the journal. If the GHCR package is private, log in
to GHCR and add `--with-registry-auth` to the deploy command.

For a deployment without GHCR, run the following on the selected manager
after creating the secrets and setting the node label above. Use this deploy
command in place of the registry deployment, including for updates.

```sh
revision=$(sed -n 's/^ARG BOT_COMMIT=//p' Dockerfile | cut -c1-12)
export DISCORD_BOT_IMAGE="sixmd-discord-bot:$revision-secrets"
docker build -t "$DISCORD_BOT_IMAGE" . &&
  docker stack deploy --resolve-image never -c docker-compose.swarm.yml discord-bot
```

### Activating the staged deployment on mail

The zero-replica service has no secrets attached. Once all four secrets exist,
run this on `mail` to attach them and start one worker. Scaling the staged
service alone would leave the credentials unmounted.

```sh
docker stack deploy --resolve-image never -c /serverdata/discord-bot/stack.yml discord-bot
docker stack services discord-bot
docker service ps discord-bot_discord-bot
```

## Updates

Change `BOT_COMMIT` in the Dockerfile to a reviewed full Git SHA, then run
`docker compose up -d --build` for Compose. For Swarm, redeploy after the
workflow publishes the updated image. Upstream pushes alone do not rebuild it.
