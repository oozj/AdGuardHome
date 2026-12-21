Based on AdGuard Home v1.0.2.

- The online updates page now marks each server that already runs the latest verified version as **Up to date**.

- A paired server can download the update for the group, even when the primary cannot reach GitHub directly.
- The primary validates the package against the stable release and shares one verified copy per operating system and architecture in a rollout.
- Keep the existing single-node and sequential updates. Helping with a download does not change which nodes are upgraded.

Both the primary and participating secondaries must run v1.0.2-custom.3 or later to share packages. Earlier versions still need a direct download or a one-time manual upgrade. Keep configuration and working directories mounted and private.
