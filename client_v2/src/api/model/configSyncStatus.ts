import type { ConfigSyncPeerStatus } from './configSyncPeerStatus';
import type { ConfigSyncStatusRole } from './configSyncStatusRole';

export interface ConfigSyncStatus {
    role: ConfigSyncStatusRole;
    link?: string;
    peers: ConfigSyncPeerStatus[];
}
