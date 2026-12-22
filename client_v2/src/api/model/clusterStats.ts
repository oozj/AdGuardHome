import type { Stats } from './stats';

export interface ClusterStats {
    data?: Stats | null;
    included?: string[];
    missing?: string[];
}
