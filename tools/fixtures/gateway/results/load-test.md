# Rate limiter load test

The per-key limiter holds its limits at **2,000 requests per second** and adds
0.3 ms to the median. No key was throttled below its plan.

> Synthetic traffic: 300 keys across three plans, 10 minutes, one node.

## Latency

| Percentile |  Before | With limiter |  Change |
| ---------- | ------: | -----------: | ------: |
| p50        |  4.1 ms |       4.4 ms | +0.3 ms |
| p95        | 11.8 ms |      12.3 ms | +0.5 ms |
| p99        | 23.6 ms |      24.9 ms | +1.3 ms |

## What was throttled

| Plan  | Limit per minute | Requests | Throttled |
| ----- | ---------------: | -------: | --------: |
| Free  |               60 |  118,400 |    31.2 % |
| Team  |              600 |  402,100 |     4.6 % |
| Scale |            6,000 |  679,500 |     0.0 % |

## How a request is decided

```mermaid
flowchart LR
  A[Request] --> B{Key known?}
  B -- no --> C[401]
  B -- yes --> D{Token left?}
  D -- no --> E[429 + Retry-After]
  D -- yes --> F[Handler]
```

## Next

- [x] Return `Retry-After` in whole seconds
- [ ] Repeat with twice the traffic
- [ ] Share buckets between nodes

The bucket itself is in [limiter.go](limiter.go).
