package cache

import "devflow/internal/metrics"

func recordCacheResult(op string, err error) {
	if err != nil {
		metrics.RecordCacheOp(op, metrics.CacheResultError)
		return
	}
	metrics.RecordCacheOp(op, metrics.CacheResultOK)
}
