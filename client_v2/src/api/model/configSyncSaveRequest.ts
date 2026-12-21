import type { ConfigSyncSaveRequestRole } from './configSyncSaveRequestRole';

export interface ConfigSyncSaveRequest {
    role: ConfigSyncSaveRequestRole;
    links?: string[];
}
