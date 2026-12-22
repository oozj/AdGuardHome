import type { QueryLogItem } from './queryLogItem';

/**
 * Query log
 */
export interface QueryLog {
    missing?: string[];
    oldest?: string;
    data?: QueryLogItem[];
}
