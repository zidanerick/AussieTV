# Docker and Unraid installation

Docker is the supported deployment for AussieTV. Linux amd64/arm64 images
include FFmpeg, fonts and certificates. Use Docker Engine with Compose v2,
Unraid or Docker Desktop in Linux-container mode. The container runs as
UID/GID 10001. No privileged mode, host networking or host FFmpeg is required.

## Image selection

- Main beta: `ghcr.io/zidanerick/aussietv:experimental-v0.1.0-beta.1`
  (historical tag retained for upgrades).
- Development: `ghcr.io/zidanerick/aussietv:docker-preview`.
- Pin an exact tested revision: `ghcr.io/zidanerick/aussietv:sha-<commit>`.

CI publishes only after tests pass. A successful branch push is not proof
that its image has been published. Use [Actions](https://github.com/zidanerick/AussieTV/actions)
and [GHCR](https://github.com/zidanerick/AussieTV/pkgs/container/aussietv).
If GHCR requires authentication, use an authorised package read token or
load the tested architecture artifact with `docker load -i archive.tar.gz`
after verifying SHA256SUMS. The loaded tag is aussietv:ci.

## Docker Compose

Copy .env.example to .env, chmod 600 and edit it. For Jellyfin, generate a private
feed key with `openssl rand -hex 24`. Browser credentials are created separately.

| Mode | Command |
| --- | --- |
| Browser and Jellyfin | `docker compose -f compose.web.yaml -f compose.jellyfin.yaml up -d --wait` |
| Jellyfin only | `docker compose up -d --wait` |
| Browser only | `docker compose -f compose.web.yaml up -d --wait` |

The three files are intentionally retained for existing installations.
Use the same file arguments for pull, up, logs and down. A single container
serves both listeners in combined mode; do not start the modes as separate
instances on conflicting ports. Browser UI defaults to http://127.0.0.1:45781
on the host. Both published ports default to host loopback. If Jellyfin is on
another host, set AUSSIETV_FEED_HOST_BIND to a reachable private host IP
and AUSSIETV_JELLYFIN_BASE_URL to its reachable address (not Jellyfin's own
web UI). For browser LAN viewing use an HTTPS reverse proxy with a trusted
certificate, preserve Host, set AUSSIETV_WEB_ORIGIN to the exact browser
origin, and restrict direct access to the backend.

## Unraid

The [manual template](../unraid/AussieTV.xml) is installed through Unraid's
Docker tab. Save the raw XML on the Unraid server as
`/boot/config/plugins/dockerMan/templates-user/my-AussieTV.xml`.
In **Docker → Add Container**, select **AussieTV** from the **Template**
menu. You can also create the container manually using the table below.
[Unraid template storage](https://docs.unraid.net/unraid-os/using-unraid-to/run-docker-containers/community-applications/).

1. Prepare the appdata directory before applying the template.
2. For browser access, configure your private HTTPS reverse proxy to forward
   to the Unraid host on TCP 45781 and preserve the original Host header.
   Enter the proxy URL without a trailing slash as **Browser Origin** and
   use the same URL for **WebUI**.
3. If using Jellyfin, enable **Jellyfin Listener** with `0.0.0.0:45782`,
   set **Jellyfin Feed Port** to `45782`, fill in the **Jellyfin Base URL**
   reachable from Jellyfin, and generate a separate **Jellyfin Key**.
   Then follow the [Jellyfin setup guide](JELLYFIN.md).
4. Click **Apply** and verify the container reaches **healthy**. For
   browser access, read the initial administrator password under **Logs**,
   then open the configured WebUI URL.

| Setting | Value |
| --- | --- |
| Repository | Main beta tag above, or docker-preview for development |
| Network | Bridge |
| Privileged | No |
| Appdata | /mnt/user/appdata/aussietv mapped to /data |
| Browser port | 45781/TCP (if enabled) |
| Jellyfin feed port | 45782/TCP (if enabled) |
| Extra parameters | --read-only --cap-drop ALL --security-opt no-new-privileges --tmpfs /tmp:rw,noexec,nosuid,size=16m |

For a **new** appdata directory only:
`mkdir -p /mnt/user/appdata/aussietv && chown 10001:10001 /mnt/user/appdata/aussietv && chmod 700 /mnt/user/appdata/aussietv`.
Do not recursively change unrelated appdata ownership. Existing working
mounts need no change. Set WebUI to the configured browser origin in Advanced
View. The template leaves it blank for safety. Do not expose these ports to
the Internet. A manual template has static CI tests but no automated Unraid GUI test.

## Environment reference

| Variable | Purpose / example |
| --- | --- |
| AUSSIETV_MODE | server (image default; required) |
| AUSSIETV_WEB_BIND | 0.0.0.0:45781 or empty to disable |
| AUSSIETV_WEB_ORIGIN | Exact http(s) origin, no trailing slash |
| AUSSIETV_JELLYFIN_BIND | 0.0.0.0:45782 or empty to disable |
| AUSSIETV_JELLYFIN_BASE_URL | Reachable AussieTV URL, e.g. http://192.168.1.10:45782 |
| AUSSIETV_JELLYFIN_KEY | Separate secret, minimum 24 characters |
| AUSSIETV_JELLYFIN_REGION | Melbourne or supported region |
| AUSSIETV_JELLYFIN_STREAM_MODE | redirect (default), relay, mpegts, fast-tune |
| AUSSIETV_EXTRA_AU_CHANNELS | 1 for selected expansion, otherwise 0 |
| AUSSIETV_PROVIDERS_FILE | Optional /data/providers/providers.json |
| AUSSIETV_TELETEXT_CONFIG | Optional /data/teletext.json; embedded default otherwise |
| AUSSIETV_TELETEXT_VIDEO | 1 for channel 995, otherwise 0 |
| AUSSIETV_JELLYFIN_ARTWORK_SYNC | 1 for opt-in direct artwork repair |
| AUSSIETV_JELLYFIN_SERVER_URL | Jellyfin server URL for artwork repair |
| AUSSIETV_JELLYFIN_API_KEY | Dedicated Jellyfin administrator API key (not feed key) |

Compose-only variables: AUSSIETV_IMAGE, AUSSIETV_HOST_BIND,
AUSSIETV_FEED_HOST_BIND. Keep network addresses, Jellyfin keys and optional
configuration file paths in the deployment. Feed-only mode has no browser
listener. Protect the Docker logs, .env, backups and reverse proxy logs.

## First sign-in and upgrades

On the first launch with the browser enabled, read the temporary password
from the container logs. Run `docker compose -f compose.web.yaml logs aussietv`
for web-only Compose, use the same pair of Compose files for combined mode,
or open **Logs** on the Unraid container. Sign in as `admin` and replace the
temporary password. AussieTV writes the temporary password once when it creates
the account database. Clear access to any copies of those logs after setup.

When upgrading from shared browser authentication, remove
`AUSSIETV_WEB_USER` and `AUSSIETV_WEB_PASSWORD` from your deployment. The
initial administrator receives a fresh password. Keep the existing /data
mount and back up `aussietv-accounts.json` along with your other appdata.
Select **Keep me signed in for 30 days on this device** to stay signed in
after a browser or container restart. Use this option on a trusted device.
For a shared TV, sign out before switching from a parent or administrator
account to a child account. Signing out clears that device's saved sign-in.
A password change clears saved sign-ins on other devices. A password reset
clears all sign-ins for that account.

## Accounts, ratings and operating settings

- **Administrator** creates all account types, sets viewing limits and
  manages operating settings. An administrator can assign a new child
  account to an existing parent.
- **Parent** creates child accounts, sets ratings and resets passwords
  for their assigned children. Parents can watch regular browser TV.
- **Viewer** watches browser TV and manages their own password. Administrators
  can optionally give a viewer a rating limit.
- **Child** has a required maximum rating. A PG limit permits G and PG.
  Restricted accounts only see channels with an eligible programme on air.
  Missing, expired or unrecognised ratings block playback. Ratings come
  from the index's XMLTV listings and configured provider XMLTV guides.
  Restricted playback is rechecked for each media request and can continue
  briefly from video already buffered by the browser.

Open **Account → Operating settings** to set the expanded channel lineup,
Jellyfin guide region, stream transport and optional Teletext video channel.
Save and restart the container to apply the settings. These saved values
override the corresponding environment defaults whenever the browser listener
is enabled. A feed-only deployment continues to use environment variables.
Browser viewing limits apply to AussieTV profiles. The separate keyed
Jellyfin feed uses Jellyfin's own user controls. Keep the feed key private.

## Updates and rollback

Use Unraid Check for Updates / Update, or the same Compose file arguments
used to start the service with pull then up -d --wait. Preserve /data,
environment variables, existing feed URLs and keys. Back up appdata
and private deployment configuration before updates. Do not use down -v
unless deliberately deleting the named volume. Roll back by pinning the
previous tested SHA image and recreating the container.

Inspect docker ps, docker logs AussieTV or docker compose logs. Health checks
test authenticated listeners locally, not external stream availability.
Use /jellyfin/diagnostics?key=YOUR_KEY for redacted playback status (never
share the URL/key). A browser tab closing does not stop the container.
SIGTERM triggers shutdown. Docker restarts use restart: unless-stopped.

## Historical Windows releases

Native installers and portable ZIPs are retired. The
[GitHub release archive](https://github.com/zidanerick/AussieTV/releases)
retains the original downloads and tags for reference. For a supported
Windows deployment, use Docker Desktop with Linux containers and follow
the Compose instructions above.

## Local development

```sh
docker build -t aussietv:local .
# Set AUSSIETV_IMAGE=aussietv:local in .env
docker compose -f compose.web.yaml -f compose.jellyfin.yaml up -d --wait
```

No native binary package is produced. Source-level tests remain available
to contributors; [developer instructions](../AGENTS.md).
