Based on AdGuard Home v1.0.2.

- Manage ordered upstream DNS groups and the default group under DNS settings.
- Query paired servers in parallel, filter by source, and see partial results
  when a server is offline. Logs remain on their original servers.
- Preserve the newest on-disk query when paging past the memory buffer.
- Install this fork's stable releases on a single node or update all nodes,
  secondaries first. The rollout stops if a server fails its health checks.

The initial upgrade from older images requires replacing the image or native
binary on each server. Back up configuration and working data first. Keep
the working directory mounted to persist subsequent in-app updates.

Linux binaries and images support amd64 and arm64. The macOS arm64 binary
is for local testing.
