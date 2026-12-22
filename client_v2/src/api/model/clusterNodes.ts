import type { ClusterNode } from './clusterNode';

export interface ClusterNodes {
    role?: string;
    nodes?: ClusterNode[];
}
