# Rate limiter load test

At **4,000 requests per second**, twice the first run, the limiter still holds
its limits. The p99 grows by 3.8 ms: keys of the Scale plan contend for one lock.

> Synthetic traffic: 300 keys across three plans, 10 minutes, one node.

## Latency

| Percentile | 2,000 req/s | 4,000 req/s |  Change |
| ---------- | ----------: | ----------: | ------: |
| p50        |      4.4 ms |      4.6 ms | +0.2 ms |
| p95        |     12.3 ms |     14.0 ms | +1.7 ms |
| p99        |     24.9 ms |     28.7 ms | +3.8 ms |

## Recommendation

Shard the bucket map by key before the limiter goes to the Scale plan. Sixteen
shards bring the p99 back to 25.2 ms in a quick trial.

## Next

- [x] Return `Retry-After` in whole seconds
- [x] Repeat with twice the traffic
- [ ] Shard the bucket map
