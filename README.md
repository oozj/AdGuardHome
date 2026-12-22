# AdGuard Home with Upstream DNS Rule Groups

This is an AdGuard Home fork that adds ordered upstream DNS rule groups while
keeping the familiar AdGuard Home interface.

## Features

- Remote hostname-rule subscriptions with manual refresh.
- Custom rule groups with editable DNS servers and a full-page rule editor.
- Ordered matching by priority, with the list order matching execution order.
- Exception rules that skip the current group and continue to the next group.
- A non-removable Default group for unmatched DNS questions.
- Hostname match testing and visible subscription or compile errors.
- Primary-to-secondary configuration synchronization with copyable pairing
  links, automatic pushes after saves, validation, and manual retry.
- Query logs on the primary with a server selector, source labels, and
  partial results when a paired server is unavailable.
- Dashboard statistics for all available servers or one selected server.
- Background SQLite indexing for existing and new JSON query logs.
- Single-server and sequential updates from this fork's stable releases.

Matching is based on DNS question names.  URL paths, query strings, and
fragments are not available in DNS requests and are therefore ignored.

## Container images

Matching images are published to GitHub Container Registry and Docker Hub:

```text
ghcr.io/oozj/adguardhome:latest
ghcr.io/oozj/adguardhome:sha-COMMIT_SHA
docker.io/oozjzj/adguardhome:latest
docker.io/oozjzj/adguardhome:sha-COMMIT_SHA
```

Use `latest` for the newest build or a SHA/version tag for reproducible
deployments. Release tags follow the format `v1.0.2-custom.1`.

Both registries provide Linux/AMD64 and Linux/ARM64 images.  A fixed version
tag is published only from the matching Git tag and is never moved by normal
branch builds.

## Docker deployment

Create persistent directories:

```sh
sudo mkdir -p /opt/adguardhome/conf /opt/adguardhome/work
```

Start the container with host networking:

```sh
docker run -d \
  --name adguardhome \
  --restart unless-stopped \
  --network host \
  -v /opt/adguardhome/conf:/opt/adguardhome/conf \
  -v /opt/adguardhome/work:/opt/adguardhome/work \
  ghcr.io/oozj/adguardhome:latest
```

Open the setup or management interface:

```text
http://SERVER_IP:3000
```

The DNS service listens on TCP and UDP port 53.  Ensure those ports and TCP
port 3000 are not already used by another service.

## Docker Compose

Create `compose.yaml`:

```yaml
services:
  adguardhome:
    image: ghcr.io/oozj/adguardhome:latest
    container_name: adguardhome
    network_mode: host
    restart: unless-stopped
    volumes:
      - /opt/adguardhome/conf:/opt/adguardhome/conf
      - /opt/adguardhome/work:/opt/adguardhome/work
```

Start it:

```sh
docker compose up -d
```

## Upgrade

Install a release with online updates on each node once. Keep the working
directory private, persistent, writable and executable. Start native builds
with explicit `-w` and `-c` paths. Containers use these options by default.

On the authenticated primary, open **Settings → Online updates** and
refresh the release information. Select a single node or **Update all**.
The primary waits for each secondary to return with the requested version
and working DNS before continuing. It updates itself last. A failure stops
the batch. Versions already at the target are skipped.

The primary checks the stable release from `oozj/AdGuardHome` over HTTPS.
When its route is unavailable, a paired secondary can relay that connection.
The primary still verifies GitHub's certificate and release metadata.
If a download is slow or fails, other nodes can supply the package, including
for a different target architecture. The primary verifies the first complete
package against GitHub's SHA-256 digest and reuses it for the rest of that
rollout on the same platform. Temporary downloads are discarded automatically.

Paired recipients check the transfer against the primary's authenticated
instructions without contacting GitHub. They check the binary version and
configuration before starting the candidate. Protect pairing links as
administrator credentials. Use HTTPS or a trusted private network for
pairing and configuration sync. Both sides need v1.0.2-custom.3 or later
for sharing. Older nodes use their original direct downloader.

The launcher retains the prior version while it checks startup.
A failed start restores the previous
configuration and executable. Keep an independent backup before upgrades.
The container image tag stays unchanged during in-app updates.

For Docker Compose:

```sh
docker compose pull
docker compose up -d
```

For `docker run`, pull the image, remove the old container, and run the same
deployment command again.  Configuration and runtime data remain in the two
mounted directories.

## Rule evaluation order

1. Client-specific upstream DNS settings.
2. Enabled subscription and custom groups from top to bottom.
3. The Default group.

Lower numeric priority values appear earlier.  Groups with the same priority
retain their saved order.

## Configuration synchronization

Open **Settings → Configuration sync** on every server:

1. Select **Secondary server** on each receiving node, save, and copy its
   pairing link.
2. Select **Primary server** on the authoritative node and save.
3. Add each secondary pairing link.  Adding a node triggers an initial push.
4. Later configuration saves on the primary automatically trigger another
   push.  **Sync now** retries all configured secondary servers.

The complete `AdGuardHome.yaml` configuration is synchronized except for each
node's own `config_sync` section.  Query logs, statistics databases, sessions,
and downloaded cache files remain local.  A secondary validates the received
configuration before replacing its file and then requests a supervised
restart.  Run every node under systemd, Docker, or another restart-capable
service manager.

Pairing links grant permission to replace a secondary server's configuration.
Treat them like passwords and prefer HTTPS between nodes when available.

## Dashboard and log storage

On the primary, use the selector next to the time range to switch between
all nodes, the primary, and individual secondaries. The protection switch
always controls the local server. Upgrade the secondaries first. The
dashboard lists nodes that cannot return the requested interval.

Counts are summed across reporting nodes. Processing time is weighted by
query count. Rankings combine the top 100 entries retained per category
per hour on each server. Statistics stay in each server's local database.

With file logging enabled, Linux and macOS releases build a disposable
SQLite index beside the JSON logs in `querylog.json.index-v1/`. No separate
database service or manual migration is needed. The index contains sensitive
host and client identifiers. Keep it private along with the original logs.
Rotation and clearing also remove the corresponding index. Searches fall
back to JSON when space is low, the index is unavailable, or the search
is too broad. A generation with more than 100,000 distinct hostnames or
8,192 client identifiers uses the original reader.

## License

This fork follows the license of the upstream
[AdGuard Home](https://github.com/AdguardTeam/AdGuardHome) project.
