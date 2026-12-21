#!/bin/sh
set -eu

for key in PLATFORM_API_URL PLATFORM_API_KEY DISCORD_BOT_TOKEN DISCORD_OUTAGE_ALERT_USER_ID; do
    file="/run/secrets/$key"
    if [ -f "$file" ]; then
        value=$(cat "$file")
        if [ -z "$value" ]; then
            echo "Empty Docker secret: $key" >&2
            exit 1
        fi
        export "$key=$value"
    fi
done

exec dotnet /app/SixMd.Bot.dll "$@"
