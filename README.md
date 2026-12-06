# loadline

loadline is a small HTTP load tester written in Go with only the standard library. It sends requests with a fixed number of workers, reports latency percentiles, and exits with code 2 when a threshold is broken. A CI job can fail on a slow build the same way it fails on a broken test.

```bash
go install github.com/AndrewLengLy/loadline@latest

loadline -url http://localhost:8080/v1/predict -body @body.json \
  -c 16 -d 20s -warmup 50 -max-p95 250ms -max-error-rate 0.001
```

```
target       http://localhost:8080/v1/predict (16 workers)
requests     2895 in 15.001s (193.0 req/s)
ok (2xx)     2895   error rate 0.0000
  status 200  2895
latency      min 9.01ms  mean 82.61ms  max 262.82ms
             p50 80.18ms  p90 113.77ms  p95 128.35ms  p99 200.85ms
```

That output is from load testing [modeldock](https://github.com/AndrewLengLy/modeldock), a model-serving toolkit. The first run showed throughput dropping by half once more than one client connected, which led to the fixes described in its README.

## Flags

| Flag | Default | Meaning |
| --- | --- | --- |
| `-url` | (required) | Target URL |
| `-method` | GET, or POST with a body | HTTP method |
| `-H` | | Header as `"Key: Value"`, repeatable |
| `-body` | | Request body, or `@file` to read one from a file |
| `-bodies` | | JSON Lines file, one body per line, sent round-robin |
| `-c` | 10 | Concurrent workers |
| `-n` | 0 | Total requests (0 for no limit) |
| `-d` | 10s if `-n` is unset | How long to run |
| `-rate` | 0 | Total requests per second (0 for as fast as the workers go) |
| `-timeout` | 10s | Per-request timeout |
| `-warmup` | 0 | Requests to send first and leave out of the results |
| `-json` | off | Print the result as JSON |
| `-max-p95`, `-max-p99` | | Fail if that percentile is above the value |
| `-max-error-rate` | | Fail if the share of non-2xx responses and errors is above the value (0 to 1) |
| `-min-rps` | | Fail if throughput is below the value |

Exit codes: 0 pass, 1 usage or setup error, 2 a threshold was broken.

## How it counts

- Latency covers every request that got a response, including non-2xx. Requests with no response (timeouts, refused connections) are counted as errors by kind and left out of latency.
- Percentiles use the nearest-rank method on the full sorted sample, with no histogram approximation.
- When `-d` ends the run, requests still in flight are dropped from the results. They were cut off by loadline, so they do not count against the server.
- Without `-rate`, the workers send the next request as soon as the last one returns (a closed loop). With `-rate`, a ticker paces requests across all workers. Latency is measured from when each request was sent, so a server that falls behind a fixed rate will look better than it is. For capacity questions, compare runs at different `-c` values.

## Docker

The image is the static binary plus CA certificates in an empty `scratch` image (about 9 MB). It has no shell and runs as an unprivileged user.

```bash
make image VERSION=0.1.0
docker run --rm --network host loadline:0.1.0 -url http://127.0.0.1:8080/healthz -d 5s
```

## Development

```bash
make test     # gofmt check, go vet, go test -race with coverage
make build    # static Linux binary in dist/
```

22 tests cover percentile math, exact request counts with warmup, the concurrency cap, the rate limiter, round-robin bodies and headers, non-2xx counting, timeout and refused-connection classification, cancellation, flag parsing and exit codes. They run against `httptest` servers, so they need no network. Coverage is 96.6% for the load package and 94.7% for the command.

CI runs the tests with the race detector, builds the image, checks that it has no shell, and load tests a live server from inside the container. A version tag cross-compiles binaries for Linux (amd64, arm64), macOS (arm64) and Windows (amd64) and attaches them with checksums to a GitHub release.

## License

MIT
