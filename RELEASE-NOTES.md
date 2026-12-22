Based on AdGuard Home v1.0.2.

- Choose all nodes or a single server beside the time range on the primary dashboard. Missing servers are listed separately.
- Combine traffic, blocked counts, trends and rankings. Processing time is weighted by request count. Rankings use each server's retained hourly top 100.
- Search existing and new JSON query logs with a background SQLite index. No manual import is required. The original logs and statistics stay in place.
- Limit connection delays from unreachable peers in all-node views.
- Open this project's releases, issue form and repository from the footer.

Upgrade secondaries before the primary to include them in dashboard statistics. Older versions cannot return statistics to the primary.
